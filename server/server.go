package server

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	snowlink "snowlink.local/api"
	"snowlink.local/core/auth"
	"snowlink.local/core/frame"
	"snowlink.local/core/mux"
	"snowlink.local/core/sockopt"
	"snowlink.local/core/tlsx"
)

// Stream is what the server needs from a proxy stream (mux stream or QUIC stream).
type Stream interface {
	io.ReadWriteCloser
	CloseWrite() error
	Reset(code byte, msg string) error
	SynAck()
	Kind() byte
	Target() string
}

// Server is a running snowlink server.
type Server struct {
	cfg    *Config
	front  *tlsx.Server
	keys   map[string]auth.Keys
	dns    *resolver
	budget *mux.Budget
	logger *log.Logger
	level  int

	mu        sync.Mutex
	listeners []io.Closer
	udpAddrs  []net.Addr
	hedges    map[hedgeKey]int64
	hedgeGC   int64
	sessions  map[*mux.Session]string
	closed    atomic.Bool
	wg        sync.WaitGroup

	// counters
	nSessions, nStreams, nFallback, nAuthFail atomic.Int64
	bytesUp, bytesDown                        atomic.Uint64

	DialTarget func(ctx context.Context, network, addr string) (net.Conn, error) // for tests

	// Handler, if set, is offered every accepted proxy stream before the
	// built-in relay. target is "host:port" exactly as the client sent it
	// (domain names are not resolved); for KindUDP it is "0.0.0.0:0" and the
	// stream carries records [len 2][addr][payload] (see relayUDP). The
	// handler owns st when it returns true: it must call st.SynAck() once the
	// target is ready (or st.Reset(code, msg)) and close st when done.
	// Returning false falls back to the built-in relay. Set before Start/Serve.
	Handler func(ctx context.Context, user string, kind byte, target string, st Stream) bool
}

// Stream kinds passed to Handler.
const (
	KindTCP = frame.KindTCP
	KindUDP = frame.KindUDP
)

// Serve runs the TCP front (authentication, cover fallback, mux) on a
// caller-provided listener. It returns when ln fails or the server is closed.
// Use it instead of Start to embed the server in another program.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	s.listeners = append(s.listeners, ln)
	s.mu.Unlock()
	s.wg.Add(1)
	s.acceptLoop(ln)
	return nil
}

// ServeConn handles one already-accepted TCP connection (blocks until it ends).
func (s *Server) ServeConn(c net.Conn) { s.handleConn(c) }

// ServePacket runs the QUIC carrier on a caller-provided UDP socket.
func (s *Server) ServePacket(pc net.PacketConn) error {
	q, err := s.listenQUIC(pc)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.listeners = append(s.listeners, q)
	s.mu.Unlock()
	return nil
}

// New prepares a server from a validated config.
func New(cfg *Config) (*Server, error) {
	s := &Server{cfg: cfg, keys: map[string]auth.Keys{}, dns: newResolver(cfg.DNS),
		budget:   &mux.Budget{Limit: int64(cfg.Limits.MemoryMB) << 20},
		logger:   log.New(os.Stderr, "", log.LstdFlags),
		sessions: map[*mux.Session]string{}}
	switch cfg.LogLevel {
	case "debug":
		s.level = 0
	case "", "info":
		s.level = 1
	case "warn":
		s.level = 2
	default:
		s.level = 3
	}
	var users []tlsx.User
	for _, u := range cfg.Users {
		psk, _ := snowlink.DecodeKey(u.Key)
		k := auth.Derive(psk)
		s.keys[u.Name] = k
		users = append(users, tlsx.User{Name: u.Name, Keys: k})
	}
	s.front = tlsx.NewServer(tlsx.ServerConfig{Users: users, Cert: cfg.Certs, Fallback: cfg.Cover.Upstream})
	d := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	s.DialTarget = d.DialContext
	return s, nil
}

