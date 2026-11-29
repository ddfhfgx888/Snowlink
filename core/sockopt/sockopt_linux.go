//go:build linux

// Package sockopt applies TCP tuning (protocol-spec v0.3 §7.2).
package sockopt

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// TuneServer sets BBR and a not-sent low watermark on a TCP socket.
// Errors are ignored: the kernel may lack BBR.
func TuneServer(c net.Conn, cc string, notsentLowat int) {
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return
	}
	raw, err := tc.SyscallConn()
	if err != nil {
		return
	}
	raw.Control(func(fd uintptr) {
		if cc != "" {
			unix.SetsockoptString(int(fd), unix.IPPROTO_TCP, unix.TCP_CONGESTION, cc)
		}
		if notsentLowat > 0 {
			unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT, notsentLowat)
		}
	})
}

// Info is a subset of TCP_INFO.
type Info struct {
	RTTus, MinRTTus uint32
	Retrans         uint32
	SegsOut         uint32
	DeliveryRate    uint64
	Cwnd            uint32
}

// GetInfo reads TCP_INFO.
func GetInfo(c net.Conn) (Info, bool) {
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return Info{}, false
	}
	raw, err := tc.SyscallConn()
	if err != nil {
		return Info{}, false
	}
	var ti *unix.TCPInfo
	raw.Control(func(fd uintptr) { ti, err = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO) })
	if err != nil || ti == nil {
		return Info{}, false
	}
	return Info{RTTus: ti.Rtt, MinRTTus: ti.Min_rtt, Retrans: ti.Total_retrans, SegsOut: ti.Segs_out, DeliveryRate: ti.Delivery_rate, Cwnd: ti.Snd_cwnd}, true
}

var _ = syscall.AF_INET
