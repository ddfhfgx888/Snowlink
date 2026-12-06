// Package dnsx implements the client's DNS handling: fake-IP allocation,
// query answering and resolvers that go through a caller-supplied dialer.
package dnsx

import (
	"net/netip"
	"sync"
)

// Pool hands out fake addresses from one prefix and remembers the reverse mapping.
// When the pool is exhausted the oldest mapping is recycled.
type Pool struct {
	mu     sync.Mutex
	base   netip.Addr
	size   uint64 // usable addresses
	next   uint64
	byHost map[string]uint64
	byIdx  map[uint64]string
	v6     bool
}

// NewPool creates a pool over p. The first address (network) and, for v4, the second (.1, the stack itself) are reserved.
func NewPool(p netip.Prefix) *Pool {
	p = p.Masked()
	hostBits := p.Addr().BitLen() - p.Bits()
	if hostBits > 20 {
		hostBits = 20 // cap at ~1M entries
	}
	total := uint64(1) << uint(hostBits)
	usable := uint64(1)
	if total > 4 {
		usable = total - 4
	} else if total > 2 {
		usable = total - 2
	}
	return &Pool{base: p.Addr(), size: usable, v6: p.Addr().Is6(),
		byHost: map[string]uint64{}, byIdx: map[uint64]string{}}
}

func (p *Pool) addrAt(i uint64) netip.Addr {
	off := i + 2 // skip network and .1
	if p.v6 {
		b := p.base.As16()
		for k := 15; k >= 8 && off > 0; k-- {
			s := uint64(b[k]) + (off & 0xff)
			b[k] = byte(s)
			off = off>>8 + s>>8
		}
		return netip.AddrFrom16(b)
	}
	b := p.base.As4()
	for k := 3; k >= 0 && off > 0; k-- {
		s := uint64(b[k]) + (off & 0xff)
		b[k] = byte(s)
		off = off>>8 + s>>8
	}
	return netip.AddrFrom4(b)
}

func (p *Pool) indexOf(a netip.Addr) (uint64, bool) {
	a = a.Unmap()
	if a.Is6() != p.v6 {
		return 0, false
	}
	var off uint64
	if p.v6 {
		x, b := a.As16(), p.base.As16()
		for k := 0; k < 8; k++ {
			if x[k] != b[k] {
				return 0, false
			}
		}
		for k := 8; k < 16; k++ {
			off = off<<8 | uint64(x[k])
		}
		var bo uint64
		for k := 8; k < 16; k++ {
			bo = bo<<8 | uint64(b[k])
		}
		if off < bo {
			return 0, false
		}
		off -= bo
	} else {
		x, b := a.As4(), p.base.As4()
		xo := uint64(x[0])<<24 | uint64(x[1])<<16 | uint64(x[2])<<8 | uint64(x[3])
		bo := uint64(b[0])<<24 | uint64(b[1])<<16 | uint64(b[2])<<8 | uint64(b[3])
		if xo < bo {
			return 0, false
		}
		off = xo - bo
	}
	if off < 2 {
		return 0, false
	}
	off -= 2
	if off >= p.size {
		return 0, false
	}
	return off, true
}

// Alloc returns the fake address for host, allocating one if needed.
func (p *Pool) Alloc(host string) netip.Addr {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i, ok := p.byHost[host]; ok {
		return p.addrAt(i)
	}
	i := p.next % p.size
	p.next++
	if old, ok := p.byIdx[i]; ok {
		delete(p.byHost, old)
	}
	p.byHost[host] = i
	p.byIdx[i] = host
	return p.addrAt(i)
}

// Lookup maps a fake address back to its domain.
func (p *Pool) Lookup(a netip.Addr) (string, bool) {
	i, ok := p.indexOf(a)
	if !ok {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.byIdx[i]
	return h, ok
}

// Contains reports whether a lies inside the pool range (allocated or not).
func (p *Pool) Contains(a netip.Addr) bool { _, ok := p.indexOf(a); return ok }

// Len returns the number of live mappings.
func (p *Pool) Len() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.byHost) }
