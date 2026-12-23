package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"github.com/apernet/quic-go"
	"github.com/apernet/quic-go/http3"

	"snowlink.local/core/cc"
	"snowlink.local/core/qcarrier"
)

type quicListener struct {
	ln   *quic.Listener
	pc   net.PacketConn
	addr net.Addr
}

// stopAccepting refuses new connections; the established ones keep running.
func (q *quicListener) stopAccepting() { q.ln.Close() }

func (q *quicListener) Close() error {
	q.ln.Close()
	return q.pc.Close()
}

func (s *Server) newH3Fallback(upstream string) *http3.Server {
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "404 page not found", http.StatusNotFound)
	})
	if upstream != "" {
		if target, err := url.Parse("http://" + upstream); err == nil {
			rp := httputil.NewSingleHostReverseProxy(target)
			rp.Transport = &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				IdleConnTimeout:       2 * time.Minute,
				ResponseHeaderTimeout: 30 * time.Second,
			}
			handler = rp
		}
	}
	return &http3.Server{
		Handler:        handler,
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: 64 << 10,
	}
}

func (s *Server) serveHTTP3Fallback(c *quic.Conn, firstUni *quic.ReceiveStream, firstBidi *quic.Stream) {
	select {
	case s.h3Sem <- struct{}{}:
		defer func() { <-s.h3Sem }()
	default:
		c.CloseWithError(0x100, "")
		return
	}
	s.nFallback.Add(1)
	s.logf(0, "quic http3 fallback %s", c.RemoteAddr())
	if s.h3Fallback == nil {
		c.CloseWithError(0x100, "")
		return
	}
	hconn, err := s.h3Fallback.NewRawServerConn(c)
	if err != nil {
		c.CloseWithError(0x100, "")
		return
	}
	var wg sync.WaitGroup
	if firstUni != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hconn.HandleUnidirectionalStream(firstUni)
		}()
	}
	if firstBidi != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hconn.HandleRequestStream(firstBidi)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			u, err := c.AcceptUniStream(c.Context())
			if err != nil {
				return
			}
			wg.Add(1)
			go func(u *quic.ReceiveStream) {
				defer wg.Done()
				hconn.HandleUnidirectionalStream(u)
			}(u)
		}
	}()
	for {
		st, err := c.AcceptStream(c.Context())
		if err != nil {
			break
		}
		wg.Add(1)
		go func(st *quic.Stream) {
			defer wg.Done()
			hconn.HandleRequestStream(st)
		}(st)
	}
	wg.Wait()
}

func (s *Server) startQUIC(addr string) (io.Closer, error) {
	pc, err := net.ListenPacket(listenNetwork("udp", addr, s.cfg.ListenUDP), addr)
	if err != nil {
		return nil, err
	}
	if uc, ok := pc.(*net.UDPConn); ok {
		uc.SetReadBuffer(8 << 20)
		uc.SetWriteBuffer(8 << 20)
	}
	q, err := s.listenQUIC(pc)
	if err != nil {
		pc.Close()
		return nil, err
	}
	return q, nil
}

func (s *Server) listenQUIC(pc net.PacketConn) (*quicListener, error) {
	tlsConf := qcarrier.ServerTLS(s.cfg.Certs.GetCertificate)
	ln, err := quic.Listen(pc, tlsConf, qcarrier.ServerConfig())
	if err != nil {
		return nil, err
	}
	q := &quicListener{ln: ln, pc: pc, addr: pc.LocalAddr()}
	s.mu.Lock()
	s.udpAddrs = append(s.udpAddrs, pc.LocalAddr())
	s.mu.Unlock()
	go s.quicAccept(q)
	return q, nil
}

// UDPAddrs returns bound UDP addresses.
func (s *Server) UDPAddrs() []net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]net.Addr(nil), s.udpAddrs...)
}

func (s *Server) quicUsers() []qcarrier.User {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.config()
	us := make([]qcarrier.User, 0, len(cfg.Users))
	for _, u := range cfg.Users {
		if k, ok := s.keys[u.Name]; ok {
			us = append(us, qcarrier.User{Name: u.Name, Keys: k})
		}
	}
	return us
}

func (s *Server) quicAccept(q *quicListener) {
	for {
		c, err := q.ln.Accept(context.Background())
		if err != nil {
			return
		}
		go s.handleQUIC(c)
	}
}

