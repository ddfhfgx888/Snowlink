// Package fakeup is a loopback stand-in for the snowlink protocol core, for tests and for UI
// development before the real core exists. It is NOT the protocol: it dials targets directly,
// optionally through a redirect table, and records the exact target strings it was asked for so
// tests can assert on DNS-leak behaviour (proxy targets must be domain names, not IPs).
package fakeup

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	api "snowlink.local/api"
)

// Up implements the engine's Upstream interface.
type Up struct {
	mu       sync.Mutex
	redirect map[string]string // "host:port" -> real "ip:port"
	tcpLog   []string
	udpLog   []string
	obs      api.Observer
	closed   bool
	state    api.State

	Latency  time.Duration // added before every dial completes
	FailDial atomic.Bool   // when true DialTCP returns a DialError (refused)

	up, down atomic.Uint64
	streams  atomic.Int64
	udps     atomic.Int64
	resets   atomic.Int64
}

func New() *Up { return &Up{redirect: map[string]string{}} }

// Redirect maps a target string to a real local address.
func (u *Up) Redirect(target, real string) {
	u.mu.Lock()
	u.redirect[target] = real
	u.mu.Unlock()
}

// TCPTargets returns every target passed to DialTCP so far.
func (u *Up) TCPTargets() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.tcpLog...)
}

// UDPTargets returns every destination written through ListenUDP so far.
func (u *Up) UDPTargets() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.udpLog...)
}

// ResetCount returns how many times ResetNetwork was called.
func (u *Up) ResetCount() int { return int(u.resets.Load()) }

func (u *Up) Start(ctx context.Context) error {
	u.setState(api.StateReady)
	return nil
}

func (u *Up) Close() error {
	u.mu.Lock()
	u.closed = true
	u.mu.Unlock()
	u.setState(api.StateClosed)
	return nil
}

func (u *Up) setState(s api.State) {
	u.mu.Lock()
	u.state = s
	o := u.obs
	u.mu.Unlock()
	if o != nil {
		go o.OnState(s)
	}
}

func (u *Up) real(target string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if r, ok := u.redirect[target]; ok {
		return r
	}
	return target
}

func (u *Up) DialTCP(ctx context.Context, target string) (net.Conn, error) {
	u.mu.Lock()
	closed := u.closed
	u.tcpLog = append(u.tcpLog, target)
	u.mu.Unlock()
	if closed {
		return nil, api.ErrClosed
	}
	if u.FailDial.Load() {
		return nil, &api.DialError{Target: target, Code: 2, Msg: "fakeup: forced failure"}
	}
	if u.Latency > 0 {
		select {
		case <-time.After(u.Latency):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", u.real(target))
	if err != nil {
		return nil, &api.DialError{Target: target, Code: 2, Msg: err.Error()}
	}
	u.streams.Add(1)
	return &countConn{Conn: c, u: u}, nil
}

func (u *Up) DialTCPWait(ctx context.Context, target string) (net.Conn, error) {
	return u.DialTCP(ctx, target)
}

type countConn struct {
	net.Conn
	u    *Up
	once sync.Once
}

func (c *countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.u.down.Add(uint64(n))
	return n, err
}
func (c *countConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.u.up.Add(uint64(n))
	return n, err
}
func (c *countConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}
func (c *countConn) Close() error {
	c.once.Do(func() { c.u.streams.Add(-1) })
	return c.Conn.Close()
}

func (u *Up) ListenUDP(ctx context.Context) (api.UDPConn, error) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	u.udps.Add(1)
	return &udpConn{pc: pc, u: u}, nil
}

type udpConn struct {
	pc   net.PacketConn
	u    *Up
	once sync.Once
}

func (c *udpConn) WriteTo(p []byte, target string) (int, error) {
	c.u.mu.Lock()
	c.u.udpLog = append(c.u.udpLog, target)
	c.u.mu.Unlock()
	ra, err := net.ResolveUDPAddr("udp", c.u.real(target))
	if err != nil {
		return 0, err
	}
	c.u.up.Add(uint64(len(p)))
	return c.pc.WriteTo(p, ra)
}

func (c *udpConn) ReadFrom(p []byte) (int, string, error) {
	n, a, err := c.pc.ReadFrom(p)
	if err != nil {
		return 0, "", err
	}
	c.u.down.Add(uint64(n))
	return n, a.String(), nil
}
func (c *udpConn) SetReadDeadline(t time.Time) error { return c.pc.SetReadDeadline(t) }
func (c *udpConn) Close() error {
	c.once.Do(func() { c.u.udps.Add(-1) })
	return c.pc.Close()
}

func (u *Up) SetObserver(o api.Observer) { u.mu.Lock(); u.obs = o; u.mu.Unlock() }

func (u *Up) Stats() api.Stats {
	return api.Stats{UpBytes: u.up.Load(), DownBytes: u.down.Load(), ActiveStreams: int(u.streams.Load()),
		ActiveUDP: int(u.udps.Load()), Mode: "tcp", Congestion: "stable"}
}

func (u *Up) Health() []api.PathHealth {
	return []api.PathHealth{{Endpoint: "fake:0", Score: 100, UDPState: "off", RTT: u.Latency, MinRTT: u.Latency}}
}

func (u *Up) ResetNetwork() { u.resets.Add(1) }

var _ = errors.New
