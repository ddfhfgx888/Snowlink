// Package inbound implements the local SOCKS5 and HTTP proxy listeners.
package inbound

import (
	"context"
	"net"
)

// UDPSession carries datagrams for one client association.
type UDPSession interface {
	Send(dest string, p []byte) error
	Close() error
}

// Handler is implemented by the engine. DialTCP returns a connection already routed (proxy/direct)
// or an error (including a block).
type Handler interface {
	DialTCP(ctx context.Context, hostport, src string) (net.Conn, error)
	OpenUDP(ctx context.Context, src string, onRecv func(from string, p []byte)) (UDPSession, error)
}

// Server is a running listener.
type Server interface {
	Addr() net.Addr
	Close() error
}
