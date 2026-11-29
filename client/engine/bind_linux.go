package engine

import "syscall"

func (e *Engine) bindPhysical(fd uintptr, network string) error {
	if !e.sockMrk.Load() {
		return nil
	}
	return syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, SocketMark)
}

func (e *Engine) refreshPhysicalIf(string) {}