func (s *Server) logf(level int, format string, args ...any) {
	if level >= s.level {
		s.logger.Printf([]string{"D ", "I ", "W ", "E "}[level]+format, args...)
	}
}

// Start opens all listeners.
func (s *Server) Start() error {
	if len(s.cfg.ListenTCP) == 0 && len(s.cfg.ListenUDP) == 0 {
		return errors.New("server: nothing to listen on (set listen_tcp, or use Serve with your own listener)")
	}
	if err := s.StartACME(); err != nil {
		return err
	}
	for _, addr := range s.cfg.ListenTCP {
		ln, err := net.Listen(listenNetwork("tcp", addr, s.cfg.ListenTCP), addr)
		if err != nil {
			s.Close()
			return err
		}
		s.mu.Lock()
		s.listeners = append(s.listeners, ln)
		s.mu.Unlock()
		s.logf(1, "listening tcp %s", ln.Addr())
		s.wg.Add(1)
		go s.acceptLoop(ln)
	}
	if s.cfg.UDPHopPorts != "" && len(s.cfg.ListenUDP) > 0 {
		h := s.startHop()
		s.mu.Lock()
		s.listeners = append(s.listeners, h)
		s.mu.Unlock()
	}
	for _, addr := range s.cfg.ListenUDP {
		c, err := s.startQUIC(addr)
		if err != nil {
			s.Close()
			return err
		}
		s.mu.Lock()
		s.listeners = append(s.listeners, c)
		s.mu.Unlock()
		s.logf(1, "listening udp %s", addr)
	}
	if err := s.startSubscription(); err != nil {
		s.Close()
		return err
	}
	if s.cfg.StatsListen != "" {
		ln, err := net.Listen("tcp", s.cfg.StatsListen)
		if err != nil {
			s.Close()
			return err
		}
		s.mu.Lock()
		s.listeners = append(s.listeners, ln)
		s.mu.Unlock()
		go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(s.Stats())
		}))
	}
	return nil
}

// StartACME starts automatic certificate management when tls.acme is
// configured (Start calls it; programs that only use Serve call it once
// themselves). Stored certificates are loaded at once; issuance and
// renewal run in the background, and the fallback certificate is served
// until the first one exists.
func (s *Server) StartACME() error {
	if s.cfg.acme == nil {
		return nil
	}
	if err := s.cfg.acme.start(); err != nil {
		return err
	}
	s.logf(1, "acme: managing certificate for %v (storage %s)", s.cfg.TLS.ACME.Domains, s.cfg.TLS.ACME.Storage)
	return nil
}

// Addrs returns the bound TCP listener addresses.
func (s *Server) Addrs() []net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []net.Addr
	for _, l := range s.listeners {
		if ln, ok := l.(net.Listener); ok {
			out = append(out, ln.Addr())
		}
	}
	return out
}

// Close stops the server.
func (s *Server) Close() error {
	s.closed.Store(true)
	if s.cfg.acme != nil {
		s.cfg.acme.stop()
	}
	s.mu.Lock()
	for _, l := range s.listeners {
		l.Close()
	}
	s.listeners = nil
	for sess := range s.sessions {
		sess.Close()
	}
	s.mu.Unlock()
	return nil
}

// Stats is a JSON snapshot.
type Stats struct {
	Sessions   int64  `json:"sessions"`
	Streams    int64  `json:"streams"`
	Fallbacks  int64  `json:"fallbacks"`
	BytesUp    uint64 `json:"bytes_up"`
	BytesDown  uint64 `json:"bytes_down"`
	WindowUsed int64  `json:"window_growth_bytes"`
}

func (s *Server) Stats() Stats {
	return Stats{Sessions: s.nSessions.Load(), Streams: s.nStreams.Load(), Fallbacks: s.nFallback.Load(),
		BytesUp: s.bytesUp.Load(), BytesDown: s.bytesDown.Load(), WindowUsed: s.budget.Used()}
}

