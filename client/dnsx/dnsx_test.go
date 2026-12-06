package dnsx

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"snowlink.local/client/route"
)

type recRes struct {
	mu    sync.Mutex
	calls []string
	ans   map[string]netip.Addr
}

func (r *recRes) LookupIP(_ context.Context, host, nw string) ([]netip.Addr, error) {
	r.mu.Lock()
	r.calls = append(r.calls, host+"/"+nw)
	r.mu.Unlock()
	if a, ok := r.ans[host]; ok && ((nw == "ip4") == a.Is4()) {
		return []netip.Addr{a}, nil
	}
	if _, ok := r.ans[host]; ok {
		return nil, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func query(t *testing.T, name string, typ dnsmessage.Type) []byte {
	t.Helper()
	n, _ := dnsmessage.NewName(name)
	m := dnsmessage.Message{Header: dnsmessage.Header{ID: 7, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: n, Type: typ, Class: dnsmessage.ClassINET}}}
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parse(t *testing.T, b []byte) dnsmessage.Message {
	t.Helper()
	var m dnsmessage.Message
	if err := m.Unpack(b); err != nil {
		t.Fatal(err)
	}
	return m
}

func newSrv(t *testing.T, mode Mode, direct, proxy *recRes) *Server {
	t.Helper()
	s, err := New(Config{Mode: mode, FakeV4: netip.MustParsePrefix("198.18.0.0/15"), FakeV6: netip.MustParsePrefix("fd7a:7a6e:6f77::/64"),
		Decide: func(h string) route.Action {
			switch {
			case h == "ads.example":
				return route.Block
			case h == "baidu.com" || h == "www.baidu.com":
				return route.Direct
			}
			return route.Proxy
		}, Direct: direct, Proxy: proxy})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPoolRoundTripAndRecycle(t *testing.T) {
	p := NewPool(netip.MustParsePrefix("198.18.0.0/29")) // tiny: 8-4 = 4 usable
	a := p.Alloc("a.com")
	if a2 := p.Alloc("a.com"); a != a2 {
		t.Fatal("not stable")
	}
	if h, ok := p.Lookup(a); !ok || h != "a.com" {
		t.Fatal(h, ok)
	}
	if a == netip.MustParseAddr("198.18.0.1") || a == netip.MustParseAddr("198.18.0.0") {
		t.Fatalf("reserved address handed out: %v", a)
	}
	seen := map[netip.Addr]bool{a: true}
	for _, h := range []string{"b", "c", "d"} {
		x := p.Alloc(h)
		if seen[x] {
			t.Fatal("dup", x)
		}
		seen[x] = true
	}
	p.Alloc("e") // recycles a's slot
	if _, ok := p.Lookup(a); !ok {
		t.Fatal("slot should now map to e")
	}
	if h, _ := p.Lookup(a); h != "e" {
		t.Fatal(h)
	}
	if p.Contains(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("contains")
	}
	p6 := NewPool(netip.MustParsePrefix("fd7a:7a6e:6f77::/64"))
	x := p6.Alloc("v6.example")
	if h, ok := p6.Lookup(x); !ok || h != "v6.example" || !x.Is6() {
		t.Fatal(x, h, ok)
	}
}

func TestFakeIPAnswersAndNoLeak(t *testing.T) {
	direct := &recRes{ans: map[string]netip.Addr{"www.baidu.com": netip.MustParseAddr("220.181.38.149")}}
	proxy := &recRes{}
	s := newSrv(t, FakeIP, direct, proxy)
	ctx := context.Background()

	resp, _ := s.Handle(ctx, query(t, "www.youtube.com.", dnsmessage.TypeA))
	m := parse(t, resp)
	if len(m.Answers) != 1 {
		t.Fatalf("%+v", m)
	}
	ip := netip.AddrFrom4(m.Answers[0].Body.(*dnsmessage.AResource).A)
	if !s.IsFake(ip) {
		t.Fatalf("not fake: %v", ip)
	}
	if h, ok := s.Lookup(ip); !ok || h != "www.youtube.com" {
		t.Fatal(h, ok)
	}
	resp, _ = s.Handle(ctx, query(t, "www.youtube.com.", dnsmessage.TypeAAAA))
	m = parse(t, resp)
	if len(m.Answers) != 1 || !netip.AddrFrom16(m.Answers[0].Body.(*dnsmessage.AAAAResource).AAAA).Is6() {
		t.Fatalf("%+v", m)
	}
	// direct names also get fake IPs: no DNS packet leaves the machine at query time
	resp, _ = s.Handle(ctx, query(t, "www.baidu.com.", dnsmessage.TypeA))
	if m = parse(t, resp); len(m.Answers) != 1 {
		t.Fatal("expected fake answer")
	}
	// HTTPS/SVCB must not leak hints
	resp, _ = s.Handle(ctx, query(t, "www.youtube.com.", dnsmessage.TypeHTTPS))
	if m = parse(t, resp); len(m.Answers) != 0 || m.Header.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("%+v", m)
	}
	// blocked
	resp, _ = s.Handle(ctx, query(t, "ads.example.", dnsmessage.TypeA))
	if m = parse(t, resp); m.Header.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("%+v", m)
	}
	if len(direct.calls) != 0 || len(proxy.calls) != 0 {
		t.Fatalf("fake-ip queries touched resolvers: %v %v", direct.calls, proxy.calls)
	}
	// engine resolving a direct name uses only the direct resolver
	ips, err := s.LookupHost(ctx, "www.baidu.com", route.Direct)
	if err != nil || ips[0] != netip.MustParseAddr("220.181.38.149") {
		t.Fatal(ips, err)
	}
	// ...and refuses to resolve a proxy-routed name directly (counts as a leak attempt)
	if _, err := s.LookupHost(ctx, "www.youtube.com", route.Direct); err == nil {
		t.Fatal("expected refusal")
	}
	if st := s.Stats(); st.Leaks != 1 {
		t.Fatalf("leaks=%d", st.Leaks)
	}
	for _, c := range direct.calls {
		if c[:3] == "www" && c[4:11] == "youtube" {
			t.Fatal("direct resolver saw proxy name")
		}
	}
}

func TestRemoteModeUsesProxyResolverForProxyNames(t *testing.T) {
	direct := &recRes{ans: map[string]netip.Addr{"www.baidu.com": netip.MustParseAddr("1.2.3.4")}}
	proxy := &recRes{ans: map[string]netip.Addr{"www.youtube.com": netip.MustParseAddr("142.250.1.1")}}
	s := newSrv(t, Remote, direct, proxy)
	resp, _ := s.Handle(context.Background(), query(t, "www.youtube.com.", dnsmessage.TypeA))
	m := parse(t, resp)
	if len(m.Answers) != 1 || netip.AddrFrom4(m.Answers[0].Body.(*dnsmessage.AResource).A).String() != "142.250.1.1" {
		t.Fatalf("%+v", m)
	}
	if len(direct.calls) != 0 {
		t.Fatalf("leak: %v", direct.calls)
	}
	resp, _ = s.Handle(context.Background(), query(t, "nonexistent.example.", dnsmessage.TypeA))
	if m = parse(t, resp); m.Header.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("%+v", m)
	}
	// local names go direct, never to the proxy resolver
	proxy.calls = nil
	s.Handle(context.Background(), query(t, "printer.", dnsmessage.TypeA))
	if len(proxy.calls) != 0 {
		t.Fatal("local name went to proxy resolver")
	}
}

