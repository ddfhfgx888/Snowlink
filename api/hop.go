package snowlink

import (
	"errors"
	"math/rand/v2"
	"net"
	"os"
	"sync"
	"time"
)

// ---- UDP port hopping (Hysteria 2 style) ----
//
// Every hop the client opens a NEW local UDP socket (new source port) and
// sends to a randomly chosen port of UDPPorts, so the whole 5-tuple changes,
// as in Hysteria 2's udphop. The previous socket stays open for one more
// interval to receive packets that were already in flight. QUIC identifies
// the connection by connection ID, so the session survives every hop. The
// server listens on one UDP port and DNATs the whole range to it (see
// server/README.md).

// DefaultHopInterval is used when a share link gives the UDP ports as a
// range (udp=20000-20100) without hop= (Hysteria 2 uses 30 s as well).
const DefaultHopInterval = 30 * time.Second

const hopRecvQueue = 1024

var hopMinInterval = 5 * time.Second // var for tests

type hopPacket struct {
	bp *[]byte
	n  int
}

type hopConn struct {
	newSock func() (net.PacketConn, error)
	ip      net.IP
	ports   []int
	raddr   net.Addr // what ReadFrom reports, so quic-go always sees one peer
	every   time.Duration

	mu      sync.Mutex
	cur     net.PacketConn
	prev    net.PacketConn
	port    int
	target  *net.UDPAddr
	closed  bool
	recv    chan hopPacket
	done    chan struct{}
	pool    sync.Pool
	rdl     time.Time
	rdlWake chan struct{}
	hops    int
}

// newHopConn starts on first (already bound) and hops every ~every.
func newHopConn(first net.PacketConn, newSock func() (net.PacketConn, error), ip net.IP, ports []int, raddr net.Addr, every time.Duration) *hopConn {
	if every < hopMinInterval {
		every = hopMinInterval
	}
	port := ports[rand.IntN(len(ports))]
	h := &hopConn{
		newSock: newSock, ip: ip, ports: ports, raddr: raddr, every: every,
		cur: first, port: port, target: &net.UDPAddr{IP: ip, Port: port},
		recv: make(chan hopPacket, hopRecvQueue), done: make(chan struct{}),
		rdlWake: make(chan struct{}, 1),
	}
	h.pool.New = func() any { b := make([]byte, 2048); return &b }
	go h.reader(first)
	go h.loop()
	return h
}

func (h *hopConn) reader(pc net.PacketConn) {
	for {
		bp := h.pool.Get().(*[]byte)
		b := *bp
		n, from, err := pc.ReadFrom(b)
		if err != nil {
			h.pool.Put(bp)
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return // socket closed (hopped away or connection closed)
		}
		if ua, ok := from.(*net.UDPAddr); ok && len(h.ip) > 0 && !ua.IP.Equal(h.ip) {
			h.pool.Put(bp)
			continue
		}
		select {
		case h.recv <- hopPacket{bp: bp, n: n}:
		case <-h.done:
			h.pool.Put(bp)
			return
		default:
			h.pool.Put(bp) // receiver is behind: drop like a full socket buffer would
		}
	}
}

func (h *hopConn) loop() {
	for {
		t := time.NewTimer(jitter(h.every, 0.3))
		select {
		case <-h.done:
			t.Stop()
			return
		case <-t.C:
		}
		h.hop()
	}
}

func (h *hopConn) hop() {
	pc, err := h.newSock()
	if err != nil {
		// keep the current socket; only the destination port changes
		h.mu.Lock()
		h.port = h.ports[rand.IntN(len(h.ports))]
		h.target = &net.UDPAddr{IP: h.ip, Port: h.port}
		h.mu.Unlock()
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		pc.Close()
		return
	}
	old := h.prev
	h.prev, h.cur = h.cur, pc
	h.port = h.ports[rand.IntN(len(h.ports))]
	h.target = &net.UDPAddr{IP: h.ip, Port: h.port}
	h.hops++
	h.mu.Unlock()
	if old != nil {
		old.Close()
	}
	go h.reader(pc)
}

func (h *hopConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		h.mu.Lock()
		dl, closed := h.rdl, h.closed
		h.mu.Unlock()
		if closed {
			return 0, nil, net.ErrClosed
		}
		var tc <-chan time.Time
		var t *time.Timer
		if !dl.IsZero() {
			d := time.Until(dl)
			if d <= 0 {
				return 0, nil, os.ErrDeadlineExceeded
			}
			t = time.NewTimer(d)
			tc = t.C
		}
		select {
		case p := <-h.recv:
			if t != nil {
				t.Stop()
			}
			n := copy(b, (*p.bp)[:p.n])
			h.pool.Put(p.bp)
			return n, h.raddr, nil
		case <-h.done:
			if t != nil {
				t.Stop()
			}
			return 0, nil, net.ErrClosed
		case <-tc:
			return 0, nil, os.ErrDeadlineExceeded
		case <-h.rdlWake: // deadline changed: re-evaluate
			if t != nil {
				t.Stop()
			}
		}
	}
}

func (h *hopConn) WriteTo(b []byte, _ net.Addr) (int, error) {
	h.mu.Lock()
	pc, target, closed := h.cur, h.target, h.closed
	h.mu.Unlock()
	if closed {
		return 0, net.ErrClosed
	}
	return pc.WriteTo(b, target)
}

func (h *hopConn) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	cur, prev := h.cur, h.prev
	h.mu.Unlock()
	close(h.done)
	if prev != nil {
		prev.Close()
	}
	return cur.Close()
}

func (h *hopConn) LocalAddr() net.Addr {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cur.LocalAddr()
}

func (h *hopConn) SetDeadline(t time.Time) error {
	h.SetReadDeadline(t)
	return h.SetWriteDeadline(t)
}

func (h *hopConn) SetReadDeadline(t time.Time) error {
	h.mu.Lock()
	h.rdl = t
	h.mu.Unlock()
	select {
	case h.rdlWake <- struct{}{}:
	default:
	}
	return nil
}

func (h *hopConn) SetWriteDeadline(t time.Time) error {
	h.mu.Lock()
	pc := h.cur
	h.mu.Unlock()
	return pc.SetWriteDeadline(t)
}

// Hops returns how many times the local socket was replaced (tests, stats).
func (h *hopConn) Hops() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hops
}
