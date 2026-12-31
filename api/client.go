package snowlink

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"snowlink.local/core/auth"
	"snowlink.local/core/frame"
	"snowlink.local/core/mux"
	"snowlink.local/core/tlsx"
)

// Client is a protocol client. All methods are safe for concurrent use.
type Client struct {
	cfg        ClientConfig
	keys       auth.Keys
	pin        []byte       // nil = verify the certificate chain
	rejectedAt atomic.Int64 // unix nanos of the last "server answered as a web site"
	accepted   atomic.Bool  // the server has accepted the key at least once
	unanswered atomic.Int32 // connections in a row that ended before the server's first frame
	budget     *mux.Budget

	mu         sync.Mutex
	paths      []*path
	active     *path
	udpMode    UDPMode
	congestion CongestionMode
	upMbps     int
	downMbps   int
	state      State
	closed     bool
	gen        int // bumped by ResetNetwork

	obsMu  sync.Mutex
	obs    Observer
	events chan func(Observer)

	ctx    context.Context
	cancel context.CancelFunc

	up, down         atomic.Uint64
	upRate, downRate atomic.Uint64
	streams, udps    atomic.Int64
	hedges           atomic.Int64 // hedged opens sent
	hedgeWins        atomic.Int64 // hedged opens that won
	started          atomic.Bool
	reconnecting     atomic.Bool
}

// NewClient validates cfg and creates a client. No network activity happens until Start or the first Dial.
func NewClient(cfg ClientConfig) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg.applyDefaults()
	pin, _ := cfg.pin()
	psk, _ := DecodeKey(cfg.Key)
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{cfg: cfg, pin: pin, keys: auth.Derive(psk), budget: &mux.Budget{Limit: 128 << 20},
		udpMode: cfg.UDPMode, congestion: cfg.Congestion, upMbps: cfg.UpMbps, downMbps: cfg.DownMbps,
		events: make(chan func(Observer), 256), ctx: ctx, cancel: cancel}
	hosts := append([]string{cfg.Server}, cfg.AltServers...)
	// interleave hosts so IPv6/IPv4 alternatives are tried early (Happy Eyeballs, spec §7.3)
	for i := 0; i < len(cfg.Ports); i++ {
		for _, h := range hosts {
			c.paths = append(c.paths, newPath(c, h, cfg.Ports[i]))
		}
	}
	go c.dispatch()
	return c, nil
}

func (c *Client) logf(level LogLevel, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if c.cfg.Logf != nil {
		c.cfg.Logf("%s%s", []string{"D ", "I ", "W ", "E "}[level], msg)
	}
	c.emit(func(o Observer) { o.OnLog(level, msg) })
}

func (c *Client) emit(f func(Observer)) {
	c.obsMu.Lock()
	has := c.obs != nil
	c.obsMu.Unlock()
	if !has {
		return
	}
	select {
	case c.events <- f:
	default: // never block the data path on a slow observer
	}
}

func (c *Client) dispatch() {
	for {
		select {
		case f := <-c.events:
			c.obsMu.Lock()
			o := c.obs
			c.obsMu.Unlock()
			if o != nil {
				f(o)
			}
		case <-c.ctx.Done():
			return
		}
	}
}

// SetObserver installs or removes the observer.
func (c *Client) SetObserver(o Observer) {
	c.obsMu.Lock()
	c.obs = o
	c.obsMu.Unlock()
}

func (c *Client) setState(s State) {
	c.mu.Lock()
	if c.state == s || c.state == StateClosed {
		c.mu.Unlock()
		return
	}
	c.state = s
	c.mu.Unlock()
	c.emit(func(o Observer) { o.OnState(s) })
}

// Start begins warming the connection pool and waits for the first usable
// connection (or ctx). Failure is not fatal: dials are retried later.
func (c *Client) Start(ctx context.Context) error {
	if c.isClosed() {
		return ErrClosed
	}
	if c.started.CompareAndSwap(false, true) {
		go c.maintain()
	}
	c.setState(StateConnecting)
	p, err := c.firstPath(ctx)
	if err != nil {
		return err
	}
	// TLS succeeds with any key (the server then answers as a web site), so
	// wait for the server's first frame before reporting the client ready.
	if err := p.waitConfirmed(ctx); err != nil {
		c.setState(StateNoPath)
		return err
	}
	return nil
}

func (c *Client) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Close shuts the client down.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	paths := c.paths
	c.mu.Unlock()
	c.setStateForce(StateClosed)
	for _, p := range paths {
		p.closeAll()
	}
	time.AfterFunc(100*time.Millisecond, c.cancel)
	return nil
}

