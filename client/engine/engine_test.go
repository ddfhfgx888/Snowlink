package engine

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"snowlink.local/client/fakeup"
	"snowlink.local/client/route"
)

// ---- test fixtures ----

func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String()
}

func udpEcho(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		b := make([]byte, 2048)
		for {
			n, a, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			pc.WriteTo(b[:n], a)
		}
	}()
	return pc.LocalAddr().String()
}

// dnsServer answers A queries from a table and records every name asked (the "fake network" for leak tests).
type dnsSrv struct {
	addr  string
	asked chan string
}

func startDNS(t *testing.T, table map[string]string) *dnsSrv {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	d := &dnsSrv{addr: pc.LocalAddr().String(), asked: make(chan string, 100)}
	go func() {
		b := make([]byte, 1500)
		for {
			n, a, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(b[:n]) != nil || len(m.Questions) == 0 {
				continue
			}
			q := m.Questions[0]
			name := strings.TrimSuffix(q.Name.String(), ".")
			d.asked <- name
			r := dnsmessage.Message{Header: dnsmessage.Header{ID: m.ID, Response: true}, Questions: m.Questions}
			if ip, ok := table[name]; ok && q.Type == dnsmessage.TypeA {
				a4 := netip.MustParseAddr(ip).As4()
				r.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 1}, Body: &dnsmessage.AResource{A: a4}}}
			} else if !ok {
				r.Header.RCode = dnsmessage.RCodeNameError
			}
			out, _ := r.Pack()
			pc.WriteTo(out, a)
		}
	}()
	return d
}

func newEngine(t *testing.T, cfg Config, up *fakeup.Up) *Engine {
	t.Helper()
	cfg.Inbound.Socks = "127.0.0.1:0"
	cfg.Inbound.HTTP = "127.0.0.1:0"
	cfg.TUN.FD = -1
	e, err := New(Options{Config: cfg, Upstream: up})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Stop() })
	return e
}

func listenAddrs(e *Engine) (socks, http string) { return e.Addrs() }

// socksConnect performs a CONNECT and returns the connection and the reply code.
func socksConnect(t *testing.T, proxy, target string) (net.Conn, byte) {
	t.Helper()
	c, err := net.DialTimeout("tcp", proxy, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte{5, 1, 0})
	var r2 [2]byte
	io.ReadFull(c, r2[:])
	h, p, _ := net.SplitHostPort(target)
	port, _ := strconv.Atoi(p)
	req := []byte{5, 1, 0}
	if ip, err := netip.ParseAddr(h); err == nil && ip.Is4() {
		a := ip.As4()
		req = append(append(req, 1), a[:]...)
	} else {
		req = append(append(req, 3, byte(len(h))), h...)
	}
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	c.Write(req)
	var rep [10]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil {
		t.Fatalf("socks reply: %v", err)
	}
	return c, rep[1]
}

func roundTrip(t *testing.T, c net.Conn, msg string) {
	t.Helper()
	c.Write([]byte(msg))
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != msg {
		t.Fatalf("echo: %q %v", buf, err)
	}
}

func hasTarget(ts []string, want string) bool {
	for _, x := range ts {
		if x == want {
			return true
		}
	}
	return false
}

// ---- tests ----

