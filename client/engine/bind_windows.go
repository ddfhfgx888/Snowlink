//go:build windows

package engine

import (
	"encoding/binary"
	"strings"
	"sync/atomic"

	"golang.org/x/sys/windows"
)

// UNTESTED on real Windows (cross-compiled only). Sockets the engine opens are pinned to the physical
// interface with IP_UNICAST_IF so they never enter the TUN.

var physIf atomic.Uint32

const ipUnicastIf = 31

func bestIf() uint32 {
	var idx uint32
	sa := windows.SockaddrInet4{Addr: [4]byte{1, 1, 1, 1}}
	_ = sa
	// GetBestInterface(1.1.1.1), little-endian address as the API expects
	proc := windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetBestInterface")
	addr := binary.LittleEndian.Uint32([]byte{1, 1, 1, 1})
	if r, _, _ := proc.Call(uintptr(addr), uintptr(unsafePtr(&idx))); r != 0 {
		return 0
	}
	return idx
}

func (e *Engine) refreshPhysicalIf(tunName string) {
	if i := bestIf(); i != 0 {
		if physIf.Load() == 0 || !strings.EqualFold(tunName, "") {
			physIf.Store(i)
		}
	}
}

func (e *Engine) bindPhysical(fd uintptr, network string) error {
	if !e.sockMrk.Load() {
		return nil
	}
	idx := physIf.Load()
	if idx == 0 {
		return nil
	}
	h := windows.Handle(fd)
	if !strings.HasSuffix(network, "6") {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], idx)
		windows.SetsockoptInt(h, windows.IPPROTO_IP, ipUnicastIf, int(binary.LittleEndian.Uint32(b[:])))
	}
	if !strings.HasSuffix(network, "4") {
		windows.SetsockoptInt(h, windows.IPPROTO_IPV6, ipUnicastIf, int(idx))
	}
	return nil
}
