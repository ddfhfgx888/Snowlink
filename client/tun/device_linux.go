package tun

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	// RouteTable holds the default routes that point into the TUN.
	RouteTable   = 0x1c6f
	rulePrioMark = 9000 // fwmark traffic -> main table
	rulePrioExcl = 9001 // exclude_routes -> main table
	rulePrioTUN  = 9100 // everything else -> RouteTable
)

// OpenDevice creates (or adopts) the TUN device and, when AutoRoute is set, installs policy routing.
func OpenDevice(c DeviceConfig) (*Opened, error) {
	logf := c.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if c.FD >= 0 {
		// Dup the caller-owned fd (e.g. Android VpnService fd) so closing the
		// TUN stack during profile switches does not invalidate the original fd.
		dupFD, err := unix.Dup(c.FD)
		if err != nil {
			return nil, fmt.Errorf("dup tun fd: %w", err)
		}
		unix.CloseOnExec(dupFD)
		if err := unix.SetNonblock(dupFD, true); err != nil {
			unix.Close(dupFD)
			return nil, err
		}
		f := os.NewFile(uintptr(dupFD), "tun")
		return &Opened{Device: f, IPv6: c.Addr6.IsValid()}, nil
	}
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/net/tun: %w (need root or CAP_NET_ADMIN)", err)
	}
	ifr, err := unix.NewIfreq(c.Name)
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("TUNSETIFF %s: %w", c.Name, err)
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "/dev/net/tun")
	var undo []func() error
	cleanup := func() error {
		var first error
		for i := len(undo) - 1; i >= 0; i-- {
			if err := undo[i](); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	fail := func(err error) (*Opened, error) {
		f.Close()
		cleanup()
		return nil, err
	}

	link, err := netlink.LinkByName(c.Name)
	if err != nil {
		return fail(err)
	}
	if c.MTU > 0 {
		if err := netlink.LinkSetMTU(link, c.MTU); err != nil {
			return fail(fmt.Errorf("set mtu: %w", err))
		}
	}
	for _, p := range []netip.Prefix{c.Addr4, c.Addr6} {
		if !p.IsValid() {
			continue
		}
		_, ipn, _ := net.ParseCIDR(p.String())
		ipn.IP = net.IP(p.Addr().AsSlice())
		if err := netlink.AddrAdd(link, &netlink.Addr{IPNet: ipn}); err != nil {
			if p.Addr().Is6() && (errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EAFNOSUPPORT)) {
				logf("kernel has no IPv6 support; running IPv4-only")
				c.Addr6, c.StrictRoute = netip.Prefix{}, false
				continue
			}
			return fail(fmt.Errorf("add address %v: %w", p, err))
		}
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fail(fmt.Errorf("link up: %w", err))
	}
	if c.AutoRoute {
		u, err := autoRoute(link, c)
		undo = append(undo, u...)
		if err != nil {
			return fail(err)
		}
	}
	return &Opened{Device: f, Cleanup: cleanup, IPv6: c.Addr6.IsValid()}, nil
}

func autoRoute(link netlink.Link, c DeviceConfig) ([]func() error, error) {
	var undo []func() error
	idx := link.Attrs().Index
	addRoute := func(r *netlink.Route) error {
		if err := netlink.RouteAdd(r); err != nil {
			return err
		}
		undo = append(undo, func() error { return netlink.RouteDel(r) })
		return nil
	}
	addRule := func(r *netlink.Rule) error {
		if err := netlink.RuleAdd(r); err != nil {
			return err
		}
		undo = append(undo, func() error { return netlink.RuleDel(r) })
		return nil
	}
	_, v4def, _ := net.ParseCIDR("0.0.0.0/0")
	_, v6def, _ := net.ParseCIDR("::/0")
	if err := addRoute(&netlink.Route{LinkIndex: idx, Dst: v4def, Table: RouteTable, Scope: netlink.SCOPE_LINK}); err != nil {
		return undo, fmt.Errorf("route v4: %w", err)
	}
	switch {
	case c.Addr6.IsValid():
		if err := addRoute(&netlink.Route{LinkIndex: idx, Dst: v6def, Table: RouteTable, Scope: netlink.SCOPE_LINK}); err != nil {
			return undo, fmt.Errorf("route v6: %w", err)
		}
	case c.StrictRoute:
		// no v6 on the TUN: make v6 fail instead of leaking around it
		if err := addRoute(&netlink.Route{Dst: v6def, Table: RouteTable, Type: unix.RTN_UNREACHABLE}); err != nil {
			return undo, fmt.Errorf("v6 unreachable: %w", err)
		}
	}
	for _, fam := range []int{unix.AF_INET, unix.AF_INET6} {
		if fam == unix.AF_INET6 && !c.Addr6.IsValid() && !c.StrictRoute {
			continue
		}
		mk := func(prio int) *netlink.Rule {
			r := netlink.NewRule()
			r.Family = fam
			r.Priority = prio
			return r
		}
		r := mk(rulePrioMark)
		r.Mark, r.Mask, r.Table = uint32(c.Mark), ptrU32(0xffffffff), unix.RT_TABLE_MAIN
		if err := addRule(r); err != nil {
			return undo, fmt.Errorf("mark rule: %w", err)
		}
		for _, ex := range c.ExcludeRoutes {
			if ex.Addr().Is4() != (fam == unix.AF_INET) {
				continue
			}
			_, dst, _ := net.ParseCIDR(ex.String())
			r := mk(rulePrioExcl)
			r.Dst, r.Table = dst, unix.RT_TABLE_MAIN
			if err := addRule(r); err != nil {
				return undo, fmt.Errorf("exclude rule %v: %w", ex, err)
			}
		}
		r = mk(rulePrioTUN)
		r.Table = RouteTable
		if err := addRule(r); err != nil {
			return undo, fmt.Errorf("tun rule: %w", err)
		}
	}
	return undo, nil
}

func ptrU32(v uint32) *uint32 { return &v }

var _ = errors.New