func TestRuleRoutingAndModeSwitch(t *testing.T) {
	echo := echoServer(t)
	_, port, _ := net.SplitHostPort(echo)
	dns := startDNS(t, map[string]string{"direct.example": "127.0.0.1"})
	up := fakeup.New()
	up.Redirect("proxied.example:"+port, echo)
	up.Redirect("direct.example:"+port, echo) // if a global-mode request reaches the proxy it still works
	cfg := Config{Rules: []route.Rule{
		{Type: "domain", Value: "direct.example", Action: route.Direct},
		{Type: "domain_suffix", Value: "blocked.example", Action: route.Block},
	}}
	cfg.DNS.DirectDNS = []string{"udp://" + dns.addr}
	e := newEngine(t, cfg, up)
	socks, _ := listenAddrs(e)

	// proxied domain: target handed to upstream as the DOMAIN, resolver never asked
	c, rep := socksConnect(t, socks, "proxied.example:"+port)
	if rep != 0 {
		t.Fatalf("rep %d", rep)
	}
	roundTrip(t, c, "hello")
	c.Close()
	if !hasTarget(up.TCPTargets(), "proxied.example:"+port) {
		t.Fatalf("upstream targets: %v", up.TCPTargets())
	}
	select {
	case n := <-dns.asked:
		t.Fatalf("DNS LEAK: local resolver asked for %q for a proxied name", n)
	default:
	}

	// direct domain: resolved locally via the direct resolver, upstream not used
	before := len(up.TCPTargets())
	c, rep = socksConnect(t, socks, "direct.example:"+port)
	if rep != 0 {
		t.Fatalf("rep %d", rep)
	}
	roundTrip(t, c, "direct")
	c.Close()
	if len(up.TCPTargets()) != before {
		t.Fatalf("direct went through upstream: %v", up.TCPTargets())
	}
	if n := <-dns.asked; n != "direct.example" {
		t.Fatal(n)
	}

	// block
	c, rep = socksConnect(t, socks, "x.blocked.example:443")
	c.Close()
	if rep != 2 {
		t.Fatalf("block reply %d, want 2", rep)
	}

	// global: direct.example now goes to upstream as a domain
	e.SetMode(ModeGlobal)
	c, rep = socksConnect(t, socks, "direct.example:"+port)
	if rep != 0 {
		t.Fatal(rep)
	}
	roundTrip(t, c, "global")
	c.Close()
	if !hasTarget(up.TCPTargets(), "direct.example:"+port) {
		t.Fatalf("global mode did not use upstream: %v", up.TCPTargets())
	}
	select {
	case n := <-dns.asked:
		t.Fatalf("DNS LEAK in global mode: %q", n)
	default:
	}

	// direct mode: proxied.example is not resolvable locally => fails, upstream untouched
	e.SetMode(ModeDirect)
	before = len(up.TCPTargets())
	c, rep = socksConnect(t, socks, "proxied.example:"+port)
	c.Close()
	if rep == 0 {
		t.Fatal("direct mode should fail to resolve proxied.example locally")
	}
	if len(up.TCPTargets()) != before {
		t.Fatal("direct mode used upstream")
	}

	st := e.Status()
	if st.Up == 0 || st.Down == 0 {
		t.Fatalf("stats not counted: %+v", st)
	}
	if st.DNS.Leaks != 0 {
		t.Fatalf("leaks=%d", st.DNS.Leaks)
	}
}

