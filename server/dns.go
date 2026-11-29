package server

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"time"
)

// resolver resolves target names on the server (spec §3.3: saves the client one RTT per name).
type resolver struct {
	r      *net.Resolver
	prefer string
	max    int
	mu     sync.Mutex
	cache  map[string]dnsEntry
	group  map[string]*dnsCall
}

type dnsEntry struct {
	addrs []netip.Addr
	exp   time.Time
}

type dnsCall struct {
	done  chan struct{}
	addrs []netip.Addr
	err   error
}

func newResolver(c DNSConfig) *resolver {
	r := &resolver{prefer: c.Prefer, max: c.CacheSize, cache: map[string]dnsEntry{}, group: map[string]*dnsCall{}}
	if len(c.Servers) == 0 {
		r.r = net.DefaultResolver
	} else {
		servers := c.Servers
		d := net.Dialer{Timeout: 3 * time.Second}
		r.r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, servers[rand.IntN(len(servers))])
		}}
	}
	return r
}

var errNoAddr = errors.New("no address")

func (r *resolver) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip.Unmap()}, nil
	}
	now := time.Now()
	r.mu.Lock()
	if e, ok := r.cache[host]; ok && now.Before(e.exp) {
		r.mu.Unlock()
		return e.addrs, nil
	}
	if c, ok := r.group[host]; ok {
		r.mu.Unlock()
		select {
		case <-c.done:
			return c.addrs, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &dnsCall{done: make(chan struct{})}
	r.group[host] = c
	r.mu.Unlock()

	ips, err := r.r.LookupNetIP(ctx, "ip", host)
	var addrs []netip.Addr
	for _, ip := range ips {
		addrs = append(addrs, ip.Unmap())
	}
	if err == nil && len(addrs) == 0 {
		err = errNoAddr
	}
	addrs = r.order(addrs)
	c.addrs, c.err = addrs, err
	r.mu.Lock()
	delete(r.group, host)
	if err == nil {
		if len(r.cache) >= r.max {
			for k := range r.cache { // evict an arbitrary entry
				delete(r.cache, k)
				break
			}
		}
		r.cache[host] = dnsEntry{addrs: addrs, exp: now.Add(60 * time.Second)}
	}
	r.mu.Unlock()
	close(c.done)
	return addrs, err
}

func (r *resolver) order(a []netip.Addr) []netip.Addr {
	if r.prefer == "" || len(a) < 2 {
		return a
	}
	want6 := r.prefer == "ipv6"
	out := make([]netip.Addr, 0, len(a))
	for _, ip := range a {
		if ip.Is6() == want6 {
			out = append(out, ip)
		}
	}
	for _, ip := range a {
		if ip.Is6() != want6 {
			out = append(out, ip)
		}
	}
	return out
}

func isPrivate(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() ||
		netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}