func (c *Client) setStateForce(s State) {
	c.mu.Lock()
	c.state = s
	c.mu.Unlock()
	c.emit(func(o Observer) { o.OnState(s) })
}

func (c *Client) currentGen() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// keyAccepted records that the server answered in the protocol.
func (c *Client) keyAccepted() {
	c.accepted.Store(true)
	c.unanswered.Store(0)
	c.rejectedAt.Store(0)
}

// sessionUnanswered judges a session that completed TLS and ended with err
// before the server's first frame, which it sends as soon as it accepted the
// key. It reports whether the key counts as refused, which pauses dialing for
// 30 s. An HTTP answer is proof: the server treated us as a web visitor. A
// reset or a silent line is not (the site may be waiting for a request, but a
// blocked or dying connection looks the same), so that takes several in a row,
// and more of them when this key is known to work.
func (c *Client) sessionUnanswered(err error) bool {
	if !errors.Is(err, mux.ErrRejected) {
		limit := int32(2)
		if c.accepted.Load() {
			limit = 5
		}
		if c.unanswered.Add(1) < limit {
			return false
		}
	}
	c.unanswered.Store(0)
	c.rejectedAt.Store(time.Now().UnixNano())
	return true
}

// ResetNetwork drops all connections and warms up again (call on Wi-Fi/cellular switch).
func (c *Client) ResetNetwork() {
	c.mu.Lock()
	c.gen++
	paths := c.paths
	c.active = nil
	c.mu.Unlock()
	c.unanswered.Store(0)
	c.rejectedAt.Store(0)
	for _, p := range paths {
		p.reset()
	}
	if c.started.Load() {
		go c.firstPath(c.ctx)
	}
}

// SetUDPMode changes UDP carrier use at runtime.
func (c *Client) SetUDPMode(m UDPMode) {
	c.mu.Lock()
	c.udpMode = m
	paths := c.paths
	c.mu.Unlock()
	for _, p := range paths {
		p.udpModeChanged(m)
	}
}

// SetCongestion changes the UDP sending policy at runtime.
func (c *Client) SetCongestion(m CongestionMode, upMbps, downMbps int) {
	c.mu.Lock()
	c.congestion, c.upMbps, c.downMbps = m, upMbps, downMbps
	paths := c.paths
	c.mu.Unlock()
	for _, p := range paths {
		p.congestionChanged()
	}
}

func (c *Client) congestionSettings() (CongestionMode, int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.congestion, c.upMbps, c.downMbps
}

func (c *Client) currentUDPMode() UDPMode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.udpMode
}

// Stats returns a snapshot.
func (c *Client) Stats() Stats {
	st := Stats{UpBytes: c.up.Load(), DownBytes: c.down.Load(), UpRate: c.upRate.Load(), DownRate: c.downRate.Load(),
		ActiveStreams: int(c.streams.Load()), ActiveUDP: int(c.udps.Load()),
		Hedges: int(c.hedges.Load()), HedgeWins: int(c.hedgeWins.Load())}
	c.mu.Lock()
	paths := c.paths
	cc := c.congestion
	c.mu.Unlock()
	udpActive := false
	for _, p := range paths {
		t, q, ua := p.counts()
		st.TCPConns += t
		st.QUICConns += q
		udpActive = udpActive || ua
	}
	switch {
	case udpActive && st.TCPConns > 0:
		st.Mode = "mixed"
	case udpActive:
		st.Mode = "udp"
	default:
		st.Mode = "tcp"
	}
	_ = cc
	st.Congestion = "bbr"
	c.mu.Lock()
	brutal := c.upMbps > 0 || c.downMbps > 0
	c.mu.Unlock()
	if brutal {
		st.Congestion = "brutal"
		for _, p := range paths {
			if p.aggressiveCapped() {
				st.Congestion = "brutal-capped"
			}
		}
	}
	return st
}

// bestRTT returns the smoothed RTT of the active path (0 if unknown).
func (c *Client) bestRTT() time.Duration {
	c.mu.Lock()
	p := c.active
	c.mu.Unlock()
	if p == nil {
		return 0
	}
	return p.health().RTT
}

// Health returns per-path health.
func (c *Client) Health() []PathHealth {
	c.mu.Lock()
	paths := c.paths
	c.mu.Unlock()
	out := make([]PathHealth, 0, len(paths))
	for _, p := range paths {
		out = append(out, p.health())
	}
	return out
}

// ---- dialing ----

