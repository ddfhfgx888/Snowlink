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

	go func() {
		lctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ips, err := r.r.LookupNetIP(lctx, "ip", host)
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
			r.cache[host] = dnsEntry{addrs: addrs, exp: time.Now().Add(60 * time.Second)}
		}
		r.mu.Unlock()
		close(c.done)
	}()

	select {
	case <-c.done:
		return c.addrs, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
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

var specialPrivatePrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // RFC 1122 "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // RFC 6598 CGNAT / Alibaba Cloud metadata
	netip.MustParsePrefix("192.0.0.0/24"),    // RFC 6890 IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),   // RFC 2544 benchmarking / FakeIP
	netip.MustParsePrefix("240.0.0.0/4"),     // RFC 1112 reserved + 255.255.255.255/32 broadcast
	netip.MustParsePrefix("64:ff9b::/96"),    // RFC 6052 NAT64 well-known prefix
	netip.MustParsePrefix("64:ff9b:1::/48"),  // RFC 8215 NAT64 local-use prefix
	netip.MustParsePrefix("100::/64"),        // RFC 6666 discard-only
	netip.MustParsePrefix("fec0::/10"),       // deprecated site-local
}

func isPrivate(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	for _, p := range specialPrivatePrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
