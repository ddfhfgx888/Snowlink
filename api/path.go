package snowlink

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"time"

	"snowlink.local/core/frame"
	"snowlink.local/core/mux"
	"snowlink.local/core/sockopt"
	"snowlink.local/core/tlsx"
)

var errCertMismatch = tlsx.ErrCertMismatch

// carrierStream is what a carrier gives the client for one proxy stream.
type carrierStream interface {
	net.Conn
	CloseWrite() error
	WaitSynAck(deadline time.Time) error
	GotData() bool
	Acked() bool
}

type psess struct {
	s    *mux.Session
	raw  net.Conn
	born time.Time
	life time.Duration
	gen  int
	// recent traffic, updated by tick (guarded by path.mu)
	lastBytes uint64
	rate      float64 // bytes/s
	peak      float64 // decaying maximum of rate: how warm the congestion window probably is
	idleSince time.Time
	lastInfo  sockopt.Info
	hasInfo   bool
}

// bulkNow is busy without the half-second lag of the tick: bytes moved since
// the last tick already count.
func (s *psess) bulkNow() bool {
	if s.s.NumStreams() == 0 {
		return false
	}
	// a download, not a page object: more than 1 MiB/s, or half a megabyte within the current tick
	return s.rate > 1<<20 || s.s.BytesIn.Load()+s.s.BytesOut.Load()-s.lastBytes > 512<<10
}

// busy reports whether the session is carrying bulk traffic. New streams
// avoid busy sessions so interactive requests do not share a TCP connection
// (and its head-of-line blocking and BBR ProbeRTT pauses) with a download.
func (s *psess) busy() bool { return s.rate > 128<<10 && s.s.NumStreams() > 0 }

// path is one server endpoint (host:port) with its TCP pool and UDP controller.
type path struct {
	c    *Client
	host string
	port int

	mu        sync.Mutex
	sessions  []*psess
	dialing   int
	dialDone  chan struct{} // closed and replaced whenever a dial ends
	dialErr   error         // result of the last dial that ended
	fails     int
	downUntil time.Time
	backoff   time.Duration
	hs        []bool      // last 20 handshake results
	stalls    []time.Time // stalls within 5 min
	h         float64     // EWMA health
	loss      float64
	last      PathHealth
	udp       *udpCtl
}

func newPath(c *Client, host string, port int) *path {
	p := &path{c: c, host: host, port: port, h: 70, dialDone: make(chan struct{})}
	p.udp = newUDPCtl(p)
	return p
}

func (p *path) endpoint() string { return hostPort(p.host, p.port) }

func (p *path) isDown() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Now().Before(p.downUntil)
}

func (p *path) downUntilTime() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.downUntil
}

func (p *path) liveSessions() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, s := range p.sessions {
		if s.s.Err() == nil {
			n++
		}
	}
	return n
}

// usable reports whether new streams can be served right now without dialing,
// even while failed dials keep the path in backoff.
func (p *path) usable() bool {
	p.mu.Lock()
	for _, s := range p.sessions {
		if s.s.Err() == nil && !s.s.Draining() {
			p.mu.Unlock()
			return true
		}
	}
	p.mu.Unlock()
	_, udp := p.udp.counts()
	return udp
}

func (p *path) recordHS(ok bool) {
	p.hs = append(p.hs, ok)
	if len(p.hs) > 20 {
		p.hs = p.hs[len(p.hs)-20:]
	}
}