func (s *Server) acceptLoop(ln net.Listener) {
	defer s.wg.Done()
	var delay time.Duration
	for {
		c, err := ln.Accept()
		if err != nil {
			if s.closed.Load() {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() || errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) {
				if delay == 0 {
					delay = 5 * time.Millisecond
				} else if delay < time.Second {
					delay *= 2
				}
				time.Sleep(delay)
				continue
			}
			return
		}
		delay = 0
		go s.handleConn(c)
	}
}

func (s *Server) handleConn(c net.Conn) {
	sockopt.TuneServer(c, s.cfg.Congestion, s.cfg.NotsentLowat)
	if s.nSessions.Load() >= int64(s.cfg.Limits.MaxSessions) {
		// over capacity: still look like the cover site
		s.front.Handshake(c)
		return
	}
	tc, user, err := s.front.Handshake(c)
	if err != nil {
		if errors.Is(err, tlsx.ErrFallback) {
			s.nFallback.Add(1)
			s.logf(0, "fallback %s", c.RemoteAddr())
		} else {
			s.logf(0, "handshake %s: %v", c.RemoteAddr(), err)
		}
		return
	}
	sess := mux.NewSession(tc, mux.Config{
		Hello:       true,
		Budget:      s.budget,
		MaxStreams:  s.cfg.Limits.MaxStreamsPerSession,
		Padding:     boolOr(s.cfg.Padding, true),
		InnerTLSPad: boolOr(s.cfg.InnerTLSPad, true),
		// the client probes; the server only needs a generous stall timeout
		StallTimeout: 60 * time.Second,
		// Only the client pings (every 15-30 s). Fewer idle round trips keep the
		// kernel's BBR bandwidth estimate alive longer, so an idle pooled
		// connection restarts fast instead of from slow start.
		NoKeepalive: true,
		IdleTimeout: 150 * time.Second,
	})
	s.mu.Lock()
	s.sessions[sess] = user
	s.mu.Unlock()
	s.nSessions.Add(1)
	s.logf(0, "session %s user=%s", c.RemoteAddr(), user)
	defer func() {
		s.mu.Lock()
		delete(s.sessions, sess)
		s.mu.Unlock()
		s.nSessions.Add(-1)
		s.bytesUp.Add(sess.BytesIn.Load())
		s.bytesDown.Add(sess.BytesOut.Load())
	}()
	for {
		st, err := sess.Accept()
		if err != nil {
			return
		}
		go s.HandleStream(st, user)
	}
}

// HandleStream serves one proxy stream.
func (s *Server) HandleStream(st Stream, user string) {
	s.nStreams.Add(1)
	defer s.nStreams.Add(-1)
	if hs, ok := st.(interface{ Hedge() uint64 }); ok && hs.Hedge() != 0 {
		if !s.hedgeFirst(user, hs.Hedge()) {
			st.Reset(frame.CodeDuplicate, "")
			return
		}
	}
	if h := s.Handler; h != nil && (st.Kind() == frame.KindTCP || st.Kind() == frame.KindUDP) {
		if h(context.Background(), user, st.Kind(), st.Target(), st) {
			return
		}
	}
	switch st.Kind() {
	case frame.KindTCP:
		s.relayTCP(st)
	case frame.KindUDP:
		s.relayUDP(st)
	case frame.KindSpeed:
		s.speed(st)
	default:
		st.Reset(frame.CodeForbidden, "bad kind")
	}
}

type hedgeKey struct {
	user string
	id   uint64
}

// hedgeFirst reports whether this (user, hedge id) is seen for the first time
// within 60 s. Later copies of the same stream are refused, so a request that
// the client sent on two connections reaches the target once.
func (s *Server) hedgeFirst(user string, id uint64) bool {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hedges == nil {
		s.hedges = map[hedgeKey]int64{}
	}
	if now-s.hedgeGC > 30 {
		for k, t := range s.hedges {
			if now-t > 60 {
				delete(s.hedges, k)
			}
		}
		s.hedgeGC = now
	}
	k := hedgeKey{user, id}
	if _, dup := s.hedges[k]; dup {
		return false
	}
	s.hedges[k] = now
	return true
}

