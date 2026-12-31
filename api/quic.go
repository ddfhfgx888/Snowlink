package snowlink

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/apernet/quic-go"

	"snowlink.local/core/cc"
	"snowlink.local/core/frame"
	"snowlink.local/core/qcarrier"
)

// UDP carrier states (spec §9.1).
type udpState int

const (
	udpOff udpState = iota
	udpTCPOnly
	udpProbing
	udpActive
	udpSuspect
	udpBlocked
	// udpLimited (optional, ClientConfig.UDPSplit): the UDP path works but is
	// rate-limited below TCP. The QUIC connection is kept for UDP
	// associations (DNS, calls, games: low volume, no head-of-line blocking)
	// while every TCP flow uses the TCP carrier.
	udpLimited
)

var udpStateNames = [...]string{"off", "tcp_only", "probing", "active", "suspect", "blocked", "limited"}

const (
	backoffInit  = 60 * time.Second
	backoffMax   = 30 * time.Minute
	blockedMin   = 180 * time.Second
	minResidence = 60 * time.Second
	suspectFor   = 10 * time.Second
	flapWindow   = 30 * time.Minute
	// udpWinRatio: how much faster than TCP the probe must find UDP before auto
	// mode puts new streams on it.
	udpWinRatio = 2.0
	// probeBytes caps each of the two comparison downloads of a UDP probe.
	// 8 MiB is enough to leave slow start at 133 ms and keeps a probe from
	// costing tens of megabytes every time it repeats.
	probeBytes = 8 << 20
)

type udpCtl struct {
	p  *path
	mu sync.Mutex

	state        udpState
	gen          uint64
	conn         *quic.Conn
	ctrl         *qcarrier.Control
	meter        *cc.Meter
	streams      atomic.Int32
	backoff      time.Duration
	nextProbe    time.Time
	activeSince  time.Time
	suspectSince time.Time
	stableSince  time.Time

	det        cc.Detector // downstream (server-reported) samples
	policed    bool
	ackStall   bool // went suspect because acks stalled under load: do not trust it again until re-probed
	plateau    float64
	capped     bool
	lastStats  time.Time
	lastSample qcarrier.Stats
	loss       float64
	h          float64
	ref        float64 // decaying max goodput
	tcpRef     float64
	hs         []bool
	stalls     []time.Time
	demotions  []time.Time // quality-based falls from active (flap guard)
	lastAcked  uint64
	lastSent   uint64
	ackWait    time.Time // first send observed without ACK progress after idle
	tickN      int
}

func newUDPCtl(p *path) *udpCtl {
	u := &udpCtl{p: p, h: 70}
	if len(p.c.cfg.UDPPorts) == 0 || p.c.cfg.UDPMode == UDPOff {
		u.state = udpOff
	} else {
		u.state = udpTCPOnly
		u.nextProbe = time.Now().Add(2 * time.Second) // let TCP warm up first
	}
	return u
}

func (u *udpCtl) setState(s udpState) {
	if u.state == s {
		return
	}
	old := u.state
	u.state = s
	u.p.c.logf(LogInfo, "udp %s: %s -> %s", u.p.host, udpStateNames[old], udpStateNames[s])
}

func (u *udpCtl) closeConnLocked(reason string) {
	if u.conn != nil {
		c := u.conn
		u.conn, u.ctrl, u.meter = nil, nil, nil
		if u.streams.Load() == 0 || reason == "blocked" {
			c.CloseWithError(0, "")
		} else {
			// let running streams finish, but never longer than 60 s
			go func() {
				deadline := time.Now().Add(60 * time.Second)
				for u.streams.Load() > 0 && time.Now().Before(deadline) {
					time.Sleep(500 * time.Millisecond)
				}
				c.CloseWithError(0, "")
			}()
		}
	}
}

func (u *udpCtl) close() {
	u.mu.Lock()
	u.gen++
	u.closeConnLocked("blocked")
	u.mu.Unlock()
}