func (s *Server) handleQUIC(c *quic.Conn) {
	s.mu.Lock()
	s.quicConns[c] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.quicConns, c)
		s.mu.Unlock()
	}()
	cfg := s.config()
	if s.nSessions.Load() >= int64(cfg.Limits.MaxSessions) {
		s.serveHTTP3Fallback(c, nil, nil)
		return
	}

	// Demultiplex standard HTTP/3 clients from snowlink clients:
	// HTTP/3 clients immediately open unidirectional control/QPACK streams,
	// whereas snowlink clients only open bidirectional streams.
	acceptCtx, cancelAccept := context.WithTimeout(c.Context(), 5*time.Second)
	uniCh := make(chan *quic.ReceiveStream, 1)
	bidiCh := make(chan *quic.Stream, 1)
	go func() {
		if u, err := c.AcceptUniStream(acceptCtx); err == nil {
			uniCh <- u
		}
		close(uniCh)
	}()
	go func() {
		if st, err := c.AcceptStream(acceptCtx); err == nil {
			bidiCh <- st
		}
		close(bidiCh)
	}()

	var firstUni *quic.ReceiveStream
	var firstBidi *quic.Stream
	select {
	case u, ok := <-uniCh:
		if ok {
			firstUni = u
		}
		cancelAccept()
		if st, ok := <-bidiCh; ok {
			firstBidi = st
		}
		if firstUni != nil {
			s.serveHTTP3Fallback(c, firstUni, firstBidi)
			return
		}
		if firstBidi == nil {
			c.CloseWithError(0x100, "")
			return
		}
	case st, ok := <-bidiCh:
		if ok {
			firstBidi = st
		}
		// Give a brief 3 ms window for an HTTP/3 client's uni control stream
		// that arrived in the same packet as its request stream.
		grace := time.NewTimer(3 * time.Millisecond)
		select {
		case u, uok := <-uniCh:
			grace.Stop()
			cancelAccept()
			if uok {
				s.serveHTTP3Fallback(c, u, firstBidi)
				return
			}
		case <-grace.C:
			cancelAccept()
			if u, uok := <-uniCh; uok {
				s.serveHTTP3Fallback(c, u, firstBidi)
				return
			}
		}
		if firstBidi == nil {
			c.CloseWithError(0x100, "")
			return
		}
	}

	authCtx, cancelAuth := context.WithTimeout(c.Context(), 5*time.Second)
	user, ctrl, mode, bps, err := qcarrier.ServerAuthStream(authCtx, c, firstBidi, s.quicUsers())
	cancelAuth()
	if err != nil {
		s.nAuthFail.Add(1)
		c.CloseWithError(0x100, "")
		return
	}
	if !s.tryAcquireSession(user) {
		s.logf(2, "quic session rejected (capacity) %s user=%s", c.RemoteAddr(), user)
		c.CloseWithError(0x100, "")
		return
	}
	defer s.releaseSession(user)

	s.logf(0, "quic session %s user=%s mode=%d", c.RemoteAddr(), user, mode)
	m := qcarrier.InstallMeter(c)
	q := &quicSess{c: c, m: m, max: s.userMaxUDPBps(user)}
	q.setCC(mode, bps)
	go ctrl.Loop(func(mode byte, bps uint64) { q.setCC(mode, bps) }, nil)
	go q.monitor(ctrl)
	uc := s.getUserCounter(user)
	for {
		qs, err := c.AcceptStream(c.Context())
		if err != nil {
			return
		}
		go func() {
			if st, err := qcarrier.ReadHeader(c, qs); err == nil {
				s.HandleStream(&quicCountStream{ServerStream: st, s: s, uc: uc}, user)
			}
		}()
	}
}

type quicCountStream struct {
	*qcarrier.ServerStream
	s  *Server
	uc *userCounter
}

func (q *quicCountStream) Read(p []byte) (int, error) {
	n, err := q.ServerStream.Read(p)
	if n > 0 {
		q.s.bytesUp.Add(uint64(n))
		q.uc.bytesUp.Add(uint64(n))
	}
	return n, err
}

func (q *quicCountStream) Write(p []byte) (int, error) {
	n, err := q.ServerStream.Write(p)
	if n > 0 {
		q.s.bytesDown.Add(uint64(n))
		q.uc.bytesDown.Add(uint64(n))
	}
	return n, err
}

// quicSess applies the aggressive-mode rules of spec §8.3 on the sending side.
type quicSess struct {
	c        *quic.Conn
	m        *cc.Meter
	mu       sync.Mutex
	mode     byte
	target   uint64 // requested bytes/s
	max      uint64 // server-side cap in bytes/s, 0 = none
	capped   bool
	cooldown time.Time
	highLoss int
	det      cc.Detector
	plateau  float64
}

func (q *quicSess) setCC(mode byte, bps uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if bps > cc.MaxBrutalBps {
		bps = cc.MaxBrutalBps
	}
	if q.max > 0 && bps > q.max {
		bps = q.max
	}
	q.mode, q.target = mode, bps
	q.apply()
}

// apply must be called with q.mu held.
func (q *quicSess) apply() {
	if q.mode == qcarrier.ModeAggressive && q.target > 0 && time.Now().After(q.cooldown) {
		rate := q.target
		if q.plateau > 0 {
			pRate := uint64(0.9 * q.plateau)
			if pRate < cc.MinBrutalBps {
				pRate = cc.MinBrutalBps
			}
			if pRate < rate {
				rate = pRate
				q.capped = true
			}
		}
		qcarrier.UseBrutal(q.c, q.m, cc.ClampBrutalRate(rate))
		return
	}
	qcarrier.UseBBR(q.c, q.m)
}

func (q *quicSess) monitor(ctrl *qcarrier.Control) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-q.c.Context().Done():
			return
		case <-t.C:
		}
		smp := q.m.Take()
		q.mu.Lock()
		if smp.AckBytes > 0 {
			q.det.Add(smp)
		}
		if _, brutal := q.m.Inner().(*cc.Brutal); brutal {
			// exit Brutal: loss > 25 % for 5 s, or a policing plateau
			if smp.AckBytes+smp.LostBytes > 0 && smp.Loss() > 0.25 {
				q.highLoss++
			} else {
				q.highLoss = 0
			}
			policed, g := q.det.Policed()
			if q.highLoss >= 5 {
				q.cooldown = time.Now().Add(10 * time.Minute)
				q.capped = true
				q.highLoss = 0
				q.apply()
			} else if policed {
				q.plateau = g
				q.apply()
				q.det.Reset()
			}
		}
		capped := q.capped
		q.mu.Unlock()
		if err := ctrl.SendStats(qcarrier.Stats{Sample: smp, Capped: capped}); err != nil {
			return
		}
	}
}
