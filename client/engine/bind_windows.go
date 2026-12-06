//go:build windows

package engine

import (
	"encoding/binary"
	"net"
	"strings"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Sockets the engine opens are pinned to the physical interface with
// IP_UNICAST_IF / IPV6_UNICAST_IF so they never enter the TUN.

var (
	physIf4 atomic.Uint32
	physIf6 atomic.Uint32
)

const ipUnicastIf = 31

func bestIf4() uint32 {
	var idx uint32
	proc := windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetBestInterface")
	addr := binary.LittleEndian.Uint32([]byte{1, 1, 1, 1})
	if r, _, _ := proc.Call(uintptr(addr), uintptr(unsafePtr(&idx))); r != 0 {
		return 0
	}
	return idx
}

func bestIf6() uint32 {
	var idx uint32
	proc := windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetBestInterfaceEx")
	sa := windows.RawSockaddrInet6{
		Family: windows.AF_INET6,
		Addr:   [16]byte{0x26, 0x06, 0x47, 0x00, 0x47, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0x11, 0x11},
	}
	if r, _, _ := proc.Call(uintptr(unsafe.Pointer(&sa)), uintptr(unsafePtr(&idx))); r != 0 {
		return 0
	}
	return idx
}

func isInterfaceNamed(idx uint32, tunName string) bool {
	if idx == 0 || tunName == "" {
		return false
	}
	ifi, err := net.InterfaceByIndex(int(idx))
	if err != nil {
		return false
	}
	return strings.EqualFold(ifi.Name, tunName)
}

func (e *Engine) refreshPhysicalIf(tunName string) {
	if i := bestIf4(); i != 0 && !isInterfaceNamed(i, tunName) {
		physIf4.Store(i)
	}
	if i := bestIf6(); i != 0 && !isInterfaceNamed(i, tunName) {
		physIf6.Store(i)
	}
}

func (e *Engine) bindPhysical(fd uintptr, network string) error {
	if !e.sockMrk.Load() {
		return nil
	}
	h := windows.Handle(fd)
	if !strings.HasSuffix(network, "6") {
		if idx := physIf4.Load(); idx != 0 {
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], idx)
			windows.SetsockoptInt(h, windows.IPPROTO_IP, ipUnicastIf, int(binary.LittleEndian.Uint32(b[:])))
		}
	}
	if !strings.HasSuffix(network, "4") {
		idx := physIf6.Load()
		if idx == 0 {
			idx = physIf4.Load()
		}
		if idx != 0 {
			windows.SetsockoptInt(h, windows.IPPROTO_IPV6, ipUnicastIf, int(idx))
		}
	}
	return nil
}