func (u *udpCtl) reset() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.gen++
	u.closeConnLocked("blocked")
	if u.state != udpOff {
		u.state = udpTCPOnly
	}
	u.backoff = 0
	u.nextProbe = time.Now().Add(time.Second)
	u.resetMeasurementsLocked()
}

// A new carrier must earn its own throughput and loss history. Keep path
// backoff and flap history separate so reconnecting doesn't defeat them.
func (u *udpCtl) resetMeasurementsLocked() {
	u.det.Reset()
	u.policed, u.ackStall, u.capped = false, false, false
	u.plateau, u.loss, u.ref, u.tcpRef = 0, 0, 0, 0
	u.lastSample = qcarrier.Stats{}
	u.lastStats, u.ackWait = time.Time{}, time.Time{}
	u.lastAcked, u.lastSent = 0, 0
}

// Idle time is not time spent waiting for an ACK. Start the clock only
// after new traffic, and use the independent stats timeout for silence.
func (u *udpCtl) ackStalledLocked(now time.Time, acked, sent uint64, timeout time.Duration) bool {
	progress, sending := acked != u.lastAcked, sent != u.lastSent
	u.lastAcked, u.lastSent = acked, sent
	if progress {
		u.ackWait = time.Time{}
		return false
	}
	if !sending {
		return false
	}
	if u.ackWait.IsZero() {
		u.ackWait = now
	}
	return now.Sub(u.ackWait) > timeout
}

func (p *path) udpModeChanged(m UDPMode) {
	u := p.udp
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(p.c.cfg.UDPPorts) == 0 {
		return
	}
	switch m {
	case UDPOff:
		u.gen++
		u.closeConnLocked("off")
		u.setState(udpOff)
	default:
		if u.state == udpOff || u.state == udpTCPOnly || u.state == udpBlocked {
			u.setState(udpTCPOnly)
			u.nextProbe = time.Now()
		}
	}
}

func (p *path) congestionChanged() {
	u := p.udp
	u.mu.Lock()
	ctrl, mode, bps := u.prepareCCLocked()
	u.mu.Unlock()
	if ctrl != nil {
		ctrl.SetCC(mode, bps)
	}
}

// prepareCCLocked updates our local upload sender under u.mu and returns the
// remote SetCC command to transmit after u.mu is released.
func (u *udpCtl) prepareCCLocked() (*qcarrier.Control, byte, uint64) {
	if u.conn == nil || u.ctrl == nil {
		return nil, 0, 0
	}
	mode, up, down := u.p.c.congestionSettings()
	// Hysteria 2's rule: a direction with a configured bandwidth uses Brutal
	// at that rate, a direction without one uses BBR. On top of that Brutal
	// is dropped while the link looks policed or loses more than 20 %.
	_ = mode
	aggressive := !u.policed && u.loss <= 0.20
	if aggressive && up > 0 {
		qcarrier.UseBrutal(u.conn, u.meter, uint64(up)*125000)
	} else {
		qcarrier.UseBBR(u.conn, u.meter)
	}
	if aggressive && down > 0 {
		return u.ctrl, qcarrier.ModeAggressive, uint64(down) * 125000
	}
	return u.ctrl, qcarrier.ModeStable, 0
}

func (p *path) aggressiveCapped() bool {
	p.udp.mu.Lock()
	defer p.udp.mu.Unlock()
	return p.udp.capped
}

func (p *path) udpDegraded() bool {
	p.udp.mu.Lock()
	defer p.udp.mu.Unlock()
	return p.udp.state == udpSuspect || p.udp.state == udpBlocked
}

func (u *udpCtl) counts() (int, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	if u.conn != nil {
		n = 1
	}
	return n, u.state == udpActive
}

func (u *udpCtl) fill(h *PathHealth) {
	u.mu.Lock()
	defer u.mu.Unlock()
	h.UDPState = udpStateNames[u.state]
	h.UDPScore = int(u.h + 0.5)
	h.Policed = u.policed
	if u.state == udpTCPOnly {
		h.NextProbe = u.nextProbe
	}
}

// ---- opening streams ----

