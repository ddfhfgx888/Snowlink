package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	api "snowlink.local/api"
	"snowlink.local/client/dnsx"
	"snowlink.local/client/inbound"
	"snowlink.local/client/route"
)

// Upstream is the subset of *snowlink.Client the engine uses. *snowlink.Client satisfies it.
type Upstream interface {
	Start(ctx context.Context) error
	Close() error
	DialTCP(ctx context.Context, target string) (net.Conn, error)
	DialTCPWait(ctx context.Context, target string) (net.Conn, error)
	ListenUDP(ctx context.Context) (api.UDPConn, error)
	SetObserver(o api.Observer)
	Stats() api.Stats
	Health() []api.PathHealth
	ResetNetwork()
}

// UpstreamFactory creates the real upstream from a share URI. It is set by upstream_core.go
// (build tag snowlinkcore) once the protocol core exists; until then Options.Upstream must be set.
var UpstreamFactory func(uri string, protect func(fd uintptr) bool, resolver func(ctx context.Context, host string) ([]netip.Addr, error), logf func(string, ...any)) (Upstream, error)

type Options struct {
	Config   Config
	Upstream Upstream
	Protect  func(fd uintptr) bool
	DataDir  string
	Logf     func(level, msg string)
}

var (
	ErrBlocked  = errors.New("engine: connection blocked by rule")
	ErrStopped  = errors.New("engine: not running")
	ErrStaleFak = errors.New("engine: stale fake address")
)

type Engine struct {
	opts Options
	cfg  Config

	mu                  sync.Mutex // serialises Start/Stop only
	running             atomic.Bool
	cancel              context.CancelFunc
	upp                 atomic.Pointer[upBox]
	socksAddr, httpAddr atomic.Value
	dnsp                atomic.Pointer[dnsx.Server]
	closers             []io.Closer

	matcher atomic.Pointer[route.Matcher]
	rulesMu sync.Mutex
	mode    atomic.Value // Mode
	dialer  *net.Dialer
	sockMrk atomic.Bool

	upB, downB atomic.Uint64
	lastUp     atomic.Uint64
	lastDown   atomic.Uint64
	upRate     atomic.Uint64
	downRate   atomic.Uint64
	upState    atomic.Int32
	lastErr    atomic.Value // string

	bus         *bus
	connsMu     sync.Mutex
	conns       map[uint64]*ConnInfo
	connClosers map[uint64]io.Closer
	connSeq     atomic.Uint64

	logMu sync.Mutex
	logs  []string

	tunState tunHandle
}

// ConnInfo describes a live connection for the UI.
type ConnInfo struct {
	ID       uint64    `json:"id"`
	Target   string    `json:"target"`
	Network  string    `json:"network"`
	Action   string    `json:"action"`
	Rule     string    `json:"rule"`
	Source   string    `json:"source"`
	Started  time.Time `json:"started"`
	Up, Down atomic.Uint64
}

func (c *ConnInfo) MarshalJSON() ([]byte, error) {
	return []byte(fmt.Sprintf(`{"id":%d,"target":%q,"network":%q,"action":%q,"rule":%q,"source":%q,"started":%q,"up":%d,"down":%d}`,
		c.ID, c.Target, c.Network, c.Action, c.Rule, c.Source, c.Started.Format(time.RFC3339), c.Up.Load(), c.Down.Load())), nil
}

func New(o Options) (*Engine, error) {
	if o.Config.TUN.FD == 0 && !o.Config.TUN.Enabled { // zero value from a struct literal means "unset"
		o.Config.TUN.FD = -1
	}
	cfg := o.Config.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	e := &Engine{opts: o, cfg: cfg, bus: newBus(), conns: map[uint64]*ConnInfo{}, connClosers: map[uint64]io.Closer{}}
	e.mode.Store(cfg.Mode)
	e.dialer = &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, ControlContext: e.control}
	return e, nil
}

// control runs on every socket the engine opens itself (direct connections, direct DNS, upstream).
// It keeps those sockets out of the TUN.
func (e *Engine) control(ctx context.Context, network, address string, c syscall.RawConn) error {
	var perr error
	err := c.Control(func(fd uintptr) {
		if e.opts.Protect != nil && !e.opts.Protect(fd) {
			perr = errors.New("engine: protect(fd) refused the socket")
			return
		}
		perr = e.bindPhysical(fd, network)
	})
	if err != nil {
		return err
	}
	return perr
}

func (e *Engine) logf(level, f string, a ...any) {
	if levelNum(level) < levelNum(e.cfg.LogLevel) {
		return
	}
	msg := fmt.Sprintf(f, a...)
	e.logMu.Lock()
	e.logs = append(e.logs, level+" "+msg)
	if len(e.logs) > 500 {
		e.logs = e.logs[len(e.logs)-500:]
	}
	e.logMu.Unlock()
	if e.opts.Logf != nil {
		e.opts.Logf(level, msg)
	}
	e.bus.publish(Event{Type: "log", Data: map[string]string{"level": level, "msg": msg}})
}