func errCode(err error) byte {
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr), errors.Is(err, errNoAddr):
		return frame.CodeResolve
	case errors.Is(err, errConnRefused):
		return frame.CodeRefused
	case errors.Is(err, errNetUnreach), errors.Is(err, errHostUnreach):
		return frame.CodeUnreachable
	case errors.Is(err, context.DeadlineExceeded), os.IsTimeout(err):
		return frame.CodeTimeout
	}
	return frame.CodeInternal
}

var errForbidden = errors.New("target forbidden by server policy")

func (s *Server) resolveTarget(ctx context.Context, target string) ([]netip.AddrPort, error) {
	host, ps, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(ps)
	if err != nil {
		return nil, err
	}
	ips, err := s.dns.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	var out []netip.AddrPort
	for _, ip := range ips {
		if !s.cfg.Outbound.AllowPrivate && isPrivate(ip) {
			continue
		}
		out = append(out, netip.AddrPortFrom(ip, uint16(port)))
	}
	if len(out) == 0 {
		return nil, errForbidden
	}
	return out, nil
}

func (s *Server) dialTarget(target string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	aps, err := s.resolveTarget(ctx, target)
	if err != nil {
		return nil, err
	}
	// staggered attempts (Happy Eyeballs-like, 300 ms) over the resolved addresses
	ch := make(chan dialRes, len(aps))
	actx, acancel := context.WithCancel(ctx)
	defer acancel()
	pending := 0
	var lastErr error
	for i, ap := range aps {
		if i >= 4 {
			break
		}
		pending++
		go func(ap netip.AddrPort) {
			c, err := s.DialTarget(actx, "tcp", ap.String())
			ch <- dialRes{c, err}
		}(ap)
		select {
		case r := <-ch:
			pending--
			if r.err == nil {
				go drain(ch, pending)
				return r.c, nil
			}
			lastErr = r.err
		case <-time.After(300 * time.Millisecond):
		}
	}
	for ; pending > 0; pending-- {
		r := <-ch
		if r.err == nil {
			go drain(ch, pending-1)
			return r.c, nil
		}
		lastErr = r.err
	}
	return nil, lastErr
}

type dialRes struct {
	c   net.Conn
	err error
}

func drain(ch chan dialRes, n int) {
	for ; n > 0; n-- {
		if r := <-ch; r.c != nil {
			r.c.Close()
		}
	}
}

func (s *Server) relayTCP(st Stream) {
	target := st.Target()
	up, err := s.dialTarget(target)
	if err != nil {
		code := errCode(err)
		if errors.Is(err, errForbidden) {
			code = frame.CodeForbidden
		}
		s.logf(0, "dial %s: %v", target, err)
		st.Reset(code, err.Error())
		return
	}
	defer up.Close()
	st.SynAck()
	done := make(chan struct{})
	go func() {
		io.Copy(up, st) // client -> target (uses Stream.WriteTo)
		if tc, ok := up.(*net.TCPConn); ok {
			tc.CloseWrite()
		} else {
			up.Close()
		}
		close(done)
	}()
	_, err = io.Copy(st, up) // target -> client (uses Stream.ReadFrom)
	if err != nil {
		st.Reset(frame.CodeCancel, "")
		up.Close()
	} else {
		st.CloseWrite()
	}
	<-done
	st.Close()
}

// speed sends N authenticated bytes for the UDP/TCP comparison probe (spec §9.4).
func (s *Server) speed(st Stream) {
	var n uint32
	h := make([]byte, 4)
	if _, err := io.ReadFull(st, h); err != nil {
		st.Reset(frame.CodeCancel, "")
		return
	}
	n = binary.BigEndian.Uint32(h)
	if n > 16<<20 {
		n = 16 << 20
	}
	st.SynAck()
	buf := make([]byte, 32<<10)
	for n > 0 {
		k := uint32(len(buf))
		if k > n {
			k = n
		}
		if _, err := st.Write(buf[:k]); err != nil {
			return
		}
		n -= k
	}
	st.CloseWrite()
	io.Copy(io.Discard, st)
	st.Close()
}