type quicStream struct {
	*qcarrier.Stream
	u    *udpCtl
	once sync.Once
}

func (q *quicStream) Close() error {
	q.once.Do(func() { q.u.streams.Add(-1) })
	return q.Stream.Close()
}

func (p *path) openUDPStream(ctx context.Context, kind byte, target string, avoid any, hedge uint64) (carrierStream, any, error) {
	u := p.udp
	u.mu.Lock()
	usable := u.state == udpActive || (u.state == udpLimited && kind == frame.KindUDP)
	if !usable || u.conn == nil || any(u.conn) == avoid {
		u.mu.Unlock()
		return nil, nil, nil
	}
	conn := u.conn
	u.mu.Unlock()
	octx, cancel := context.WithTimeout(ctx, 2*time.Second)
	st, err := qcarrier.Open(octx, conn, kind, target, hedge)
	cancel()
	if err != nil {
		// Only a dead connection says something about the UDP path. The caller
		// may have given up, or the peer's stream limit is reached for now: this
		// stream goes over TCP and the others keep running.
		if conn.Context().Err() != nil {
			u.hardFail(conn, "open failed: "+err.Error())
		}
		return nil, nil, err
	}
	u.streams.Add(1)
	return &quicStream{Stream: st, u: u}, conn, nil
}

func (u *udpCtl) hardFail(conn *quic.Conn, why string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn != conn {
		return
	}
	u.p.c.logf(LogWarn, "udp %s blocked: %s", u.p.host, why)
	u.closeConnLocked("blocked")
	u.stalls = append(u.stalls, time.Now())
	u.setState(udpBlocked)
	u.scheduleLocked(true)
}

// demotedLocked records that UDP lost the active state for a quality reason
// (degraded, rate-limited, acks stalled). Two such falls within flapWindow mean
// this line keeps tempting the probe and then disappointing it: stay on TCP for
// the maximum backoff instead of switching back and forth.
func (u *udpCtl) demotedLocked() {
	now := time.Now()
	k := 0
	for _, t := range u.demotions {
		if now.Sub(t) < flapWindow {
			u.demotions[k] = t
			k++
		}
	}
	u.demotions = append(u.demotions[:k], now)
	if len(u.demotions) >= 2 && u.backoff < backoffMax {
		u.backoff = backoffMax / 2 // scheduleLocked doubles it
		u.p.c.logf(LogInfo, "udp %s switched away twice within %v: staying on TCP for %v", u.p.host, flapWindow, backoffMax)
	}
}

// scheduleLocked sets the next probe with backoff, jitter and the evening prior (spec §9.2, §9.6).
func (u *udpCtl) scheduleLocked(blocked bool) {
	if u.backoff == 0 {
		u.backoff = backoffInit
	} else {
		u.backoff *= 2
		if u.backoff > backoffMax {
			u.backoff = backoffMax
		}
	}
	d := u.backoff
	if blocked && d < blockedMin {
		d = blockedMin
	}
	if h := time.Now().UTC().Add(8 * time.Hour).Hour(); h >= 19 {
		d *= 2 // cold-start prior: Beijing evening is likely peak (no measurement source)
		if d > backoffMax {
			d = backoffMax
		}
	}
	u.nextProbe = time.Now().Add(jitter(d, 0.2))
}

// ---- dialing ----

