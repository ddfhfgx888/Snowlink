package tun

import (
	"io"
	"net/netip"
)

// DeviceConfig describes the TUN device to open.
type DeviceConfig struct {
	Name          string
	MTU           int
	Addr4         netip.Prefix // e.g. 198.18.0.1/15
	Addr6         netip.Prefix // optional
	FD            int          // >=0: use this already-configured fd (Android VpnService); no routes are touched
	AutoRoute     bool
	StrictRoute   bool
	ExcludeRoutes []netip.Prefix
	Mark          int // Linux: packets with this fwmark bypass the TUN
	Logf          func(format string, args ...any)
}

// Opened is a device plus the undo for everything OpenDevice changed on the system.
type Opened struct {
	Device  Device
	Cleanup func() error
	IPv6    bool // false when the device (or kernel) has no IPv6: DNS must then not hand out v6 fake addresses
}

func (o *Opened) Close() error {
	var err error
	if o.Device != nil {
		err = o.Device.Close()
	}
	if o.Cleanup != nil {
		if e := o.Cleanup(); e != nil && err == nil {
			err = e
		}
	}
	return err
}

var _ io.Closer = (*Opened)(nil)
