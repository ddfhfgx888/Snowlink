package frame

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"strconv"
)

// Address encoding (SOCKS5-like):
//   0x01 IPv4(4) port(2) | 0x03 len(1) domain port(2) | 0x04 IPv6(16) port(2)

var ErrBadAddr = errors.New("frame: bad address")

// AppendAddr appends the encoding of "host:port".
func AppendAddr(b []byte, hostport string) ([]byte, error) {
	host, ps, err := net.SplitHostPort(hostport)
	if err != nil {
		return b, ErrBadAddr
	}
	port, err := strconv.Atoi(ps)
	if err != nil || port < 0 || port > 65535 {
		return b, ErrBadAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.Is4() {
			a := ip.As4()
			b = append(b, 1)
			b = append(b, a[:]...)
		} else {
			a := ip.As16()
			b = append(b, 4)
			b = append(b, a[:]...)
		}
	} else {
		if len(host) == 0 || len(host) > 255 {
			return b, ErrBadAddr
		}
		b = append(b, 3, byte(len(host)))
		b = append(b, host...)
	}
	return binary.BigEndian.AppendUint16(b, uint16(port)), nil
}

// ParseAddr decodes an address and returns "host:port" and bytes consumed.
func ParseAddr(b []byte) (string, int, error) {
	if len(b) < 1 {
		return "", 0, ErrBadAddr
	}
	var host string
	var n int
	switch b[0] {
	case 1:
		if len(b) < 7 {
			return "", 0, ErrBadAddr
		}
		host = netip.AddrFrom4([4]byte(b[1:5])).String()
		n = 5
	case 4:
		if len(b) < 19 {
			return "", 0, ErrBadAddr
		}
		host = netip.AddrFrom16([16]byte(b[1:17])).String()
		n = 17
	case 3:
		if len(b) < 2 || len(b) < 2+int(b[1])+2 || b[1] == 0 {
			return "", 0, ErrBadAddr
		}
		host = string(b[2 : 2+int(b[1])])
		n = 2 + int(b[1])
	default:
		return "", 0, ErrBadAddr
	}
	port := binary.BigEndian.Uint16(b[n : n+2])
	return net.JoinHostPort(host, strconv.Itoa(int(port))), n + 2, nil
}