// dialReserved dials, handshakes and adds a session to the pool. The caller has
// already counted the dial in p.dialing (in the same critical section in which
// it checked PoolMax, so that a burst of streams cannot overshoot it).
func (p *path) dialReserved(ctx context.Context) (_ *psess, err error) {
	c := p.c
	defer func() {
		p.mu.Lock()
		p.dialing--
		p.dialErr = err
		close(p.dialDone)
		p.dialDone = make(chan struct{})
		p.mu.Unlock()
	}()
	if t := c.rejectedAt.Load(); t != 0 && time.Since(time.Unix(0, t)) < 30*time.Second {
		return nil, ErrAuth // do not hammer a server that just refused the key
	}
	gen := c.currentGen()
	ctx, cancel := context.WithTimeout(ctx, c.cfg.DialTimeout)
	defer cancel()
	addrs, err := c.resolve(ctx, p.host)
	if err != nil || len(addrs) == 0 {
		p.dialFailed(err)
		if err == nil {
			err = errors.New("no address for server")
		}
		return nil, err
	}
	raw, err := p.dialTCPAddrs(ctx, addrs)
	if err != nil {
		p.dialFailed(err)
		return nil, err
	}
	tc, err := tlsx.Client(ctx, raw, &c.keys, c.cfg.SNI, c.cfg.Fingerprint, c.pin)
	if err != nil {
		raw.Close()
		p.dialFailed(err)
		return nil, err
	}
	if c.isClosed() || c.currentGen() != gen {
		tc.Close()
		return nil, ErrClosed
	}
	s := mux.NewSession(tc, mux.Config{
		Client:             true,
		Budget:             c.budget,
		FirstStreamWindow:  2 << 20,
		FirstSessionWindow: 4 << 20,
		MaxStreamWindow:    32 << 20,
		MaxSessionWindow:   64 << 20,
		Padding:            !c.cfg.NoPadding,
		InnerTLSPad:        !c.cfg.NoPadding,
		StallTimeout:       3 * time.Second, // spec §6: path-level stall
		KeepaliveMin:       15 * time.Second,
		KeepaliveMax:       30 * time.Second,
	})
	life := c.cfg.RotateMin + time.Duration(rand.Int64N(int64(c.cfg.RotateMax-c.cfg.RotateMin)+1))
	ps := &psess{s: s, raw: raw, born: time.Now(), life: life, gen: gen}
	p.mu.Lock()
	if c.isClosed() || c.currentGen() != gen {
		p.mu.Unlock()
		s.Close()
		return nil, ErrClosed
	}
	p.fails = 0
	p.backoff = 0
	p.downUntil = time.Time{}
	p.recordHS(true)
	p.sessions = append(p.sessions, ps)
	p.mu.Unlock()
	c.logf(LogDebug, "connected %s", p.endpoint())
	go func() {
		select {
		case <-s.Confirmed():
			c.keyAccepted()
			return
		case <-s.Closed():
		}
		if sessConfirmed(s) {
			c.keyAccepted()
			return
		}
		if c.isClosed() || c.currentGen() != gen || s.Draining() {
			return // we closed it ourselves
		}
		if c.sessionUnanswered(s.Err()) {
			c.logf(LogError, "%s: server did not accept the key (answered as a web site)", p.endpoint())
		}
	}()
	// Warm-up is opt-in. On a lossy link a single download sometimes runs at a
	// fraction of the normal speed for its whole length (measured at 1 % loss:
	// 5 of 37 runs with warm-up, 1 of 33 without, upstream AnyTLS 1 of ~11).
	// That points at BBR rather than at warm-up, but the warm-up association
	// is not ruled out, and on a lossy link warm-up gains nothing.
	if n := c.cfg.WarmupBytes; n > 0 {
		// Pull a short burst so the server's congestion window on this fresh
		// connection has already left slow start when the first real request
		// arrives (spec §7.1: start-up cost is "slow start x RTT").
		go func() {
			// let a waiting real request go first; it warms the connection itself
			time.Sleep(300 * time.Millisecond)
			if s.NumStreams() > 0 || s.BytesIn.Load() > 1<<20 {
				return
			}
			st, err := s.Open(frame.KindSpeed, "0.0.0.0:0")
			if err != nil {
				return
			}
			wctx, wcancel := context.WithTimeout(c.ctx, 10*time.Second)
			defer wcancel()
			runSpeed(wctx, st, n)
		}()
	}
	go func() {
		<-s.Closed()
		if errors.Is(s.Err(), mux.ErrStalled) {
			p.mu.Lock()
			p.stalls = append(p.stalls, time.Now())
			p.mu.Unlock()
			c.logf(LogWarn, "connection to %s stalled", p.endpoint())
		}
		p.removeSession(ps)
	}()
	return ps, nil
}

