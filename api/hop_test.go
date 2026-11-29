package snowlink

import (
	"net"
	"testing"
	"time"
)

// Three "server ports" echo back what they get. The hopping conn must keep
// delivering replies while it changes both the destination port and its own
// local socket, and must report one fixed peer address to QUIC.
func TestHopConnRotatesSocketAndPort(t *testing.T) {
	hopMinInterval = 50 * time.Millisecond
	defer func() { hopMinInterval = 5 * time.Second }()
	var ports []int
	seenSrc := map[string]bool{}
	seenDst := map[int]bool{}
	type hit struct {
		src string
		dst int
	}
	hits := make(chan hit, 1000)
	for i := 0; i < 3; i++ {
		s, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		port := s.LocalAddr().(*net.UDPAddr).Port
		ports = append(ports, port)
		go func() {
			b := make([]byte, 2048)
			for {
				n, a, err := s.ReadFrom(b)
				if err != nil {
					return
				}
				hits <- hit{a.String(), port}
				s.WriteTo(b[:n], a)
			}
		}()
	}
	newSock := func() (net.PacketConn, error) { return net.ListenPacket("udp4", "127.0.0.1:0") }
	first, _ := newSock()
	raddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: ports[0]}
	h := newHopConn(first, newSock, net.IPv4(127, 0, 0, 1), ports, raddr, 50*time.Millisecond)
	defer h.Close()
	got := 0
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (h.Hops() < 6 || len(seenDst) < 2) {
		if _, err := h.WriteTo([]byte("ping"), raddr); err != nil {
			t.Fatal(err)
		}
		h.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		b := make([]byte, 64)
		n, a, err := h.ReadFrom(b)
		if err == nil {
			got++
			if string(b[:n]) != "ping" || a.String() != raddr.String() {
				t.Fatalf("got %q from %v", b[:n], a)
			}
		}
	drain:
		for {
			select {
			case x := <-hits:
				seenSrc[x.src] = true
				seenDst[x.dst] = true
			default:
				break drain
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if h.Hops() < 6 || len(seenSrc) < 4 || len(seenDst) < 2 || got < 20 {
		t.Fatalf("hops=%d sources=%d dsts=%d replies=%d", h.Hops(), len(seenSrc), len(seenDst), got)
	}
	// deadline in the past must time out, Close must unblock
	h.SetReadDeadline(time.Now().Add(-time.Second))
	if _, _, err := h.ReadFrom(make([]byte, 10)); err == nil {
		t.Fatal("expected timeout")
	}
	h.SetReadDeadline(time.Time{})
	done := make(chan error, 1)
	go func() { _, _, err := h.ReadFrom(make([]byte, 10)); done <- err }()
	time.Sleep(20 * time.Millisecond)
	h.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error after close")
		}
	case <-time.After(time.Second):
		t.Fatal("ReadFrom not unblocked by Close")
	}
}
