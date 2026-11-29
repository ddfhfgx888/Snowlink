//go:build windows

package engine

import "unsafe"

func unsafePtr(p *uint32) unsafe.Pointer { return unsafe.Pointer(p) }