func TestExchangersUDPTCP(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ln, err := net.Listen("tcp", pc.LocalAddr().String())
	if err != nil {
		t.Skip("cannot share port for tcp:", err)
	}
	defer ln.Close()
	answer := func(q []byte) []byte {
		var m dnsmessage.Message
		m.Unpack(q)
		r := dnsmessage.Message{Header: dnsmessage.Header{ID: m.ID, Response: true}, Questions: m.Questions,
			Answers: []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: m.Questions[0].Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 5},
				Body: &dnsmessage.AResource{A: [4]byte{9, 9, 9, 9}}}}}
		b, _ := r.Pack()
		return b
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, a, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			pc.WriteTo(answer(buf[:n]), a)
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var l [2]byte
				if _, err := readFull(c, l[:]); err != nil {
					return
				}
				q := make([]byte, int(l[0])<<8|int(l[1]))
				readFull(c, q)
				a := answer(q)
				c.Write(append([]byte{byte(len(a) >> 8), byte(len(a))}, a...))
			}()
		}
	}()
	d := func(ctx context.Context, nw, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, nw, addr)
	}
	for _, spec := range []string{"udp://" + pc.LocalAddr().String(), "tcp://" + pc.LocalAddr().String()} {
		ex, err := NewExchanger(spec, d)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		ips, err := ExchangeResolver{ex}.LookupIP(ctx, "x.example", "ip4")
		cancel()
		if err != nil || len(ips) != 1 || ips[0].String() != "9.9.9.9" {
			t.Fatalf("%s: %v %v", spec, ips, err)
		}
	}
}

