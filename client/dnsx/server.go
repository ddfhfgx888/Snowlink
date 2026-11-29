package dnsx

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"

	"golang.org/x/net/dns/dnsmessage"
	"snowlink.local/client/route"
)

// Mode selects how A/AAAA queries are answered.
type Mode string

const (
	FakeIP Mode = "fakeip"
	Remote Mode = "remote"
)

// Config for Server.
type Config struct {
	Mode      Mode
	FakeV4    netip.Prefix // required in FakeIP mode
	FakeV6    netip.Prefix // optional; invalid = AAAA gets an empty answer in FakeIP mode
	TTL       uint32       // answer TTL for fake answers (default 1)
	BlockAAAA bool

	// Decide returns the routing action for a domain (mode-aware: global => Proxy, direct => Direct).
	Decide func(host string) route.Action
	Direct Resolver // used for names whose action is Direct
	Proxy  Resolver // used for names whose action is Proxy; MUST go through the upstream
}

// Stats are DNS counters. Leaks must stay zero: it counts proxy-routed names that were about to be
// resolved with the direct resolver.
type Stats struct {
	Queries, Fake, Forwarded, Blocked, Errors, Leaks uint64
	FakeEntries                                      int
}

// Server answers DNS queries.
type Server struct {
	cfg  Config
	v4   *Pool
	v6   *Pool
	st   struct{ q, fake, fwd, blocked, errs, leaks atomic.Uint64 }
	mode atomic.Value // Mode
	noV6 atomic.Bool
}

func New(cfg Config) (*Server, error) {
	if cfg.TTL == 0 {
		cfg.TTL = 1
	}
	if cfg.Mode == "" {
		cfg.Mode = FakeIP
	}
	s := &Server{cfg: cfg}
	if cfg.Mode == FakeIP {
		if !cfg.FakeV4.IsValid() {
			return nil, errors.New("dnsx: fakeip mode needs fakeip_v4")
		}
		s.v4 = NewPool(cfg.FakeV4)
		if cfg.FakeV6.IsValid() {
			s.v6 = NewPool(cfg.FakeV6)
		}
	}
	if cfg.Decide == nil {
		cfg.Decide = func(string) route.Action { return route.Proxy }
		s.cfg = cfg
	}
	return s, nil
}

// DisableV6 makes AAAA queries return empty answers (used when the TUN has no IPv6).
func (s *Server) DisableV6() { s.noV6.Store(true) }

// Lookup maps a fake address back to its domain.
func (s *Server) Lookup(a netip.Addr) (string, bool) {
	if s.v4 != nil {
		if h, ok := s.v4.Lookup(a); ok {
			return h, true
		}
	}
	if s.v6 != nil {
		return s.v6.Lookup(a)
	}
	return "", false
}

// IsFake reports whether a is inside a fake range.
func (s *Server) IsFake(a netip.Addr) bool {
	return (s.v4 != nil && s.v4.Contains(a)) || (s.v6 != nil && s.v6.Contains(a))
}

func (s *Server) Stats() Stats {
	st := Stats{Queries: s.st.q.Load(), Fake: s.st.fake.Load(), Forwarded: s.st.fwd.Load(),
		Blocked: s.st.blocked.Load(), Errors: s.st.errs.Load(), Leaks: s.st.leaks.Load()}
	if s.v4 != nil {
		st.FakeEntries += s.v4.Len()
	}
	if s.v6 != nil {
		st.FakeEntries += s.v6.Len()
	}
	return st
}

// LookupHost resolves host for a connection the engine will make itself, using the resolver that
// matches the routing action. It is the only way the engine resolves names.
func (s *Server) LookupHost(ctx context.Context, host string, act route.Action) ([]netip.Addr, error) {
	switch act {
	case route.Proxy:
		return s.lookupBoth(ctx, s.cfg.Proxy, host)
	case route.Direct:
		if s.cfg.Decide(host) == route.Proxy {
			s.st.leaks.Add(1) // a direct lookup for a proxy-routed name: must never happen
			return nil, errors.New("dnsx: refusing direct lookup of proxy-routed name")
		}
		return s.lookupBoth(ctx, s.cfg.Direct, host)
	}
	return nil, errors.New("dnsx: blocked")
}

func (s *Server) lookupBoth(ctx context.Context, r Resolver, host string) ([]netip.Addr, error) {
	if r == nil {
		return nil, errors.New("dnsx: no resolver configured")
	}
	v4, err4 := r.LookupIP(ctx, host, "ip4")
	if len(v4) > 0 {
		return v4, nil
	}
	v6, err6 := r.LookupIP(ctx, host, "ip6")
	if len(v6) > 0 {
		return v6, nil
	}
	if err4 != nil {
		return nil, err4
	}
	if err6 != nil {
		return nil, err6
	}
	return nil, errors.New("dnsx: no addresses for " + host)
}