// dialTCPAddrs tries resolved addresses with staggered Happy Eyeballs (250 ms)
// so dual-stack domains fall back cleanly when one address family is unreachable.
func (p *path) dialTCPAddrs(ctx context.Context, addrs []netip.Addr) (net.Conn, error) {
	if len(addrs) == 1 {
		return p.c.dialRawTCP(ctx, hostPort(addrs[0].Unmap().String(), p.port))
	}
	// Interleave address families (RFC 8305) so v4 and v6 both get early turns.
	var v4, v6 []netip.Addr
	for _, a := range addrs {
		a = a.Unmap()
		if a.Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	ordered := make([]netip.Addr, 0, len(addrs))
	for i := 0; i < len(v4) || i < len(v6); i++ {
		if i < len(v6) {
			ordered = append(ordered, v6[i])
		}
		if i < len(v4) {
			ordered = append(ordered, v4[i])
		}
	}
	if len(ordered) > 6 {
		ordered = ordered[:6]
	}
	type dialRes struct {
		c   net.Conn
		err error
	}
	ch := make(chan dialRes, len(ordered))
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pending := 0
	var lastErr error
	for _, a := range ordered {
		pending++
		go func(addr string) {
			c, err := p.c.dialRawTCP(dctx, addr)
			ch <- dialRes{c, err}
		}(hostPort(a.String(), p.port))
		t := time.NewTimer(250 * time.Millisecond)
		select {
		case r := <-ch:
			t.Stop()
			pending--
			if r.err == nil {
				go func(rem int) {
					for ; rem > 0; rem-- {
						if x := <-ch; x.c != nil {
							x.c.Close()
						}
					}
				}(pending)
				return r.c, nil
			}
			lastErr = r.err
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			go func(rem int) {
				for ; rem > 0; rem-- {
					if x := <-ch; x.c != nil {
						x.c.Close()
					}
				}
			}(pending)
			return nil, ctx.Err()
		}
	}
	for ; pending > 0; pending-- {
		r := <-ch
		if r.err == nil {
			go func(rem int) {
				for ; rem > 0; rem-- {
					if x := <-ch; x.c != nil {
						x.c.Close()
					}
				}
			}(pending - 1)
			return r.c, nil
		}
		lastErr = r.err
	}
	return nil, lastErr
}

func (p *path) dialFailed(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if errors.Is(err, context.Canceled) {
		return
	}
	p.recordHS(false)
	p.fails++
	if p.fails >= 2 {
		if p.backoff == 0 {
			p.backoff = 5 * time.Second
		} else if p.backoff < 5*time.Minute {
			p.backoff *= 2
		}
		p.downUntil = time.Now().Add(jitter(p.backoff, 0.2))
	}
	p.c.logf(LogDebug, "dial %s failed: %v", p.endpoint(), err)
}

func (p *path) removeSession(ps *psess) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, s := range p.sessions {
		if s == ps {
			p.sessions = append(p.sessions[:i], p.sessions[i+1:]...)
			return
		}
	}
}

func (p *path) closeAll() {
	p.mu.Lock()
	ss := p.sessions
	p.sessions = nil
	p.mu.Unlock()
	for _, s := range ss {
		s.s.Close()
	}
	p.udp.close()
}

func (p *path) reset() {
	p.closeAll()
	p.mu.Lock()
	p.fails, p.backoff, p.downUntil = 0, 0, time.Time{}
	p.mu.Unlock()
	p.udp.reset()
}

