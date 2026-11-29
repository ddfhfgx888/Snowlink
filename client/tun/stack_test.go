package tun

import (
	"context"
	"io"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/gvisor/pkg/buffer"
	"github.com/sagernet/gvisor/pkg/tcpip"
	"github.com/sagernet/gvisor/pkg/tcpip/adapters/gonet"
	"github.com/sagernet/gvisor/pkg/tcpip/header"
	"github.com/sagernet/gvisor/pkg/tcpip/link/channel"
	"github.com/sagernet/gvisor/pkg/tcpip/network/ipv4"
	"github.com/sagernet/gvisor/pkg/tcpip/network/ipv6"
	"github.com/sagernet/gvisor/pkg/tcpip/stack"
	"github.com/sagernet/gvisor/pkg/tcpip/transport/tcp"
	"github.com/sagernet/gvisor/pkg/tcpip/transport/udp"
)

// memDev is the "wire" between the client stack under test and a second stack acting as the host OS.
type memDev struct {
	toStack chan []byte // host -> stack under test
	toHost  chan []byte
	closed  chan struct{}
	once    sync.Once
}

func newMemDev() *memDev {
	return &memDev{toStack: make(chan []byte, 256), toHost: make(chan []byte, 256), closed: make(chan struct{})}
}
func (d *memDev) Read(p []byte) (int, error) {
	select {
	case b := <-d.toStack:
		return copy(p, b), nil
	case <-d.closed:
		return 0, io.EOF
	}
}
func (d *memDev) Write(p []byte) (int, error) {
	select {
	case d.toHost <- append([]byte(nil), p...):
		return len(p), nil
	case <-d.closed:
		return 0, io.ErrClosedPipe
	}
}
func (d *memDev) Close() error { d.once.Do(func() { close(d.closed) }); return nil }

// hostStack builds the OS-side stack with addresses 10.9.0.2 and fd00:9::2 and wires it to dev.
func hostStack(t *testing.T, dev *memDev) *stack.Stack {
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	ep := channel.New(256, 1400, "")
	if err := s.CreateNIC(1, ep); err != nil {
		t.Fatal(err)
	}
	s.AddProtocolAddress(1, tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber, AddressWithPrefix: tcpip.AddrFromSlice([]byte{10, 9, 0, 2}).WithPrefix()}, stack.AddressProperties{})
	a6 := netip.MustParseAddr("fd00:9::2").As16()
	s.AddProtocolAddress(1, tcpip.ProtocolAddress{Protocol: ipv6.ProtocolNumber, AddressWithPrefix: tcpip.AddrFromSlice(a6[:]).WithPrefix()}, stack.AddressProperties{})
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}, {Destination: header.IPv6EmptySubnet, NIC: 1}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { // host out -> client stack
		for {
			pkt := ep.ReadContext(ctx)
			if pkt == nil {
				return
			}
			b := append([]byte(nil), pkt.ToView().AsSlice()...)
			pkt.DecRef()
			select {
			case dev.toStack <- b:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { // client stack out -> host in
		for {
			select {
			case b := <-dev.toHost:
				var proto tcpip.NetworkProtocolNumber = header.IPv4ProtocolNumber
				if b[0]>>4 == 6 {
					proto = header.IPv6ProtocolNumber
				}
				pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(b)})
				ep.InjectInbound(proto, pkt)
				pkt.DecRef()
			case <-ctx.Done():
				return
			}
		}
	}()
	return s
}

type recHandler struct {
	mu   sync.Mutex
	tcp  []netip.AddrPort
	udp  []netip.AddrPort
	srcs []netip.AddrPort
}

func (h *recHandler) HandleTCP(c net.Conn, src, dst netip.AddrPort) {
	h.mu.Lock()
	h.tcp = append(h.tcp, dst)
	h.srcs = append(h.srcs, src)
	h.mu.Unlock()
	defer c.Close()
	io.Copy(c, c)
}

func (h *recHandler) HandleUDP(c net.Conn, src, dst netip.AddrPort) {
	h.mu.Lock()
	h.udp = append(h.udp, dst)
	h.mu.Unlock()
	defer c.Close()
	buf := make([]byte, 2048)
	for {
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		c.Write(buf[:n])
	}
}

func TestStackTCPUDPForwarding(t *testing.T) {
	dev := newMemDev()
	h := &recHandler{}
	st, err := New(Options{Device: dev, MTU: 1400, Handler: h, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	host := hostStack(t, dev)

	for _, dst := range []string{"1.2.3.4:80", "[2001:db8::1]:443", "198.18.5.5:8080"} {
		ap := netip.MustParseAddrPort(dst)
		var fa tcpip.FullAddress
		fa.Addr = tcpip.AddrFromSlice(ap.Addr().AsSlice())
		fa.Port = ap.Port()
		proto := ipv4.ProtocolNumber
		if ap.Addr().Is6() {
			proto = ipv6.ProtocolNumber
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		c, err := gonet.DialContextTCP(ctx, host, fa, proto)
		cancel()
		if err != nil {
			t.Fatalf("dial %s: %v", dst, err)
		}
		msg := []byte("through the tun to " + dst)
		c.Write(msg)
		buf := make([]byte, len(msg))
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != string(msg) {
			t.Fatalf("%s echo: %q %v", dst, buf, err)
		}
		c.Close()
	}
	h.mu.Lock()
	got := len(h.tcp)
	first := h.tcp[0]
	src := h.srcs[0]
	h.mu.Unlock()
	if got != 3 || first != netip.MustParseAddrPort("1.2.3.4:80") {
		t.Fatalf("handler saw %v", h.tcp)
	}
	if src.Addr() != netip.MustParseAddr("10.9.0.2") {
		t.Fatalf("src %v", src)
	}

	// UDP: the reply must come from the address the app talked to
	fa := tcpip.FullAddress{Addr: tcpip.AddrFromSlice([]byte{8, 8, 4, 4}), Port: 5353}
	uc, err := gonet.DialUDP(host, nil, &fa, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	uc.Write([]byte("ping"))
	buf := make([]byte, 100)
	uc.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := uc.Read(buf) // a connected UDP socket only accepts datagrams from 8.8.4.4:5353
	if err != nil || string(buf[:n]) != "ping" {
		t.Fatalf("udp echo %q %v", buf[:n], err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.udp) != 1 || h.udp[0] != netip.MustParseAddrPort("8.8.4.4:5353") {
		t.Fatalf("udp flows %v", h.udp)
	}
}