func readFull(c net.Conn, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		k, err := c.Read(b[n:])
		n += k
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

type fakeExchanger struct {
	calls int
}

func (f *fakeExchanger) Exchange(_ context.Context, q []byte) ([]byte, error) {
	f.calls++
	var m dnsmessage.Message
	if err := m.Unpack(q); err != nil {
		return nil, err
	}
	r := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: m.ID, Response: true},
		Questions: m.Questions,
		Answers: []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: m.Questions[0].Name, Type: dnsmessage.TypeTXT, Class: dnsmessage.ClassINET, TTL: 10},
			Body:   &dnsmessage.TXTResource{TXT: []string{"ok"}},
		}},
	}
	return r.Pack()
}

func TestLookupDirectBypassAndCacheAndMultiExchanger(t *testing.T) {
	direct := &recRes{ans: map[string]netip.Addr{
		"vpn.example":   netip.MustParseAddr("203.0.113.10"),
		"www.baidu.com": netip.MustParseAddr("220.181.38.149"),
	}}
	ex := &fakeExchanger{}
	s, err := New(Config{
		Mode:   FakeIP,
		FakeV4: netip.MustParsePrefix("198.18.0.0/15"),
		Decide: func(h string) route.Action {
			if h == "www.baidu.com" {
				return route.Direct
			}
			return route.Proxy
		},
		Direct: MultiResolver{direct, ExchangeResolver{Ex: ex}},
		Proxy:  &recRes{},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// LookupDirectBypass must resolve proxy-routed upstream server host without incrementing Leaks.
	ips, err := s.LookupDirectBypass(ctx, "vpn.example")
	if err != nil || len(ips) != 1 || ips[0].String() != "203.0.113.10" {
		t.Fatalf("bypass: %v %v", ips, err)
	}
	if s.Stats().Leaks != 0 {
		t.Fatalf("unexpected leak count: %d", s.Stats().Leaks)
	}
	// Second lookup must hit cache without calling direct resolver again.
	callsBefore := len(direct.calls)
	ips, err = s.LookupDirectBypass(ctx, "vpn.example")
	if err != nil || len(ips) != 1 || len(direct.calls) != callsBefore {
		t.Fatalf("cache miss: calls %d -> %d, err=%v", callsBefore, len(direct.calls), err)
	}
	// ClearCache forces fresh lookup.
	s.ClearCache()
	_, err = s.LookupDirectBypass(ctx, "vpn.example")
	if err != nil || len(direct.calls) <= callsBefore {
		t.Fatalf("after ClearCache: calls=%d err=%v", len(direct.calls), err)
	}

	// Non-A/AAAA direct query (TXT) must pass through MultiResolver.Exchange.
	resp, err := s.Handle(ctx, query(t, "www.baidu.com.", dnsmessage.TypeTXT))
	if err != nil {
		t.Fatal(err)
	}
	m := parse(t, resp)
	if ex.calls != 1 || len(m.Answers) != 1 {
		t.Fatalf("MultiResolver Exchange did not forward TXT: calls=%d answers=%d", ex.calls, len(m.Answers))
	}
}