// bestLocked returns the least-loaded session a new stream may use (nil if
// none) and the number of live sessions. p.mu must be held.
func (p *path) bestLocked(avoid any) (best *psess, total int) {
	for _, s := range p.sessions {
		if s.s.Err() != nil || s.s.Draining() || any(s.s) == avoid {
			continue
		}
		total++
		if s.s.NumStreams() >= p.c.cfg.StreamsPerConn {
			continue
		}
		if best == nil || sessCost(s) < sessCost(best) {
			best = s
		}
	}
	return best, total
}

// connect makes a new connection. When the pool is full it waits for one of
// the dials already running instead.
func (p *path) connect(ctx context.Context, avoid any) (*psess, error) {
	for waited := false; ; waited = true {
		p.mu.Lock()
		best, total := p.bestLocked(avoid)
		if waited && best != nil {
			p.mu.Unlock()
			return best, nil
		}
		if waited && p.dialing == 0 && p.dialErr != nil && !errors.Is(p.dialErr, context.Canceled) && !errors.Is(p.dialErr, ErrClosed) {
			err := p.dialErr
			p.mu.Unlock()
			return nil, err
		}
		if p.dialing == 0 || total+p.dialing < p.c.cfg.PoolMax {
			p.dialing++
			p.mu.Unlock()
			return p.dialReserved(ctx)
		}
		done := p.dialDone
		p.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// ownDialWait is how long a stream waits for a connection of its own while it
// could use an existing one: TCP and TLS take two to three round trips, one
// lost handshake packet a second more.
func ownDialWait(rtt time.Duration) time.Duration {
	return min(max(6*rtt, time.Second), 3*time.Second)
}

// openOnSession claims an idle session before releasing p.mu. Otherwise a
// burst of parallel opens can all observe the same idle TCP connection and
// share one congestion window while the other connections sit unused.
func (p *path) openOnSession(ctx context.Context, kind byte, target string, avoid any, hedge uint64) (*mux.Stream, *psess, error) {
	p.mu.Lock()
	best, total := p.bestLocked(avoid)
	if best == nil {
		p.mu.Unlock()
		ps, err := p.connect(ctx, avoid)
		if err != nil {
			return nil, nil, err
		}
		st, err := ps.s.OpenHedged(kind, target, hedge)
		return st, ps, err
	}
	// While dials keep failing, use what is there and leave probing to tick.
	room := total+p.dialing < p.c.cfg.PoolMax && !time.Now().Before(p.downUntil)
	// No idle connection left: while the pool may still grow, a new stream
	// gets a connection of its own (what AnyTLS does for every stream)
	// instead of sharing one. Streams that share a TCP connection share one
	// congestion window and block each other on every lost packet; on a lossy
	// link N connections carry about N times as much. Measured at 1 % loss
	// with 8 parallel downloads: 323 Mbit/s when shared, 1259-1670 with own
	// connections, AnyTLS 1711-2055.
	// Once the pool is full, streams share the least-loaded connection.
	if !room || best.s.NumStreams() == 0 {
		st, err := best.s.OpenHedged(kind, target, hedge)
		p.mu.Unlock()
		return st, best, err
	}
	p.dialing++
	p.mu.Unlock()
	// The dial does not depend on ctx: if it takes too long, the stream goes on
	// the existing connection and the new one joins the pool for the next.
	got := make(chan *psess, 1)
	go func() {
		ps, _ := p.dialReserved(p.c.ctx)
		got <- ps
	}()
	t := time.NewTimer(ownDialWait(best.s.MinRTT()))
	defer t.Stop()
	select {
	case ps := <-got:
		if ps != nil {
			best = ps
		}
	case <-t.C:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	st, err := best.s.OpenHedged(kind, target, hedge)
	return st, best, err
}

// sessCost orders sessions for new streams: quiet before busy, then fewer streams.
func sessCost(s *psess) int {
	c := 100*(s.s.NumStreams()+s.s.QueuedBytes()>>16) + 50
	if s.busy() {
		c += 100000 + int(s.rate/(1<<20))
	}
	// among quiet sessions prefer the one that carried bulk most recently:
	// its congestion window is already open (up to -50)
	w := int(s.peak / (1 << 20) * 10)
	if w > 50 {
		w = 50
	}
	return c - w
}

func (p *path) openTCPStream(ctx context.Context, kind byte, target string, avoid any, hedge uint64) (carrierStream, any, error) {
	for i := 0; i < 2; i++ {
		st, ps, err := p.openOnSession(ctx, kind, target, avoid, hedge)
		if ps == nil {
			return nil, nil, err
		}
		if err == nil {
			return st, ps.s, nil
		}
	}
	return nil, nil, mux.ErrClosed
}

// tick runs every 500 ms: warm pool, rotate, update health.
func (p *path) tick(active bool) {
	c := p.c
	now := time.Now()
	p.mu.Lock()
	idle, live := 0, 0
	bulk := false
	var rtt, minrtt time.Duration
	for _, s := range p.sessions {
		if s.s.Err() != nil {
			continue
		}
		if now.Sub(s.born) > s.life && !s.s.Draining() {
			s.s.Drain()
		}
		if s.s.Draining() {
			if s.s.NumStreams() == 0 {
				go s.s.Close()
			}
			continue
		}
		live++
		bulk = bulk || s.bulkNow()
		total := s.s.BytesIn.Load() + s.s.BytesOut.Load()
		s.rate = 0.5*s.rate + 0.5*float64(total-s.lastBytes)*2 // tick is 500 ms
		s.lastBytes = total
		if s.rate > s.peak {
			s.peak = s.rate
		} else {
			s.peak *= 0.998 // half-life about 3 minutes
		}
		if s.s.NumStreams() == 0 || now.Sub(s.born) < 3*time.Second { // young sessions are still warming up
			idle++
			if s.idleSince.IsZero() {
				s.idleSince = now
			}
			// a burst of downloads may have grown the pool: let the surplus go
			if idle > c.cfg.PoolMinIdle && s.s.NumStreams() == 0 && now.Sub(s.idleSince) > 60*time.Second {
				s.s.Drain()
			}
		} else {
			s.idleSince = time.Time{}
		}
		if r := s.s.RTT(); r > 0 && (rtt == 0 || r < rtt) {
			rtt = r
		}
		if m := s.s.MinRTT(); m > 0 && (minrtt == 0 || m < minrtt) {
			minrtt = m
		}
	}
	// loss from TCP_INFO (Linux/Android only), tracked per session to avoid uint32 underflow on rotation
	if len(p.sessions) > 0 {
		ps := p.sessions[0]
		if info, ok := sockopt.GetInfo(ps.raw); ok {
			if ps.hasInfo && info.SegsOut > ps.lastInfo.SegsOut && info.Retrans >= ps.lastInfo.Retrans {
				ds := float64(info.SegsOut - ps.lastInfo.SegsOut)
				dr := float64(info.Retrans - ps.lastInfo.Retrans)
				if ds > 50 {
					p.loss = 0.8*p.loss + 0.2*math.Min(dr/ds, 1)
				}
			}
			ps.lastInfo = info
			ps.hasInfo = true
		}
	}
	// spec §9.3 health score (TCP); prune stale stalls (> 5 min) so slice stays bounded
	cut := now.Add(-5 * time.Minute)
	k := 0
	for _, t := range p.stalls {
		if t.After(cut) {
			p.stalls[k] = t
			k++
		}
	}
	p.stalls = p.stalls[:k]
	sOK := 1.0
	if len(p.hs) > 0 {
		n := 0
		for _, ok := range p.hs {
			if ok {
				n++
			}
		}
		sOK = float64(n) / float64(len(p.hs))
	}
	r := 1.0
	if rtt > 0 && minrtt > 0 {
		r = float64(rtt) / float64(minrtt)
	}
	g := 1.0
	if now.Before(p.downUntil) {
		g = 0
	}
	h := 40*g + 25*(1-math.Min(p.loss/0.20, 1)) + 15*(1-math.Min(r-1, 1)) + 10*sOK + 10*(1-math.Min(float64(k)/3, 1))
	p.h = p.h + (h-p.h)*0.05 // EWMA, ~10 s time constant at 2 Hz
	need := 0
	if active && !now.Before(p.downUntil) {
		need = c.cfg.PoolMinIdle - idle - p.dialing
		if live+p.dialing+need > c.cfg.PoolMax {
			need = c.cfg.PoolMax - live - p.dialing
		}
	}
	p.dialing += max(need, 0)
	p.mu.Unlock()
	for i := 0; i < need; i++ {
		go p.dialReserved(c.ctx)
	}
	p.udp.tick(active, rtt, bulk)
}

func (p *path) score() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return int(p.h + 0.5)
}

func (p *path) health() PathHealth {
	p.mu.Lock()
	h := PathHealth{Endpoint: p.endpoint(), Score: int(p.h + 0.5)}
	for _, s := range p.sessions {
		if s.s.Err() != nil {
			continue
		}
		h.Conns++
		if r := s.s.RTT(); r > 0 && (h.RTT == 0 || r < h.RTT) {
			h.RTT = r
		}
		if m := s.s.MinRTT(); m > 0 && (h.MinRTT == 0 || m < h.MinRTT) {
			h.MinRTT = m
		}
	}
	p.mu.Unlock()
	p.udp.fill(&h)
	return h
}

func (p *path) healthChanged() (PathHealth, bool) {
	h := p.health()
	p.mu.Lock()
	defer p.mu.Unlock()
	old := p.last
	changed := h.Score/5 != old.Score/5 || h.UDPState != old.UDPState || h.Conns != old.Conns || h.Policed != old.Policed
	if changed {
		p.last = h
	}
	return h, changed
}

func (p *path) counts() (tcp, quic int, udpActive bool) {
	p.mu.Lock()
	for _, s := range p.sessions {
		if s.s.Err() == nil {
			tcp++
		}
	}
	p.mu.Unlock()
	q, a := p.udp.counts()
	return tcp, q, a
}

// observedPeak is the highest recent per-connection TCP rate (bytes/s, decaying
// with a half-life of about 3 minutes). Real downloads run much longer than a
// probe's 2 s test, so on a lossy long-distance line they show what TCP can
// sustain far better than the test does.
func (p *path) observedPeak() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := 0.0
	for _, s := range p.sessions {
		if s.peak > m {
			m = s.peak
		}
	}
	return m
}

// speedTest pulls n bytes over TCP to measure reference throughput (spec §9.4).
func (p *path) speedTestTCP(ctx context.Context, n int) (float64, error) {
	st, _, err := p.openTCPStream(ctx, frame.KindSpeed, "0.0.0.0:0", nil, 0)
	if err != nil {
		return 0, err
	}
	return runSpeed(ctx, st, n)
}

// waitConfirmed waits until the server proved it accepted the key on one
// session of this path.
func (p *path) waitConfirmed(ctx context.Context) error {
	p.mu.Lock()
	var s *mux.Session
	if len(p.sessions) > 0 {
		s = p.sessions[0].s
	}
	p.mu.Unlock()
	if s == nil {
		return nil
	}
	t := time.NewTimer(5 * time.Second)
	defer t.Stop()
	select {
	case <-s.Confirmed():
		return nil
	case <-s.Closed():
		if !sessConfirmed(s) {
			return ErrAuth
		}
		return fmt.Errorf("%w: %v", ErrNoPath, s.Err())
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return ErrAuth
	}
}

func sessConfirmed(s *mux.Session) bool {
	select {
	case <-s.Confirmed():
		return true
	default:
		return false
	}
}
