package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"syscall"
	"time"

	api "snowlink.local/api"
	"snowlink.local/client/inbound"
	"snowlink.local/client/route"
)

var udpBufPool = sync.Pool{New: func() any { b := make([]byte, 65535); return &b }}

type handler struct{ e *Engine }

func (h *handler) DialTCP(ctx context.Context, hostport, src string) (net.Conn, error) {
	return h.e.dialTCP(ctx, hostport, src)
}

func (h *handler) OpenUDP(ctx context.Context, src string, onRecv func(from string, p []byte)) (inbound.UDPSession, error) {
	return h.e.openUDP(src, onRecv), nil
}

// DialTCP opens a routed connection to hostport. The target may be a fake address.
func (e *Engine) DialTCP(ctx context.Context, hostport string) (net.Conn, error) {
	return e.dialTCP(ctx, hostport, "api")
}

func (e *Engine) dialTCP(ctx context.Context, hostport, src string) (net.Conn, error) {
	if !e.running.Load() {
		return nil, ErrStopped
	}
	t, err := e.target(hostport, "tcp")
	if err != nil {
		return nil, err
	}
	d := e.decide(t)
	info := &ConnInfo{ID: e.connSeq.Add(1), Target: hostPort(t), Network: "tcp", Action: string(d.Action), Rule: d.Rule, Source: src, Started: time.Now()}
	var c net.Conn
	switch d.Action {
	case route.Block:
		e.logf("debug", "block %s (%s)", info.Target, d.Rule)
		return nil, ErrBlocked
	case route.Proxy:
		if e.getUp() == nil {
			return nil, errors.New("no upstream configured")
		}
		c, err = e.getUp().DialTCP(ctx, hostPort(t)) // domain stays a domain: the server resolves it
	case route.Direct:
		c, err = e.dialDirect(ctx, t)
	}
	if err != nil {
		e.logf("debug", "dial %s via %s failed: %v", info.Target, d.Action, err)
		return nil, err
	}
	e.logf("debug", "%s %s via %s (%s)", src, info.Target, d.Action, d.Rule)
	tc := &trackedConn{Conn: c, e: e, info: info}
	e.addConn(info, tc)
	return tc, nil
}

func (e *Engine) dialDirect(ctx context.Context, t route.Target) (net.Conn, error) {
	port := strconv.Itoa(t.Port)
	if t.Host == "" {
		return e.dialer.DialContext(ctx, "tcp", net.JoinHostPort(t.IP.String(), port))
	}
	ips, err := e.getDNS().LookupHost(ctx, t.Host, route.Direct)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", t.Host, err)
	}
	var last error
	for _, ip := range ips {
		c, err := e.dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

func (e *Engine) addConn(i *ConnInfo, cl io.Closer) {
	e.connsMu.Lock()
	e.conns[i.ID] = i
	e.connClosers[i.ID] = cl
	e.connsMu.Unlock()
	if i.ID%16 == 0 { // sampled: UI does not need every open event
		e.bus.publish(Event{Type: "conn_open", Data: i})
	}
}

func (e *Engine) delConn(i *ConnInfo) {
	e.connsMu.Lock()
	delete(e.conns, i.ID)
	delete(e.connClosers, i.ID)
	e.connsMu.Unlock()
}

type trackedConn struct {
	net.Conn
	e    *Engine
	info *ConnInfo
	once sync.Once
}

func (c *trackedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.e.downB.Add(uint64(n))
		c.info.Down.Add(uint64(n))
	}
	return n, err
}

func (c *trackedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.e.upB.Add(uint64(n))
		c.info.Up.Add(uint64(n))
	}
	return n, err
}

func (c *trackedConn) ReadFrom(r io.Reader) (int64, error) {
	if rf, ok := c.Conn.(io.ReaderFrom); ok {
		return rf.ReadFrom(trackedCountReader{r: r, e: c.e, info: c.info})
	}
	return io.Copy(trackedWriterOnly{c}, r)
}

func (c *trackedConn) WriteTo(w io.Writer) (int64, error) {
	if wt, ok := c.Conn.(io.WriterTo); ok {
		return wt.WriteTo(trackedCountWriter{w: w, e: c.e, info: c.info})
	}
	return io.Copy(w, trackedReaderOnly{c})
}

type trackedWriterOnly struct{ io.Writer }
type trackedReaderOnly struct{ io.Reader }

type trackedCountReader struct {
	r    io.Reader
	e    *Engine
	info *ConnInfo
}

func (cr trackedCountReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	if n > 0 {
		cr.e.upB.Add(uint64(n))
		cr.info.Up.Add(uint64(n))
	}
	return n, err
}

