package engine

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"snowlink.local/client/tun"
)

type tunHandle struct{ active atomic.Bool }

func (e *Engine) tunActive() bool { return e.tunState.active.Load() }

type tunCloser struct {
	e      *Engine
	stack  *tun.Stack
	opened *tun.Opened
}

func (t *tunCloser) Close() error {
	err := t.stack.Close()
	if cerr := t.opened.Cleanup; cerr != nil {
		if e := cerr(); e != nil && err == nil {
			err = e
		}
	}
	t.e.tunState.active.Store(false)
	t.e.sockMrk.Store(false)
	t.e.logf("info", "tun closed")
	return err
}

func (e *Engine) startTUN(ctx context.Context) (io.Closer, error) {
	c := e.cfg.TUN
	dc := tun.DeviceConfig{Name: c.Name, MTU: c.MTU, FD: c.FD, AutoRoute: *c.AutoRoute, StrictRoute: *c.StrictRoute,
		Mark: SocketMark, Logf: func(f string, a ...any) { e.logf("debug", f, a...) }}
	var err error
	if dc.Addr4, err = netip.ParsePrefix(c.Address); err != nil {
		return nil, err
	}
	if c.AddressV6 != "" {
		if dc.Addr6, err = netip.ParsePrefix(c.AddressV6); err != nil {
			return nil, err
		}
	}
	for _, r := range c.ExcludeRoutes {
		p, err := netip.ParsePrefix(r)
		if err != nil {
			return nil, err
		}
		dc.ExcludeRoutes = append(dc.ExcludeRoutes, p)
	}
	if c.FD < 0 {
		e.refreshPhysicalIf(c.Name) // Windows: remember the physical NIC before routes change
		// From here on every socket the engine opens must bypass the TUN.
		e.sockMrk.Store(true)
	}
	op, err := tun.OpenDevice(dc)
	if err != nil {
		e.sockMrk.Store(false)
		return nil, err
	}
	st, err := tun.New(tun.Options{Device: op.Device, MTU: c.MTU, Handler: &tunHandler{e: e},
		Logf: func(f string, a ...any) { e.logf("warn", f, a...) }})
	if err != nil {
		op.Close()
		e.sockMrk.Store(false)
		return nil, err
	}
	if !op.IPv6 {
		e.getDNS().DisableV6()
		e.logf("info", "tun has no IPv6: AAAA answers disabled")
	}
	e.tunState.active.Store(true)
	e.logf("info", "tun up: %s mtu=%d auto_route=%v dns_hijack=%v", c.Address, c.MTU, dc.AutoRoute, *e.cfg.DNS.Hijack)
	return &tunCloser{e: e, stack: st, opened: op}, nil
}

type tunHandler struct{ e *Engine }

func (h *tunHandler) HandleTCP(conn net.Conn, src, dst netip.AddrPort) {
	if dst.Port() == 53 && *h.e.cfg.DNS.Hijack {
		h.dnsOverTCP(conn)
		return
	}
	h.e.ServeTCP(conn, dst, "tun:"+src.String())
}

func (h *tunHandler) dnsOverTCP(conn net.Conn) {
	defer conn.Close()
	for {
		conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		var l [2]byte
		if _, err := io.ReadFull(conn, l[:]); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(l[:]))
		if _, err := io.ReadFull(conn, q); err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		resp, err := h.e.HandleDNS(ctx, q)
		cancel()
		if err != nil {
			return
		}
		out := binary.BigEndian.AppendUint16(nil, uint16(len(resp)))
		if _, err := conn.Write(append(out, resp...)); err != nil {
			return
		}
	}
}

func (h *tunHandler) HandleUDP(conn net.Conn, src, dst netip.AddrPort) {
	defer conn.Close()
	if dst.Port() == 53 && *h.e.cfg.DNS.Hijack {
		buf := make([]byte, 4096)
		for {
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			n, err := conn.Read(buf)
			if err != nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			resp, err := h.e.HandleDNS(ctx, buf[:n])
			cancel()
			if err == nil {
				conn.Write(resp)
			}
		}
	}
	bp := udpBufPool.Get().(*[]byte)
	defer udpBufPool.Put(bp)
	buf := *bp
	// replies always appear to come from dst (what the app sent to), whatever the upstream says
	sess := h.e.openUDP("tun:"+src.String(), func(_ string, p []byte) { conn.Write(p) })
	defer sess.Close()
	for {
		conn.SetReadDeadline(time.Now().Add(120 * time.Second))
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		if err := sess.Send(dst.String(), buf[:n]); err != nil {
			h.e.logf("debug", "udp send %s: %v", dst, err)
		}
	}
}

var _ = fmt.Sprintf
