package server

import (
	"bytes"
	"io"
	"net"
)

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// listenNetwork returns the network to listen on addr with: "tcp"/"udp", or
// the 4/6 variant when the same port is listed with both an IPv4 and an IPv6
// address. Go makes a wildcard "tcp" listener (even "0.0.0.0:p") a dual-stack
// IPv6 socket, so "0.0.0.0:p" and "[::]:p" from one list would collide on
// Linux; each one is bound to its own family instead. A lone wildcard stays
// dual-stack.
func listenNetwork(proto, addr string, all []string) string {
	fam := func(a string) (string, int) {
		h, p, err := net.SplitHostPort(a)
		ip := net.ParseIP(h)
		switch {
		case err != nil || ip == nil:
			return p, 0
		case ip.To4() != nil:
			return p, 4
		}
		return p, 6
	}
	port, f := fam(addr)
	if f == 0 {
		return proto
	}
	for _, a := range all {
		if p, g := fam(a); p == port && g != 0 && g != f {
			if f == 4 {
				return proto + "4"
			}
			return proto + "6"
		}
	}
	return proto
}