func TestFakeIPFlow(t *testing.T) {
	echo := echoServer(t)
	_, port, _ := net.SplitHostPort(echo)
	up := fakeup.New()
	up.Redirect("fake.example:"+port, echo)
	e := newEngine(t, Config{}, up)

	q := func(name string, typ dnsmessage.Type) dnsmessage.Message {
		n, _ := dnsmessage.NewName(name)
		m := dnsmessage.Message{Header: dnsmessage.Header{ID: 1, RecursionDesired: true}, Questions: []dnsmessage.Question{{Name: n, Type: typ, Class: dnsmessage.ClassINET}}}
		b, _ := m.Pack()
		r, err := e.HandleDNS(context.Background(), b)
		if err != nil {
			t.Fatal(err)
		}
		var out dnsmessage.Message
		if err := out.Unpack(r); err != nil {
			t.Fatal(err)
		}
		return out
	}
	m := q("fake.example.", dnsmessage.TypeA)
	fake := netip.AddrFrom4(m.Answers[0].Body.(*dnsmessage.AResource).A)
	// an application now connects to the fake address (what the TUN layer hands us)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := e.DialTCP(ctx, netip.AddrPortFrom(fake, uint16(atoi(port))).String())
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, c, "fake-ip")
	c.Close()
	if !hasTarget(up.TCPTargets(), "fake.example:"+port) {
		t.Fatalf("fake address must be turned back into the domain, got %v", up.TCPTargets())
	}
	// stale fake address is rejected, never forwarded as an IP
	stale := netip.MustParseAddr("198.19.200.200")
	if _, err := e.DialTCP(ctx, netip.AddrPortFrom(stale, 443).String()); err == nil {
		t.Fatal("stale fake address should be refused")
	}
	for _, tg := range up.TCPTargets() {
		if strings.HasPrefix(tg, "198.") {
			t.Fatalf("fake IP leaked to upstream: %s", tg)
		}
	}
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func TestHTTPProxy(t *testing.T) {
	// a tiny origin server
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, "hi %s", r.Host) }))
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	up := fakeup.New()
	up.Redirect("web.example:"+port, ln.Addr().String())
	e := newEngine(t, Config{}, up)
	_, hp := listenAddrs(e)

	// plain GET via absolute URL
	pu := "http://" + hp
	cl := &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*urlT, error) { return parseURL(pu) }}, Timeout: 5 * time.Second}
	resp, err := cl.Get("http://web.example:" + port + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "hi web.example:"+port {
		t.Fatalf("%q", b)
	}
	if !hasTarget(up.TCPTargets(), "web.example:"+port) {
		t.Fatal(up.TCPTargets())
	}

	// CONNECT
	c, err := net.Dial("tcp", hp)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "CONNECT web.example:%s HTTP/1.1\r\nHost: web.example:%s\r\n\r\n", port, port)
	br := bufio.NewReader(c)
	line, _ := br.ReadString('\n')
	if !strings.Contains(line, "200") {
		t.Fatal(line)
	}
	br.ReadString('\n')
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: web.example\r\nConnection: close\r\n\r\n")
	all, _ := io.ReadAll(br)
	if !strings.Contains(string(all), "hi web.example") {
		t.Fatalf("%q", all)
	}
}

func TestSOCKSUDPAssociate(t *testing.T) {
	ue := udpEcho(t)
	up := fakeup.New()
	up.Redirect("udp.example:5353", ue)
	e := newEngine(t, Config{}, up)
	socks, _ := listenAddrs(e)

	c, err := net.Dial("tcp", socks)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte{5, 1, 0})
	var r2 [2]byte
	io.ReadFull(c, r2[:])
	c.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
	var rep [10]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil || rep[1] != 0 {
		t.Fatalf("%v %v", rep, err)
	}
	relay := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(binary.BigEndian.Uint16(rep[8:10]))}
	uc, _ := net.DialUDP("udp", nil, relay)
	defer uc.Close()
	uc.SetDeadline(time.Now().Add(5 * time.Second))
	pkt := append([]byte{0, 0, 0, 3, 11}, "udp.example"...)
	pkt = binary.BigEndian.AppendUint16(pkt, 5353)
	pkt = append(pkt, "ping"...)
	uc.Write(pkt)
	buf := make([]byte, 100)
	n, err := uc.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(buf[:n]), "ping") {
		t.Fatalf("%q", buf[:n])
	}
	if !hasTarget(up.UDPTargets(), "udp.example:5353") {
		t.Fatalf("udp targets %v", up.UDPTargets())
	}
}

func TestStartFailureRollsBack(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	cfg := Config{}
	cfg.Inbound.Socks = "127.0.0.1:0"
	cfg.Inbound.HTTP = ln.Addr().String() // already in use
	e, err := New(Options{Config: cfg, Upstream: fakeup.New()})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Start(context.Background()); err == nil {
		t.Fatal("expected bind failure")
	}
	if e.Status().Running {
		t.Fatal("should not be running")
	}
}