// ---- UDP association over a stream ----
// record: [len 2 = len(addr)+len(payload)][addr][payload]

func (s *Server) relayUDP(st Stream) {
	pc, err := net.ListenUDP("udp", nil)
	if err != nil {
		st.Reset(frame.CodeInternal, err.Error())
		return
	}
	defer pc.Close()
	st.SynAck()
	idle := 120 * time.Second
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	go func() { // reverse direction
		buf := make([]byte, 65535+300)
		for {
			pc.SetReadDeadline(time.Now().Add(idle))
			n, from, err := pc.ReadFromUDPAddrPort(buf[300:])
			if err != nil {
				if os.IsTimeout(err) && time.Since(time.Unix(0, last.Load())) < idle {
					continue
				}
				st.Close()
				return
			}
			last.Store(time.Now().UnixNano())
			a, _ := frame.AppendAddr(buf[:2:300], netip.AddrPortFrom(from.Addr().Unmap(), from.Port()).String())
			alen := len(a) - 2
			start := 300 - alen - 2
			copy(buf[start+2:], a[2:])
			binary.BigEndian.PutUint16(buf[start:], uint16(alen+n))
			if _, err := st.Write(buf[start : 300+n]); err != nil {
				return
			}
		}
	}()
	rb := make([]byte, 65535+2)
	cache := map[string]netip.AddrPort{}
	for {
		if _, err := io.ReadFull(st, rb[:2]); err != nil {
			return
		}
		l := int(binary.BigEndian.Uint16(rb[:2]))
		if _, err := io.ReadFull(st, rb[:l]); err != nil {
			return
		}
		last.Store(time.Now().UnixNano())
		target, k, err := frame.ParseAddr(rb[:l])
		if err != nil {
			return
		}
		ap, ok := cache[target]
		if !ok {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			aps, err := s.resolveTarget(ctx, target)
			cancel()
			if err != nil {
				continue
			}
			ap = aps[0]
			if len(cache) > 1024 {
				cache = map[string]netip.AddrPort{}
			}
			cache[target] = ap
		}
		pc.WriteToUDPAddrPort(rb[k:l], ap)
	}
}

// URI renders a share URI for a user.
func (s *Server) URI(user, host string) (string, error) {
	for _, u := range s.cfg.Users {
		if u.Name != user {
			continue
		}
		c := snowlink.ClientConfig{Name: user, Server: host, Key: u.Key}
		if s.cfg.TLS.ServerName != host {
			c.SNI = s.cfg.TLS.ServerName
		}
		if s.cfg.Certs.SelfSigned() {
			c.CertPin = base64.RawURLEncoding.EncodeToString(s.cfg.Certs.Pin())
		}
		for _, a := range s.cfg.ListenTCP {
			if p := portOf(a); p > 0 && !contains(c.Ports, p) {
				c.Ports = append(c.Ports, p)
			}
		}
		for _, a := range s.cfg.ListenUDP {
			if p := portOf(a); p > 0 && !contains(c.UDPPorts, p) {
				c.UDPPorts = append(c.UDPPorts, p)
			}
		}
		if lo, hi, err := parseHopRange(s.cfg.UDPHopPorts); err == nil && len(c.UDPPorts) > 0 {
			for p := lo; p <= hi; p++ {
				if !contains(c.UDPPorts, p) {
					c.UDPPorts = append(c.UDPPorts, p)
				}
			}
			c.UDPHopInterval = snowlink.DefaultHopInterval
		}
		return snowlink.FormatURI(c), nil
	}
	return "", fmt.Errorf("no user %q", user)
}

func portOf(a string) int {
	_, p, err := net.SplitHostPort(a)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

func contains(a []int, x int) bool {
	for _, v := range a {
		if v == x {
			return true
		}
	}
	return false
}