func (u *udpCtl) dial(ctx context.Context) (*quic.Conn, *qcarrier.Control, *cc.Meter, error) {
	c := u.p.c
	addrs, err := c.resolve(ctx, u.p.host)
	if err != nil || len(addrs) == 0 {
		return nil, nil, nil, errors.Join(errors.New("resolve"), err)
	}
	if len(addrs) > 4 {
		addrs = addrs[:4]
	}
	lc := net.ListenConfig{}
	if c.cfg.Protect != nil {
		protect := c.cfg.Protect
		lc.Control = func(network, address string, rc syscall.RawConn) error {
			ok := true
			rc.Control(func(fd uintptr) { ok = protect(fd) })
			if !ok {
				return errors.New("protect refused")
			}
			return nil
		}
	}
	listenPacket := func(lctx context.Context, network, address string) (net.PacketConn, error) {
		if c.cfg.ListenPacket != nil {
			return c.cfg.ListenPacket(lctx, network, address)
		}
		return lc.ListenPacket(lctx, network, address)
	}
	bufs := func(pc net.PacketConn) {
		if uc, ok := pc.(*net.UDPConn); ok {
			uc.SetReadBuffer(8 << 20)
			uc.SetWriteBuffer(8 << 20)
		}
	}
	ports := c.cfg.UDPPorts
	var lastErr error
	for idx, addr := range addrs {
		addr = addr.Unmap() // the Go resolver returns IPv4 as ::ffff:a.b.c.d, which must not get an IPv6 socket
		if ctx.Err() != nil {
			break
		}
		attemptCtx := ctx
		var cancel context.CancelFunc
		if len(addrs) > 1 && idx < len(addrs)-1 {
			perAddr := 3 * time.Second
			if dl, ok := ctx.Deadline(); ok {
				if half := time.Until(dl) / 2; half > 0 && half < perAddr {
					perAddr = half
				}
			}
			attemptCtx, cancel = context.WithTimeout(ctx, perAddr)
		}
		network := "udp4"
		if addr.Is6() {
			network = "udp6"
		}
		pc, err := listenPacket(attemptCtx, network, ":0")
		if err != nil {
			if cancel != nil {
				cancel()
			}
			lastErr = err
			continue
		}
		bufs(pc)
		port := ports[rand.IntN(len(ports))]
		raddr := &net.UDPAddr{IP: addr.AsSlice(), Port: port}
		var conn net.PacketConn = pc
		if c.cfg.UDPHopInterval > 0 && len(ports) > 1 {
			netw := network
			newSock := func() (net.PacketConn, error) {
				s, err := listenPacket(context.Background(), netw, ":0")
				if err == nil {
					bufs(s)
				}
				return s, err
			}
			conn = newHopConn(pc, newSock, addr.AsSlice(), ports, raddr, c.cfg.UDPHopInterval)
		}
		tr := &quic.Transport{Conn: conn}
		qc, err := tr.Dial(attemptCtx, raddr, qcarrier.ClientTLS(c.cfg.QUICSNI, c.quicVerify()), qcarrier.Config())
		if err != nil {
			tr.Close()
			conn.Close()
			if cancel != nil {
				cancel()
			}
			lastErr = err
			continue
		}
		m := qcarrier.InstallMeter(qc)
		ctrl, err := qcarrier.ClientAuth(attemptCtx, qc, &c.keys, qcarrier.ModeStable, 0)
		if cancel != nil {
			cancel()
		}
		if err != nil {
			qc.CloseWithError(0, "")
			tr.Close()
			conn.Close()
			lastErr = err
			continue
		}
		go func() {
			<-qc.Context().Done()
			tr.Close()
			conn.Close()
		}()
		return qc, ctrl, m, nil
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	return nil, nil, nil, lastErr
}

func (u *udpCtl) onStats(conn *quic.Conn, gen uint64, s qcarrier.Stats) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.gen != gen || (u.conn != conn && u.state != udpProbing) {
		return
	}
	u.lastStats = time.Now()
	u.lastSample = s
	u.capped = s.Capped
	if s.AckBytes+s.LostBytes > 0 {
		u.loss = 0.7*u.loss + 0.3*s.Loss()
	}
	if s.AckBytes > 0 {
		u.det.Add(s.Sample)
		g := s.Goodput()
		if g > u.ref {
			u.ref = g
		}
	}
}

// ---- probe (spec §9.2 UDP_PROBING) ----

func (u *udpCtl) staleLocked(gen uint64) bool {
	return u.gen != gen || u.state != udpProbing || u.p.c.isClosed()
}