func (c *Client) dialRawTCP(ctx context.Context, addr string) (net.Conn, error) {
	if c.cfg.DialContext != nil {
		return c.cfg.DialContext(ctx, "tcp", addr)
	}
	return c.netDialer().DialContext(ctx, "tcp", addr)
}

func (c *Client) netDialer() *net.Dialer {
	d := &net.Dialer{Timeout: c.cfg.DialTimeout, KeepAlive: 30 * time.Second}
	if c.cfg.Protect != nil {
		protect := c.cfg.Protect
		d.Control = func(network, address string, rc syscall.RawConn) error {
			var ok = true
			if err := rc.Control(func(fd uintptr) { ok = protect(fd) }); err != nil {
				return err
			}
			if !ok {
				return errors.New("snowlink: protect() refused socket")
			}
			return nil
		}
	}
	return d
}

func (c *Client) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	if c.cfg.Resolver != nil {
		return c.cfg.Resolver(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// firstPath dials paths staggered by 250 ms and returns the first that works.
func (c *Client) firstPath(ctx context.Context) (*path, error) {
	c.mu.Lock()
	active := c.active
	c.mu.Unlock()
	if active != nil && active.usable() {
		return active, nil
	}
	cands := c.rankedPaths()
	if len(cands) == 0 {
		c.setState(StateNoPath)
		return nil, ErrNoPath
	}
	// A standby path may still have a live connection after a previous
	// switch. Reuse it before waiting for a new handshake.
	for _, p := range cands {
		if p.usable() {
			c.mu.Lock()
			c.active = p
			c.mu.Unlock()
			c.setState(StateReady)
			return p, nil
		}
	}
	type res struct {
		p   *path
		err error
	}
	ch := make(chan res, len(cands))
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	launched := 0
	var lastErr error
	launch := func() {
		p := cands[launched]
		launched++
		go func() { _, err := p.connect(dctx, nil); ch <- res{p, err} }()
	}
	launch()
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	for done := 0; done < len(cands); {
		select {
		case r := <-ch:
			done++
			if r.err == nil {
				c.mu.Lock()
				c.active = r.p
				c.mu.Unlock()
				c.setState(StateReady)
				return r.p, nil
			}
			lastErr = r.err
			if launched < len(cands) {
				launch()
			} else if done == launched {
				c.setState(StateNoPath)
				if errors.Is(lastErr, errCertMismatch) || errors.Is(lastErr, ErrAuth) {
					return nil, ErrAuth
				}
				return nil, fmt.Errorf("%w: %v", ErrNoPath, lastErr)
			}
		case <-timer.C:
			if launched < len(cands) {
				launch()
				timer.Reset(250 * time.Millisecond)
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, ErrNoPath
}

// rankedPaths returns usable paths, best first.
func (c *Client) rankedPaths() []*path {
	c.mu.Lock()
	paths := append([]*path(nil), c.paths...)
	active := c.active
	c.mu.Unlock()
	var up, down []*path
	for _, p := range paths {
		if p.isDown() {
			down = append(down, p)
		} else {
			up = append(up, p)
		}
	}
	// stable sort by score, active path gets a hysteresis bonus of 20
	score := func(p *path) int {
		s := p.score()
		if p == active {
			s += 20
		}
		return s
	}
	for i := 1; i < len(up); i++ {
		for j := i; j > 0 && score(up[j]) > score(up[j-1]); j-- {
			up[j], up[j-1] = up[j-1], up[j]
		}
	}
	if len(up) == 0 {
		// everything is backing off: try the one whose backoff ends first
		for i := 1; i < len(down); i++ {
			for j := i; j > 0 && down[j].downUntilTime().Before(down[j-1].downUntilTime()); j-- {
				down[j], down[j-1] = down[j-1], down[j]
			}
		}
		return down
	}
	return up
}

// openStream opens a proxy stream on the best carrier, avoiding `avoid`.
func (c *Client) openStream(ctx context.Context, kind byte, target string, avoid any, hedge uint64) (carrierStream, any, error) {
	if c.isClosed() {
		return nil, nil, ErrClosed
	}
	if !c.started.Load() {
		c.Start(ctx)
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		p, err := c.pickPath(ctx)
		if err != nil {
			return nil, nil, err
		}
		if kind != frame.KindSpeed {
			if st, owner, err := p.openUDPStream(ctx, kind, target, avoid, hedge); err == nil && st != nil {
				return st, owner, nil
			}
		}
		st, owner, err := p.openTCPStream(ctx, kind, target, avoid, hedge)
		if err == nil {
			return st, owner, nil
		}
		lastErr = err
		if errors.Is(err, errCertMismatch) || errors.Is(err, ErrAuth) {
			return nil, nil, ErrAuth
		}
	}
	return nil, nil, lastErr
}

func (c *Client) pickPath(ctx context.Context) (*path, error) {
	c.mu.Lock()
	p := c.active
	multi := len(c.paths) > 1
	c.mu.Unlock()
	// If the active port went silent and lost its last session, race the
	// configured alternatives now, before two full dial timeouts elapse.
	if p != nil && ((!multi && !p.isDown()) || p.usable()) {
		if best := c.rankedPaths(); len(best) > 0 && best[0] != p && best[0].liveSessions() > 0 {
			c.mu.Lock()
			c.active = best[0]
			c.mu.Unlock()
			return best[0], nil
		}
		return p, nil
	}
	return c.firstPath(ctx)
}

// DialTCP opens a proxied TCP connection with optimistic open.
func (c *Client) DialTCP(ctx context.Context, target string) (net.Conn, error) {
	if _, _, err := net.SplitHostPort(target); err != nil {
		return nil, err
	}
	hedge := rand.Uint64() | 1
	st, owner, err := c.openStream(ctx, frame.KindTCP, target, nil, hedge)
	if err != nil {
		return nil, err
	}
	c.streams.Add(1)
	t := &tcpConn{c: c, target: target, st: st, owner: owner, recOK: true, hedge: hedge}
	t.armHedge()
	return t, nil
}

// DialTCPWait opens a proxied TCP connection and waits until the server connected to target.
func (c *Client) DialTCPWait(ctx context.Context, target string) (net.Conn, error) {
	conn, err := c.DialTCP(ctx, target)
	if err != nil {
		return nil, err
	}
	tc := conn.(*tcpConn)
	dl, ok := ctx.Deadline()
	if !ok {
		dl = time.Now().Add(15 * time.Second)
	}
	if err := tc.waitSynAck(dl); err != nil {
		tc.Close()
		return nil, mapErr(target, err, false)
	}
	return conn, nil
}

func mapErr(target string, err error, gotData bool) error {
	if r, ok := mux.IsReset(err); ok && !gotData && r.Code != frame.CodeCancel {
		return &DialError{Target: target, Code: r.Code, Msg: r.Msg}
	}
	return err
}

// ListenUDP opens a UDP association.
func (c *Client) ListenUDP(ctx context.Context) (UDPConn, error) {
	st, _, err := c.openStream(ctx, frame.KindUDP, "0.0.0.0:0", nil, 0)
	if err != nil {
		return nil, err
	}
	c.udps.Add(1)
	return newUDPConn(c, st), nil
}

// maintain keeps the pool warm, rotates connections and updates health.
func (c *Client) maintain() {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var lastUp, lastDown uint64
	lastAt := time.Now()
	n := 0
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-tick.C:
		}
		if c.isClosed() {
			return
		}
		n++
		c.mu.Lock()
		active := c.active
		paths := c.paths
		c.mu.Unlock()
		for _, p := range paths {
			p.tick(p == active)
		}
		if n%2 == 0 {
			now := time.Now()
			u, d := c.up.Load(), c.down.Load()
			el := now.Sub(lastAt).Seconds()
			if el > 0 {
				c.upRate.Store(uint64(float64(u-lastUp) / el))
				c.downRate.Store(uint64(float64(d-lastDown) / el))
			}
			lastUp, lastDown, lastAt = u, d, now
			for _, p := range paths {
				if h, changed := p.healthChanged(); changed {
					c.emit(func(o Observer) { o.OnPath(h) })
				}
			}
			// overall state (reconnect asynchronously so maintain never stalls)
			if active == nil || active.isDown() && !active.usable() {
				if c.started.Load() && c.reconnecting.CompareAndSwap(false, true) {
					go func() {
						defer c.reconnecting.Store(false)
						if _, err := c.firstPath(c.ctx); err != nil {
							c.setState(StateNoPath)
						}
					}()
				}
			} else if active.score() < 45 || active.udpDegraded() {
				c.setState(StateDegraded)
			} else if active.liveSessions() > 0 {
				c.setState(StateReady)
			}
		}
	}
}

func jitter(d time.Duration, frac float64) time.Duration {
	return time.Duration(float64(d) * (1 + frac*(2*rand.Float64()-1)))
}

func hostPort(h string, p int) string { return net.JoinHostPort(h, strconv.Itoa(p)) }

// quicVerify returns the certificate check of the QUIC carrier (nil = system roots).
func (c *Client) quicVerify() func([][]byte, [][]*x509.Certificate) error {
	if c.pin == nil {
		return nil
	}
	return tlsx.VerifyPin(c.pin)
}