func levelNum(l string) int {
	switch l {
	case "debug":
		return 0
	case "info":
		return 1
	case "warn":
		return 2
	}
	return 3
}

// Logs returns the last n log lines.
func (e *Engine) Logs(n int) []string {
	e.logMu.Lock()
	defer e.logMu.Unlock()
	if n <= 0 || n > len(e.logs) {
		n = len(e.logs)
	}
	return append([]string(nil), e.logs[len(e.logs)-n:]...)
}

func (e *Engine) Subscribe() (<-chan Event, func()) { return e.bus.subscribe() }

func (e *Engine) buildMatcher(rules []route.Rule, final route.Action) (*route.Matcher, error) {
	var gi *route.GeoIP
	var gs *route.Geosite
	var err error
	dir := e.opts.DataDir
	if dir == "" {
		dir = e.cfg.DataDir
	}
	join := func(p string) string {
		if p == "" || strings.HasPrefix(p, "/") || (len(p) > 1 && p[1] == ':') || dir == "" {
			return p
		}
		return strings.TrimRight(dir, "/\\") + "/" + p
	}
	if p := e.cfg.Geo.GeoIPFile; p != "" {
		if gi, err = route.LoadGeoIP(join(p)); err != nil {
			e.logf("warn", "geoip file not loaded: %v", err)
		}
	}
	if p := e.cfg.Geo.GeositeFile; p != "" {
		if gs, err = route.LoadGeosite(join(p)); err != nil {
			e.logf("warn", "geosite file not loaded: %v", err)
		}
	}
	m, err := route.New(route.Options{Rules: rules, Final: final, BypassPrivate: *e.cfg.BypassPrivate, GeoIP: gi, Geosite: gs})
	if err != nil {
		return nil, err
	}
	for _, w := range m.Warnings {
		e.logf("warn", "%s", w)
	}
	return m, nil
}

// SetRules atomically replaces the rule list.
func (e *Engine) SetRules(rules []route.Rule, final route.Action) error {
	if final == "" {
		final = route.Proxy
	}
	m, err := e.buildMatcher(rules, final)
	if err != nil {
		return err
	}
	e.rulesMu.Lock()
	e.cfg.Rules, e.cfg.Final = append([]route.Rule(nil), rules...), final
	e.rulesMu.Unlock()
	e.matcher.Store(m)
	return nil
}

// ReloadGeo re-reads the geo files and rebuilds the matcher.
func (e *Engine) ReloadGeo() error {
	e.rulesMu.Lock()
	rules := append([]route.Rule(nil), e.cfg.Rules...)
	final := e.cfg.Final
	e.rulesMu.Unlock()
	return e.SetRules(rules, final)
}

func (e *Engine) SetMode(m Mode) error {
	switch m {
	case ModeRule, ModeGlobal, ModeDirect:
	default:
		return fmt.Errorf("bad mode %q", m)
	}
	e.mode.Store(m)
	e.logf("info", "mode -> %s", m)
	e.publishStatus()
	return nil
}

func (e *Engine) curMode() Mode { return e.mode.Load().(Mode) }

// decide applies the current mode and rules.
func (e *Engine) decide(t route.Target) route.Decision {
	switch e.curMode() {
	case ModeDirect:
		return route.Decision{Action: route.Direct, Rule: "mode:direct"}
	case ModeGlobal:
		if t.Host == "" && t.IP.IsValid() && route.IsPrivate(t.IP) && *e.cfg.BypassPrivate {
			return route.Decision{Action: route.Direct, Rule: "bypass_private"}
		}
		return route.Decision{Action: route.Proxy, Rule: "mode:global"}
	}
	m := e.matcher.Load()
	if m == nil {
		return route.Decision{Action: route.Proxy, Rule: "final"}
	}
	return m.Match(t)
}

// Route resolves a "host:port" target to the decision the engine would make (for UI "test" boxes).
func (e *Engine) Route(target, network string) (route.Decision, error) {
	t, err := e.target(target, network)
	if err != nil {
		return route.Decision{}, err
	}
	return e.decide(t), nil
}

// target parses host:port and resolves fake addresses back to their domain.
func (e *Engine) target(hostport, network string) (route.Target, error) {
	t, err := route.ParseTarget(hostport, network)
	if err != nil {
		return t, err
	}
	if t.IP.IsValid() && e.getDNS() != nil && e.getDNS().IsFake(t.IP) {
		h, ok := e.getDNS().Lookup(t.IP)
		if !ok {
			return t, ErrStaleFak
		}
		t.Host = h
		// Clear the synthetic fake address so ip_cidr/geoip rules never match it.
		t.IP = netip.Addr{}
	}
	return t, nil
}

