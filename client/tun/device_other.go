//go:build !linux && !windows

package tun

import (
	"errors"
	"os"
)

// OpenDevice on other platforms only supports an externally provided fd (macOS/iOS are not targets).
func OpenDevice(c DeviceConfig) (*Opened, error) {
	if c.FD >= 0 {
		return &Opened{Device: os.NewFile(uintptr(c.FD), "tun"), IPv6: c.Addr6.IsValid()}, nil
	}
	return nil, errors.New("tun: creating a TUN device is not supported on this platform")
}
