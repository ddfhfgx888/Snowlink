//go:build windows

package tun

import (
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wintun"
)

// UNTESTED on real Windows: cross-compiled only. Needs wintun.dll next to the executable and
// administrator rights.

type winDev struct {
	ad      *wintun.Adapter
	sess    wintun.Session
	once    sync.Once
	closing chan struct{}
}

func (d *winDev) Read(p []byte) (int, error) {
	for {
		pkt, err := d.sess.ReceivePacket()
		if err == nil {
			n := copy(p, pkt)
			d.sess.ReleaseReceivePacket(pkt)
			return n, nil
		}
		if !errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
			return 0, err
		}
		select {
		case <-d.closing:
			return 0, errors.New("closed")
		default:
		}
		windows.WaitForSingleObject(d.sess.ReadWaitEvent(), 500)
	}
}

func (d *winDev) Write(p []byte) (int, error) {
	b, err := d.sess.AllocateSendPacket(len(p))
	if err != nil {
		return 0, err
	}
	copy(b, p)
	d.sess.SendPacket(b)
	return len(p), nil
}

func (d *winDev) Close() error {
	d.once.Do(func() {
		close(d.closing)
		d.sess.End()
		d.ad.Close()
	})
	return nil
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func mask4(bits int) string {
	m := uint32(0xffffffff) << (32 - bits)
	return fmt.Sprintf("%d.%d.%d.%d", m>>24, m>>16&255, m>>8&255, m&255)
}

func OpenDevice(c DeviceConfig) (*Opened, error) {
	if c.FD >= 0 {
		return nil, errors.New("tun: fd mode is Android-only")
	}
	logf := c.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ad, err := wintun.CreateAdapter(c.Name, "snowlink", nil)
	if err != nil {
		return nil, fmt.Errorf("wintun CreateAdapter: %w (wintun.dll next to the exe? running as administrator?)", err)
	}
	sess, err := ad.StartSession(0x800000)
	if err != nil {
		ad.Close()
		return nil, err
	}
	dev := &winDev{ad: ad, sess: sess, closing: make(chan struct{})}
	var undo []func()
	cleanup := func() error {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		return nil
	}
	fail := func(err error) (*Opened, error) { dev.Close(); cleanup(); return nil, err }
	time.Sleep(300 * time.Millisecond) // the interface appears asynchronously
	a4 := c.Addr4
	if err := run("netsh", "interface", "ip", "set", "address", "name="+c.Name, "static", a4.Addr().String(), mask4(a4.Bits())); err != nil {
		return fail(err)
	}
	run("netsh", "interface", "ipv4", "set", "subinterface", c.Name, fmt.Sprintf("mtu=%d", c.MTU), "store=active")
	hasV6 := false
	if c.Addr6.IsValid() {
		if err := run("netsh", "interface", "ipv6", "add", "address", c.Name, c.Addr6.String()); err != nil {
			logf("ipv6 address failed, running IPv4-only: %v", err)
		} else {
			hasV6 = true
		}
	}
	if c.AutoRoute {
		gw := a4.Addr().String()
		for _, r := range [][2]string{{"0.0.0.0", "128.0.0.0"}, {"128.0.0.0", "128.0.0.0"}} { // two /1 routes beat the default
			r := r
			if err := run("route", "add", r[0], "mask", r[1], gw, "metric", "1"); err != nil {
				return fail(err)
			}
			undo = append(undo, func() { run("route", "delete", r[0], "mask", r[1], gw) })
		}
		if hasV6 {
			for _, p := range []string{"::/1", "8000::/1"} {
				p := p
				if err := run("netsh", "interface", "ipv6", "add", "route", p, c.Name, "metric=1"); err != nil {
					return fail(err)
				}
				undo = append(undo, func() { run("netsh", "interface", "ipv6", "delete", "route", p, c.Name) })
			}
		}
		if len(c.ExcludeRoutes) > 0 {
			logf("exclude_routes are not implemented on Windows yet; engine sockets bypass the TUN via IP_UNICAST_IF instead")
		}
	}
	return &Opened{Device: dev, Cleanup: cleanup, IPv6: hasV6}, nil
}

var _ = netip.Prefix{}