func hostPort(t route.Target) string {
	h := t.Host
	if h == "" {
		h = t.IP.String()
	}
	return net.JoinHostPort(h, strconv.Itoa(t.Port))
}

func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running.Load() {
		return errors.New("engine: already running")
	}
	rctx, cancel := context.WithCancel(context.Background())
	var closers []io.Closer
	fail := func(err error) error {
		cancel()
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i].Close()
		}
		e.sockMrk.Store(false)
		e.lastErr.Store(err.Error())
		e.logf("error", "start failed: %v", err)
		return err
	}

	e.rulesMu.Lock()
	rules := append([]route.Rule(nil), e.cfg.Rules...)
	final := e.cfg.Final
	e.rulesMu.Unlock()
	m, err := e.buildMatcher(rules, final)
	if err != nil {
		return fail(err)
	}
	e.matcher.Store(m)

	// Prepare physical-interface binding / fwmark BEFORE opening DNS or upstream
	// sockets when creating a host TUN, so initial sockets already bypass the TUN.
	if e.cfg.TUN.Enabled && e.cfg.TUN.FD < 0 {
		e.refreshPhysicalIf(e.cfg.TUN.Name)
		e.sockMrk.Store(true)
	}

	// DNS (initialized before upstream so upstreamResolver uses direct bypassing DNS)
	dcfg, err := e.dnsConfig()
	if err != nil {
		return fail(err)
	}
	ds, err := dnsx.New(dcfg)
	if err != nil {
		return fail(err)
	}
	e.dnsp.Store(ds)

	// upstream
	up := e.opts.Upstream
	if up == nil && e.cfg.Mode != ModeDirect || (up == nil && e.cfg.Profile != "") {
		if e.cfg.Profile == "" {
			return fail(errors.New("no profile selected"))
		}
		if UpstreamFactory == nil {
			return fail(errors.New("protocol core not linked into this build"))
		}
		up, err = UpstreamFactory(e.cfg.Profile, e.protectFn(), e.upstreamResolver, func(f string, a ...any) { e.logf("debug", f, a...) })
		if err != nil {
			return fail(fmt.Errorf("create upstream: %w", err))
		}
	}
	e.upp.Store(&upBox{up})
	if up != nil {
		up.SetObserver(&observer{e})
		closers = append(closers, up)
		sctx, scancel := context.WithTimeout(ctx, 15*time.Second)
		if err := up.Start(sctx); err != nil {
			e.logf("warn", "upstream not ready yet: %v (will keep retrying)", err)
		}
		scancel()
	}

	// inbound
	h := &handler{e: e}
	if a := e.cfg.Inbound.Socks; a != "" {
		s, err := inbound.ListenSOCKS(a, h, e.cfg.Inbound.Auth.User, e.cfg.Inbound.Auth.Pass)
		if err != nil {
			return fail(fmt.Errorf("socks listen: %w", err))
		}
		closers = append(closers, s)
		e.socksAddr.Store(s.Addr().String())
		e.logf("info", "socks5 listening on %s", s.Addr())
	}
	if a := e.cfg.Inbound.HTTP; a != "" {
		s, err := inbound.ListenHTTP(a, h, e.cfg.Inbound.Auth.User, e.cfg.Inbound.Auth.Pass)
		if err != nil {
			return fail(fmt.Errorf("http listen: %w", err))
		}
		closers = append(closers, s)
		e.httpAddr.Store(s.Addr().String())
		e.logf("info", "http proxy listening on %s", s.Addr())
	}

	if e.cfg.TUN.Enabled {
		t, err := e.startTUN(rctx)
		if err != nil {
			return fail(fmt.Errorf("tun: %w", err))
		}
		closers = append(closers, t)
	}

	e.closers, e.cancel = closers, cancel
	e.running.Store(true)
	e.lastErr.Store("")
	go e.statsLoop(rctx)
	e.logf("info", "started, mode=%s", e.curMode())
	e.publishStatus()
	return nil
}

func (e *Engine) Stop() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.running.Load() {
		return nil
	}
	e.running.Store(false)
	e.cancel()
	for i := len(e.closers) - 1; i >= 0; i-- {
		e.closers[i].Close()
	}
	e.closers = nil
	e.sockMrk.Store(false)
	e.connsMu.Lock()
	active := make([]io.Closer, 0, len(e.connClosers))
	for _, cl := range e.connClosers {
		active = append(active, cl)
	}
	e.connsMu.Unlock()
	for _, cl := range active {
		cl.Close()
	}
	e.logf("info", "stopped")
	e.publishStatus()
	return nil
}