func isLocalName(h string) bool {
	return !strings.Contains(h, ".") || h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".in-addr.arpa") || strings.HasSuffix(h, ".ip6.arpa")
}

// Handle answers one query message and returns the response message.
func (s *Server) Handle(ctx context.Context, q []byte) ([]byte, error) {
	s.st.q.Add(1)
	var m dnsmessage.Message
	if err := m.Unpack(q); err != nil || len(m.Questions) == 0 {
		s.st.errs.Add(1)
		return s.reply(m, dnsmessage.RCodeFormatError, nil)
	}
	qn := m.Questions[0]
	host := strings.ToLower(strings.TrimSuffix(qn.Name.String(), "."))

	// reverse queries and local names never leave the machine through the tunnel
	local := isLocalName(host)
	act := route.Direct
	if !local {
		act = s.cfg.Decide(host)
	}
	if act == route.Block {
		s.st.blocked.Add(1)
		return s.reply(m, dnsmessage.RCodeNameError, nil)
	}
	isAddr := qn.Type == dnsmessage.TypeA || qn.Type == dnsmessage.TypeAAAA

	if s.cfg.Mode == FakeIP && !local {
		switch {
		case qn.Type == dnsmessage.TypeA:
			s.st.fake.Add(1)
			ip := s.v4.Alloc(host)
			return s.reply(m, dnsmessage.RCodeSuccess, []dnsmessage.Resource{s.aRes(qn.Name, ip)})
		case qn.Type == dnsmessage.TypeAAAA:
			if s.v6 == nil || s.cfg.BlockAAAA || s.noV6.Load() {
				return s.reply(m, dnsmessage.RCodeSuccess, nil)
			}
			s.st.fake.Add(1)
			ip := s.v6.Alloc(host)
			return s.reply(m, dnsmessage.RCodeSuccess, []dnsmessage.Resource{s.aRes(qn.Name, ip)})
		case qn.Type == dnsmessage.TypeHTTPS || qn.Type == 64: // SVCB/HTTPS hints would carry real addresses or ECH
			return s.reply(m, dnsmessage.RCodeSuccess, nil)
		}
	}

	res := s.cfg.Direct
	if act == route.Proxy {
		res = s.cfg.Proxy
	}
	if res == nil {
		s.st.errs.Add(1)
		return s.reply(m, dnsmessage.RCodeServerFailure, nil)
	}
	if isAddr {
		if qn.Type == dnsmessage.TypeAAAA && (s.cfg.BlockAAAA || s.noV6.Load()) {
			return s.reply(m, dnsmessage.RCodeSuccess, nil)
		}
		nw := "ip4"
		if qn.Type == dnsmessage.TypeAAAA {
			nw = "ip6"
		}
		s.st.fwd.Add(1)
		ips, err := res.LookupIP(ctx, host, nw)
		if err != nil {
			s.st.errs.Add(1)
			if isNotFound(err) {
				return s.reply(m, dnsmessage.RCodeNameError, nil)
			}
			return s.reply(m, dnsmessage.RCodeServerFailure, nil)
		}
		var rs []dnsmessage.Resource
		for _, ip := range ips {
			rs = append(rs, s.aRes(qn.Name, ip))
		}
		return s.reply(m, dnsmessage.RCodeSuccess, rs)
	}
	// other types: raw passthrough when the resolver supports it, otherwise an empty answer
	if ex, ok := res.(Exchanger); ok {
		s.st.fwd.Add(1)
		resp, err := ex.Exchange(ctx, q)
		if err != nil {
			s.st.errs.Add(1)
			return s.reply(m, dnsmessage.RCodeServerFailure, nil)
		}
		return resp, nil
	}
	return s.reply(m, dnsmessage.RCodeSuccess, nil)
}

func isNotFound(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && de.IsNotFound
}

func (s *Server) aRes(n dnsmessage.Name, ip netip.Addr) dnsmessage.Resource {
	h := dnsmessage.ResourceHeader{Name: n, Class: dnsmessage.ClassINET, TTL: s.cfg.TTL}
	if ip.Is4() {
		h.Type = dnsmessage.TypeA
		return dnsmessage.Resource{Header: h, Body: &dnsmessage.AResource{A: ip.As4()}}
	}
	h.Type = dnsmessage.TypeAAAA
	return dnsmessage.Resource{Header: h, Body: &dnsmessage.AAAAResource{AAAA: ip.As16()}}
}

func (s *Server) reply(q dnsmessage.Message, rc dnsmessage.RCode, answers []dnsmessage.Resource) ([]byte, error) {
	r := dnsmessage.Message{
		Header: dnsmessage.Header{ID: q.Header.ID, Response: true, RecursionDesired: q.Header.RecursionDesired,
			RecursionAvailable: true, RCode: rc},
		Questions: q.Questions,
		Answers:   answers,
	}
	return r.Pack()
}
