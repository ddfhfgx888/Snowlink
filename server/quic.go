package server

import (
	"context"
	"io"
	"net"
	"sync"
	"time"

	"github.com/apernet/quic-go"

	"snowlink.local/core/cc"
	"snowlink.local/core/qcarrier"
)

type quicListener struct {
	ln   *quic.Listener
	pc   net.PacketConn
	addr net.Addr
}

func (q *quicListener) Close() error {
	q.ln.Close()
	return q.pc.Close()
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
	tlsConf, err := qcarrier.ServerTLS(s.cfg.Certs.GetCertificate), error(nil)
	if err != nil {
		return nil, err
	}
	ln, err := quic.Listen(pc, tlsConf, qcarrier.Config())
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
	var us []qcarrier.User
	for _, u := range s.cfg.Users {
		us = append(us, qcarrier.User{Name: u.Name, Keys: s.keys[u.Name]})
	}
	return us
}

func (s *Server) quicAccept(q *quicListener) {
	users := s.quicUsers()
	for {
		c, err := q.ln.Accept(context.Background())
		if err != nil {
			return
		}
		go s.handleQUIC(c, users)
	}
}

func (s *Server) handleQUIC(c *quic.Conn, users []qcarrier.User) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	user, ctrl, mode, bps, err := qcarrier.ServerAuth(ctx, c, users)
	cancel()
	if err != nil {
		// unauthenticated: close like an HTTP/3 server with nothing to say (spec §14.3 open issue)
		c.CloseWithError(0x100, "")
		return
	}
	s.nSessions.Add(1)
	defer s.nSessions.Add(-1)
	s.logf(0, "quic session %s user=%s mode=%d", c.RemoteAddr(), user, mode)
	m := qcarrier.InstallMeter(c)
	q := &quicSess{c: c, m: m, max: uint64(s.cfg.Limits.MaxUDPMbps) * 125000}
	q.setCC(mode, bps)
	go ctrl.Loop(func(mode byte, bps uint64) { q.setCC(mode, bps) }, nil)
	go q.monitor(ctrl)
	for {
		st, err := qcarrier.AcceptStream(context.Background(), c)
		if err != nil {
			if st == nil {
				return
			}
			continue
		}
		go s.HandleStream(st, user)
	}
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
		if q.plateau > 0 && uint64(0.9*q.plateau) < rate {
			rate = uint64(0.9 * q.plateau)
			q.capped = true
		}
		qcarrier.UseBrutal(q.c, q.m, rate)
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