func (u *udpCtl) probe(tcpRTT time.Duration, gen uint64) {
	c := u.p.c
	force := c.currentUDPMode() == UDPForce
	ctx, cancel := context.WithTimeout(c.ctx, 8*time.Second)
	defer cancel()
	fail := func(why string) {
		u.mu.Lock()
		if u.staleLocked(gen) {
			u.mu.Unlock()
			return
		}
		u.hs = appendBool(u.hs, false)
		u.setState(udpTCPOnly)
		u.scheduleLocked(false)
		u.mu.Unlock()
		c.logf(LogInfo, "udp %s probe failed: %s", u.p.host, why)
	}
	// two handshakes, the second connection is kept
	var conn *quic.Conn
	var ctrl *qcarrier.Control
	var meter *cc.Meter
	for i := 0; i < 2; i++ {
		start := time.Now()
		qc, ct, m, err := u.dial(ctx)
		if err != nil {
			fail("handshake: " + err.Error())
			return
		}
		el := time.Since(start)
		limit := 3*tcpRTT + 200*time.Millisecond // handshake + auth ≈ 2 RTT
		if tcpRTT > 0 && el > limit && !force {
			qc.CloseWithError(0, "")
			fail("handshake slow: " + el.String())
			return
		}
		if i == 0 {
			qc.CloseWithError(0, "")
			continue
		}
		conn, ctrl, meter = qc, ct, m
	}
	u.mu.Lock()
	if u.staleLocked(gen) {
		u.mu.Unlock()
		conn.CloseWithError(0, "")
		return
	}
	u.hs = appendBool(u.hs, true)
	u.resetMeasurementsLocked()
	u.mu.Unlock()
	go ctrl.Loop(nil, func(s qcarrier.Stats) { u.onStats(conn, gen, s) })
	if !force {
		// TCP reference, then UDP burst: 2 s each, sequential so they do not compete
		tctx, tc := context.WithTimeout(ctx, 2*time.Second)
		tcpRate, _ := u.p.speedTestTCP(tctx, probeBytes)
		tc()
		if obs := u.p.observedPeak(); obs > tcpRate {
			tcpRate = obs
		}
		uctx, uc := context.WithTimeout(ctx, 2*time.Second)
		st, err := qcarrier.Open(uctx, conn, 3, "0.0.0.0:0", 0)
		var udpRate float64
		if err == nil {
			udpRate, _ = runSpeed(uctx, st, probeBytes)
		}
		uc()
		u.mu.Lock()
		if u.staleLocked(gen) {
			u.mu.Unlock()
			conn.CloseWithError(0, "")
			return
		}
		loss := u.lastSample.Loss()
		policed, _ := u.det.Policed()
		u.tcpRef = tcpRate
		u.mu.Unlock()
		c.logf(LogInfo, "udp %s probe: udp=%.1f Mbit/s tcp=%.1f Mbit/s loss=%.1f%%", u.p.host, udpRate*8/1e6, tcpRate*8/1e6, loss*100)
		// TCP is preferred: on the owner's real line (BENCHMARK.md §9.4) UDP won
		// only a single long download (+38%) and lost 8 parallel streams (-38%),
		// page loads and latency under load (+150-400 ms p99). So UDP takes new
		// streams only when it is clearly better than TCP (or TCP measured
		// nothing at all, i.e. is blocked). Probe loss alone vetoes only when it
		// is extreme: on poor lines QUIC keeps going where TCP collapses.
		if udpRate == 0 || (tcpRate > 0 && udpRate < udpWinRatio*tcpRate) || loss >= 0.25 || policed {
			if c.cfg.UDPSplit {
				// The handshakes worked, so the path is alive, only slower than TCP
				// at full rate (a rate limiter shows up as heavy loss during the
				// speed test, which says nothing about low-rate traffic): keep it
				// for UDP associations only.
				u.mu.Lock()
				if u.staleLocked(gen) {
					u.mu.Unlock()
					conn.CloseWithError(0, "")
					return
				}
				u.conn, u.ctrl, u.meter = conn, ctrl, meter
				u.policed = policed
				u.lastStats = time.Now()
				u.lastAcked, u.lastSent = meter.Take2()
				u.setState(udpLimited)
				u.scheduleLocked(false)
				ccCtrl, ccMode, ccBps := u.prepareCCLocked()
				u.mu.Unlock()
				if ccCtrl != nil {
					ccCtrl.SetCC(ccMode, ccBps)
				}
				c.logf(LogInfo, "udp %s limited: kept for UDP associations, TCP flows stay on TCP", u.p.host)
				return
			}
			conn.CloseWithError(0, "")
			fail("not better than TCP")
			return
		}
	}
	u.mu.Lock()
	if u.staleLocked(gen) {
		u.mu.Unlock()
		conn.CloseWithError(0, "")
		return
	}
	u.conn, u.ctrl, u.meter = conn, ctrl, meter
	u.activeSince = time.Now()
	u.stableSince = time.Now()
	u.lastStats = time.Now()
	u.lastAcked, u.lastSent = meter.Take2()
	u.h = 75
	u.ackStall = false
	u.setState(udpActive)
	ccCtrl, ccMode, ccBps := u.prepareCCLocked()
	u.mu.Unlock()
	if ccCtrl != nil {
		ccCtrl.SetCC(ccMode, ccBps)
	}
}