type trackedCountWriter struct {
	w    io.Writer
	e    *Engine
	info *ConnInfo
}

func (cw trackedCountWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	if n > 0 {
		cw.e.downB.Add(uint64(n))
		cw.info.Down.Add(uint64(n))
	}
	return n, err
}

func (c *trackedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { c.e.delConn(c.info) })
	return c.Conn.Close()
}

// ServeTCP relays an already-accepted client connection (from the TUN stack) to dst.
func (e *Engine) ServeTCP(client net.Conn, dst netip.AddrPort, src string) {
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	remote, err := e.dialTCP(ctx, dst.String(), src)
	cancel()
	if err != nil {
		if tc, ok := client.(interface{ SetLinger(int) error }); ok {
			tc.SetLinger(0) // RST rather than a silent close
		}
		return
	}
	Relay(client, remote)
}

// Relay copies both directions and closes both ends when finished.
func Relay(a, b net.Conn) { inbound.Relay(a, b) }

// ---- UDP ----

type udpSession struct {
	e      *Engine
	src    string
	onRecv func(from string, p []byte)

	mu          sync.Mutex
	proxyDialMu sync.Mutex
	closed      bool
	proxy       api.UDPConn
	direct      net.PacketConn
}

func (e *Engine) openUDP(src string, onRecv func(string, []byte)) *udpSession {
	return &udpSession{e: e, src: src, onRecv: onRecv}
}

// OpenUDP is the public entry for callers that bring their own packets (TUN, tests).
func (e *Engine) OpenUDP(src string, onRecv func(from string, p []byte)) inbound.UDPSession {
	return e.openUDP(src, onRecv)
}

func (s *udpSession) Send(dest string, p []byte) error {
	e := s.e
	t, err := e.target(dest, "udp")
	if err != nil {
		return err
	}
	d := e.decide(t)
	e.logf("debug", "udp %s %s via %s (%s)", s.src, hostPort(t), d.Action, d.Rule)
	switch d.Action {
	case route.Block:
		return nil // drop
	case route.Proxy:
		pc, err := s.proxyConn()
		if err != nil {
			return err
		}
		n, err := pc.WriteTo(p, hostPort(t))
		e.upB.Add(uint64(n))
		return err
	default:
		pc, err := s.directConn()
		if err != nil {
			return err
		}
		ip := t.IP
		if t.Host != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ips, err := e.getDNS().LookupHost(ctx, t.Host, route.Direct)
			if err != nil {
				return err
			}
			if len(ips) == 0 {
				return errors.New("dns: no addresses")
			}
			ip = ips[0]
		}
		n, err := pc.WriteTo(p, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, uint16(t.Port))))
		e.upB.Add(uint64(n))
		return err
	}
}

func (s *udpSession) proxyConn() (api.UDPConn, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, net.ErrClosed
	}
	if s.proxy != nil {
		pc := s.proxy
		s.mu.Unlock()
		return pc, nil
	}
	up := s.e.getUp()
	s.mu.Unlock()
	if up == nil {
		return nil, errors.New("no upstream configured")
	}

	s.proxyDialMu.Lock()
	defer s.proxyDialMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, net.ErrClosed
	}
	if s.proxy != nil {
		pc := s.proxy
		s.mu.Unlock()
		return pc, nil
	}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	pc, err := up.ListenUDP(ctx)
	cancel()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		pc.Close()
		return nil, net.ErrClosed
	}
	s.proxy = pc
	s.mu.Unlock()
	go func() {
		bp := udpBufPool.Get().(*[]byte)
		defer udpBufPool.Put(bp)
		buf := *bp
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			s.e.downB.Add(uint64(n))
			s.onRecv(from, append([]byte(nil), buf[:n]...))
		}
	}()
	return pc, nil
}

func (s *udpSession) directConn() (net.PacketConn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, net.ErrClosed
	}
	if s.direct != nil {
		return s.direct, nil
	}
	lc := net.ListenConfig{Control: func(network, address string, c syscall.RawConn) error {
		return s.e.control(context.Background(), network, address, c)
	}}
	pc, err := lc.ListenPacket(context.Background(), "udp", ":0")
	if err != nil {
		return nil, err
	}
	s.direct = pc
	go func() {
		bp := udpBufPool.Get().(*[]byte)
		defer udpBufPool.Put(bp)
		buf := *bp
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			s.e.downB.Add(uint64(n))
			s.onRecv(from.String(), append([]byte(nil), buf[:n]...))
		}
	}()
	return pc, nil
}

func (s *udpSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.proxy != nil {
		s.proxy.Close()
	}
	if s.direct != nil {
		s.direct.Close()
	}
	return nil
}