func (e *Engine) upstreamResolver(ctx context.Context, host string) ([]netip.Addr, error) {
	if ds := e.getDNS(); ds != nil {
		return ds.LookupDirectBypass(ctx, host) // never routes through the tunnel
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (e *Engine) dnsConfig() (dnsx.Config, error) {
	c := dnsx.Config{Mode: dnsx.Mode(e.cfg.DNS.Mode), TTL: e.cfg.DNS.TTL, BlockAAAA: e.cfg.DNS.BlockAAAA}
	c.FakeV4 = netip.MustParsePrefix(e.cfg.DNS.FakeIPv4)
	if e.cfg.DNS.FakeIPv6 != nil && *e.cfg.DNS.FakeIPv6 != "" {
		c.FakeV6 = netip.MustParsePrefix(*e.cfg.DNS.FakeIPv6)
	}
	c.Decide = func(host string) route.Action {
		return e.decide(route.Target{Host: host, Network: "tcp"}).Action
	}
	directDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return e.dialer.DialContext(ctx, network, addr)
	}
	var drs dnsx.MultiResolver
	for _, s := range e.cfg.DNS.DirectDNS {
		if s == "system" {
			drs = append(drs, dnsx.SystemResolver(directDial))
			continue
		}
		ex, err := dnsx.NewExchanger(s, directDial)
		if err != nil {
			return c, fmt.Errorf("dns.direct_dns %q: %w", s, err)
		}
		drs = append(drs, dnsx.ExchangeResolver{Ex: ex})
	}
	c.Direct = drs
	proxyDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if e.getUp() == nil {
			return nil, errors.New("no upstream for proxy dns")
		}
		if network != "tcp" && network != "tcp4" && network != "tcp6" {
			return nil, errors.New("proxy dns supports tcp/https only")
		}
		return e.getUp().DialTCP(ctx, addr)
	}
	spec := e.cfg.DNS.ProxyDNS
	if strings.HasPrefix(spec, "udp://") || !strings.Contains(spec, "://") {
		spec = "tcp://" + strings.TrimPrefix(spec, "udp://") // UDP DNS over an opaque upstream is done as TCP
	}
	pex, err := dnsx.NewExchanger(spec, proxyDial)
	if err != nil {
		return c, fmt.Errorf("dns.proxy_dns: %w", err)
	}
	c.Proxy = dnsx.ExchangeResolver{Ex: pex}
	return c, nil
}

// HandleDNS answers a raw DNS query (used by the TUN layer for port-53 hijacking).
func (e *Engine) HandleDNS(ctx context.Context, q []byte) ([]byte, error) {
	if e.getDNS() == nil {
		return nil, ErrStopped
	}
	return e.getDNS().Handle(ctx, q)
}

type observer struct{ e *Engine }

func (o *observer) OnState(s api.State) {
	o.e.upState.Store(int32(s))
	o.e.publishStatus()
}
func (o *observer) OnPath(h api.PathHealth) { o.e.bus.publish(Event{Type: "path", Data: h}) }
func (o *observer) OnLog(l api.LogLevel, msg string) {
	o.e.logf([]string{"debug", "info", "warn", "error"}[l], "core: %s", msg)
}

// NetworkChanged tells the upstream the physical network changed.
func (e *Engine) NetworkChanged() {
	if e.cfg.TUN.Enabled && e.cfg.TUN.FD < 0 {
		e.refreshPhysicalIf(e.cfg.TUN.Name)
	}
	if ds := e.getDNS(); ds != nil {
		ds.ClearCache()
	}
	if e.getUp() != nil {
		e.getUp().ResetNetwork()
	}
	e.logf("info", "network changed")
}

type upBox struct{ Upstream }

// getUp returns the current upstream or nil (a nil interface, not a boxed nil).
func (e *Engine) getUp() Upstream {
	if b := e.upp.Load(); b != nil && b.Upstream != nil {
		return b.Upstream
	}
	return nil
}

func (e *Engine) getDNS() *dnsx.Server { return e.dnsp.Load() }

// Addrs returns the actual listening addresses ("" when disabled); useful when port 0 was configured.
func (e *Engine) Addrs() (socks, http string) {
	socks, _ = e.socksAddr.Load().(string)
	http, _ = e.httpAddr.Load().(string)
	return
}

// protectFn is handed to the protocol core so its sockets bypass the TUN: Android's protect() when given,
// otherwise the platform binding (SO_MARK on Linux).
func (e *Engine) protectFn() func(fd uintptr) bool {
	return func(fd uintptr) bool {
		if e.opts.Protect != nil && !e.opts.Protect(fd) {
			return false
		}
		return e.bindPhysical(fd, "") == nil
	}
}