func TestConfigValidation(t *testing.T) {
	if _, err := ParseConfig([]byte(`{"mode":"rule","typo_field":1}`)); err == nil {
		t.Error("unknown field must be rejected")
	}
	if _, err := ParseConfig([]byte(`{"inbound":{"socks":"0.0.0.0:7890"}}`)); err == nil {
		t.Error("non-loopback listener needs allow_lan")
	}
	c, err := ParseConfig([]byte(`{"inbound":{"socks":"127.0.0.1:7890"}}`))
	if err != nil || c.Mode != ModeRule || c.TUN.FD != -1 || c.DNS.Mode != "fakeip" || !*c.BypassPrivate {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestEventsAndRouteTest(t *testing.T) {
	up := fakeup.New()
	e := newEngine(t, Config{Rules: []route.Rule{{Type: "domain_suffix", Value: "cn", Action: route.Direct}}}, up)
	ch, cancel := e.Subscribe()
	defer cancel()
	e.SetMode(ModeGlobal)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == "status" && ev.Data.(Status).Mode == "global" {
				goto routed
			}
		case <-deadline:
			t.Fatal("no status event")
		}
	}
routed:
	d, err := e.Route("www.baidu.cn:443", "tcp")
	if err != nil || d.Action != route.Proxy || d.Rule != "mode:global" {
		t.Fatal(d, err)
	}
	e.SetMode(ModeRule)
	if d, _ = e.Route("www.baidu.cn:443", "tcp"); d.Action != route.Direct {
		t.Fatal(d)
	}
}

type urlT = url.URL

func parseURL(s string) (*url.URL, error) { return url.Parse(s) }

func TestUpstreamResolverWorksInGlobalMode(t *testing.T) {
	dns := startDNS(t, map[string]string{"vpn.example": "203.0.113.9"})
	cfg := Config{Mode: ModeGlobal}
	cfg.DNS.DirectDNS = []string{"udp://" + dns.addr}
	e := newEngine(t, cfg, fakeup.New())

	ips, err := e.upstreamResolver(context.Background(), "vpn.example")
	if err != nil || len(ips) == 0 || ips[0].String() != "203.0.113.9" {
		t.Fatalf("upstreamResolver in global mode failed: %v %v", ips, err)
	}
	if st := e.Status(); st.DNS.Leaks != 0 {
		t.Fatalf("upstreamResolver counted as leak: %d", st.DNS.Leaks)
	}
}

func TestFakeIPDoesNotMatchIPCIDRRules(t *testing.T) {
	cfg := Config{
		Mode: ModeRule,
		Rules: []route.Rule{
			{Type: "ip_cidr", Value: "198.18.0.0/15", Action: route.Direct},
			{Type: "domain", Value: "fake.example", Action: route.Proxy},
		},
	}
	e := newEngine(t, cfg, fakeup.New())
	n, _ := dnsmessage.NewName("fake.example.")
	q, _ := (&dnsmessage.Message{
		Header:    dnsmessage.Header{ID: 1, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: n, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
	}).Pack()
	resp, err := e.HandleDNS(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	var m dnsmessage.Message
	m.Unpack(resp)
	fake := netip.AddrFrom4(m.Answers[0].Body.(*dnsmessage.AResource).A)

	d, err := e.Route(netip.AddrPortFrom(fake, 443).String(), "tcp")
	if err != nil {
		t.Fatal(err)
	}
	if d.Action != route.Proxy {
		t.Fatalf("fake IP %v matched ip_cidr rule instead of domain rule: %+v", fake, d)
	}
}

func TestConfigValidationTUNNameAndFakeIPPrefix(t *testing.T) {
	if _, err := ParseConfig([]byte(`{"tun":{"enabled":true,"name":"tun0 static 1.2.3.4"}}`)); err == nil {
		t.Error("unsafe tun.name must be rejected")
	}
	if _, err := ParseConfig([]byte(`{"dns":{"fakeip_v4":"198.18.0.0/30"}}`)); err == nil {
		t.Error("too-small fakeip_v4 prefix must be rejected")
	}
}
