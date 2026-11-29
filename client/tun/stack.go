// Package tun turns raw IP packets from a TUN device into TCP/UDP flows using a userspace stack
// (gVisor netstack, via the sagernet fork that builds with Go 1.24+).
package tun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"

	"github.com/sagernet/gvisor/pkg/buffer"
	"github.com/sagernet/gvisor/pkg/tcpip"
	"github.com/sagernet/gvisor/pkg/tcpip/adapters/gonet"
	"github.com/sagernet/gvisor/pkg/tcpip/header"
	"github.com/sagernet/gvisor/pkg/tcpip/link/channel"
	"github.com/sagernet/gvisor/pkg/tcpip/network/ipv4"
	"github.com/sagernet/gvisor/pkg/tcpip/network/ipv6"
	"github.com/sagernet/gvisor/pkg/tcpip/stack"
	"github.com/sagernet/gvisor/pkg/tcpip/transport/icmp"
	"github.com/sagernet/gvisor/pkg/tcpip/transport/tcp"
	"github.com/sagernet/gvisor/pkg/tcpip/transport/udp"
	"github.com/sagernet/gvisor/pkg/waiter"
)

// Device moves whole IP packets. Read returns exactly one packet; Write sends exactly one.
type Device interface {
	io.ReadWriteCloser
}

// Handler receives flows. Both methods own the connection and must close it.
type Handler interface {
	HandleTCP(conn net.Conn, src, dst netip.AddrPort)
	HandleUDP(conn net.Conn, src, dst netip.AddrPort)
}

type Options struct {
	Device  Device
	MTU     int
	Handler Handler
	Logf    func(format string, args ...any)
}

// Stack is a running userspace stack bound to a Device.
type Stack struct {
	s      *stack.Stack
	ep     *channel.Endpoint
	dev    Device
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
	logf   func(string, ...any)
}

const nicID = 1

func New(o Options) (*Stack, error) {
	if o.MTU == 0 {
		o.MTU = 1400
	}
	logf := o.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol, icmp.NewProtocol4, icmp.NewProtocol6},
	})
	ep := channel.New(1024, uint32(o.MTU), "")
	if err := s.CreateNIC(nicID, ep); err != nil {
		return nil, fmt.Errorf("create nic: %v", err)
	}
	// Accept packets for ANY destination and let us answer as that destination.
	s.SetPromiscuousMode(nicID, true)
	s.SetSpoofing(nicID, true)
	s.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: nicID},
		{Destination: header.IPv6EmptySubnet, NIC: nicID},
	})
	sack := tcpip.TCPSACKEnabled(true)
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &sack)
	rcv := tcpip.TCPReceiveBufferSizeRangeOption{Min: 4 << 10, Default: 256 << 10, Max: 4 << 20}
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &rcv)
	snd := tcpip.TCPSendBufferSizeRangeOption{Min: 4 << 10, Default: 256 << 10, Max: 4 << 20}
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &snd)
	mod := tcpip.TCPModerateReceiveBufferOption(true)
	s.SetTransportProtocolOption(tcp.ProtocolNumber, &mod)

	st := &Stack{s: s, ep: ep, dev: o.Device, logf: logf}

	tf := tcp.NewForwarder(s, 0, 2048, func(r *tcp.ForwarderRequest) {
		id := r.ID()
		var wq waiter.Queue
		tep, err := r.CreateEndpoint(&wq)
		if err != nil {
			r.Complete(true) // RST
			return
		}
		r.Complete(false)
		tep.SocketOptions().SetDelayOption(false)
		conn := gonet.NewTCPConn(&wq, tep)
		src := toAddrPort(id.RemoteAddress, id.RemotePort)
		dst := toAddrPort(id.LocalAddress, id.LocalPort)
		go o.Handler.HandleTCP(conn, src, dst)
	})
	s.SetTransportProtocolHandler(tcp.ProtocolNumber, tf.HandlePacket)

	uf := udp.NewForwarder(s, func(r *udp.ForwarderRequest) bool {
		id := r.ID()
		var wq waiter.Queue
		uep, err := r.CreateEndpoint(&wq)
		if err != nil {
			return false
		}
		conn := gonet.NewUDPConn(&wq, uep)
		src := toAddrPort(id.RemoteAddress, id.RemotePort)
		dst := toAddrPort(id.LocalAddress, id.LocalPort)
		go o.Handler.HandleUDP(conn, src, dst)
		return true
	})
	s.SetTransportProtocolHandler(udp.ProtocolNumber, uf.HandlePacket)

	ctx, cancel := context.WithCancel(context.Background())
	st.cancel = cancel
	st.wg.Add(2)
	go st.readLoop(o.MTU)
	go st.writeLoop(ctx)
	return st, nil
}

func toAddrPort(a tcpip.Address, p uint16) netip.AddrPort {
	ip, _ := netip.AddrFromSlice(a.AsSlice())
	return netip.AddrPortFrom(ip.Unmap(), p)
}

// device -> stack
func (st *Stack) readLoop(mtu int) {
	defer st.wg.Done()
	buf := make([]byte, mtu+64)
	for {
		n, err := st.dev.Read(buf)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && !errors.Is(err, os.ErrClosed) {
				st.logf("tun read: %v", err)
			}
			return
		}
		if n < 1 {
			continue
		}
		var proto tcpip.NetworkProtocolNumber
		switch buf[0] >> 4 {
		case 4:
			proto = header.IPv4ProtocolNumber
		case 6:
			proto = header.IPv6ProtocolNumber
		default:
			continue
		}
		pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(append([]byte(nil), buf[:n]...))})
		st.ep.InjectInbound(proto, pkt)
		pkt.DecRef()
	}
}

// stack -> device
func (st *Stack) writeLoop(ctx context.Context) {
	defer st.wg.Done()
	for {
		pkt := st.ep.ReadContext(ctx)
		if pkt == nil {
			return
		}
		b := pkt.ToView().AsSlice()
		_, err := st.dev.Write(b)
		pkt.DecRef()
		if err != nil {
			if ctx.Err() == nil {
				st.logf("tun write: %v", err)
			}
			return
		}
	}
}

// Close stops the stack and closes the device.
func (st *Stack) Close() error {
	st.once.Do(func() {
		st.cancel()
		st.dev.Close()
		st.s.Close()
		st.ep.Close()
		st.wg.Wait()
	})
	return nil
}
