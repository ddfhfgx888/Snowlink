package inbound

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
)

// Relay copies both directions and closes both ends when finished. A hard error on one direction
// closes both immediately; a clean EOF half-closes the other side.
func Relay(a, b net.Conn) {
	var wg sync.WaitGroup
	var failed atomic.Bool
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, err := io.Copy(dst, src)
		if err != nil && !errors.Is(err, io.EOF) {
			failed.Store(true)
			a.Close()
			b.Close()
			return
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		} else {
			dst.Close()
		}
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	a.Close()
	b.Close()
}