func appendBool(a []bool, v bool) []bool {
	a = append(a, v)
	if len(a) > 20 {
		a = a[len(a)-20:]
	}
	return a
}

// ---- periodic evaluation ----

func (u *udpCtl) tick(active bool, tcpRTT time.Duration, tcpBulk bool) {
	var ccCtrl *qcarrier.Control
	var ccMode byte
	var ccBps uint64
	defer func() {
		if ccCtrl != nil {
			ccCtrl.SetCC(ccMode, ccBps)
		}
	}()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state == udpOff {
		return
	}
	now := time.Now()
	if !active {
		if u.conn != nil || u.state == udpProbing {
			u.gen++
			u.closeConnLocked("inactive path")
			u.setState(udpTCPOnly)
			u.nextProbe = now.Add(5 * time.Second)
		}
		return
	}
	u.tickN++
	switch u.state {
	case udpBlocked:
		u.setState(udpTCPOnly)
	case udpTCPOnly:
		if now.After(u.nextProbe) {
			// Avoid competing with a download just as it reaches full speed.
			// Auto compares two 8 MiB bursts. Retry on the next idle tick,
			// but don't starve a probe indefinitely on a busy connection.
			if tcpBulk && now.Before(u.nextProbe.Add(30*time.Second)) &&
				!u.p.c.cfg.UDPSplit && u.p.c.currentUDPMode() == UDPAuto {
				return
			}
			u.gen++
			u.setState(udpProbing)
			gen := u.gen
			go u.probe(tcpRTT, gen)
		}
	case udpActive, udpSuspect, udpLimited:
		if u.conn == nil {
			u.setState(udpTCPOnly)
			return
		}
		if u.state == udpLimited && now.After(u.nextProbe) && u.streams.Load() == 0 {
			// has the limit been lifted? measure again (only while nothing uses the connection)
			u.closeConnLocked("re-probe")
			u.gen++
			u.setState(udpProbing)
			gen := u.gen
			go u.probe(tcpRTT, gen)
			return
		}
		select {
		case <-u.conn.Context().Done():
			u.conn = nil
			u.stalls = append(u.stalls, now)
			u.setState(udpBlocked)
			u.scheduleLocked(true)
			return
		default:
		}
		srtt := u.lastSample.SRTT
		// hard trigger: black hole (spec §9.2): we sent but nothing was acked, or server reports stopped
		a, s := u.meter.Take2()
		bh := time.Duration(math.Max(float64(time.Second), float64(3*srtt)))
		statsGap := now.Sub(u.lastStats)
		if u.state == udpLimited && bh < 5*time.Second {
			// a policed path drains the speed test's retransmissions slowly, and
			// limited carries only light UDP traffic: be more patient here
			bh = 5 * time.Second
		}
		noAck := u.ackStalledLocked(now, a, s, bh)
		if noAck && statsGap <= bh && u.lastSample.AckBytes > 0 && u.state != udpLimited {
			// Our packets go unacknowledged but the server keeps reporting and
			// delivering: the downlink is overloaded (typically a UDP rate limiter
			// dropping most of a fast sender's packets), not a black hole. Stop
			// putting new streams on UDP, but let the running ones finish here
			// instead of killing them.
			if u.state == udpActive {
				u.p.c.logf(LogWarn, "udp %s: acks stalled for %v while the server still delivers; new streams go to TCP", u.p.host, now.Sub(u.ackWait).Round(time.Millisecond))
				u.suspectSince = now
				u.ackStall = true
				u.setState(udpSuspect)
			}
			return
		}
		if noAck || statsGap > 2*time.Second+bh {
			c := u.conn
			why := fmt.Sprintf("black hole (ack stalled=%t, stats gap %v)", noAck, statsGap.Round(time.Millisecond))
			u.mu.Unlock()
			u.hardFail(c, why)
			u.mu.Lock()
			return
		}
		if u.tickN%2 != 0 || u.state == udpLimited {
			return
		}
		u.updateHealthLocked(now)
		policed, plateau := u.det.Policed()
		if policed && !u.policed {
			u.policed, u.plateau = true, plateau
			u.p.c.logf(LogWarn, "udp %s policing detected at %.1f Mbit/s", u.p.host, plateau*8/1e6)
			ccCtrl, ccMode, ccBps = u.prepareCCLocked()
		}
		soft := u.h < 45 || (u.policed && u.tcpRef > 0 && u.plateau < u.tcpRef)
		if u.state == udpActive {
			if now.Sub(u.stableSince) > 30*time.Minute {
				u.backoff = 0
				u.stableSince = now
			}
			// a detected rate limiter below TCP is a strong signal: do not make
			// new streams wait out the minimum residence on it
			if soft && (now.Sub(u.activeSince) > minResidence || u.policed) {
				u.suspectSince = now
				u.setState(udpSuspect)
			}
		} else if now.Sub(u.suspectSince) > suspectFor {
			if u.h >= 60 && !u.ackStall && !(u.policed && u.tcpRef > 0 && u.plateau < u.tcpRef) {
				u.setState(udpActive)
				u.activeSince = now
			} else if u.p.c.cfg.UDPSplit && (u.policed || u.ackStall) {
				// rate-limited, not broken: stop putting TCP flows on it
				u.setState(udpLimited)
				u.demotedLocked()
				u.scheduleLocked(false)
			} else if u.streams.Load() > 0 {
				// degraded but still carrying streams: keep serving them (no new
				// ones while suspect) and close once they are done
			} else {
				u.closeConnLocked("degraded")
				u.setState(udpTCPOnly)
				u.demotedLocked()
				u.scheduleLocked(false)
			}
		}
	}
}

func (u *udpCtl) updateHealthLocked(now time.Time) {
	s := u.lastSample
	g := 1.0
	if u.ref > 0 && s.AckBytes > 0 {
		g = math.Min(s.Goodput()/u.ref, 1)
	}
	u.ref *= 0.999 // slow decay so an old peak does not dominate forever
	r := 1.0
	if s.MinRTT > 0 {
		r = float64(s.SRTT) / float64(s.MinRTT)
	}
	ok := 1.0
	if len(u.hs) > 0 {
		n := 0
		for _, v := range u.hs {
			if v {
				n++
			}
		}
		ok = float64(n) / float64(len(u.hs))
	}
	k := 0
	for _, t := range u.stalls {
		if now.Sub(t) < 5*time.Minute {
			u.stalls[k] = t
			k++
		}
	}
	u.stalls = u.stalls[:k]
	h := 40*g + 25*(1-math.Min(u.loss/0.20, 1)) + 15*(1-math.Min(r-1, 1)) + 10*ok + 10*(1-math.Min(float64(k)/3, 1))
	if u.policed {
		h = math.Min(h, 30)
	}
	u.h += (h - u.h) * 0.1 // 1 Hz, ~10 s time constant
}
