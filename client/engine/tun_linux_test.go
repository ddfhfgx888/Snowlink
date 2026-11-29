//go:build linux

package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/net/dns/dnsmessage"
	"snowlink.local/client/route"
	"snowlink.local/core/tlsx"
	"snowlink.local/server"
)

// This test runs the real TUN path in a fresh network namespace:
//
//	child namespace (the "client host")        parent namespace (the "internet")
//	  slc0 10.200.0.2  <---- veth ---->  slh0 10.200.0.1: snowlink server :8443, echo :7000/:7001,
//	  snowlink0 (TUN, engine)                              "ISP DNS" :53 (must stay silent),
//	                                                        direct DNS :5300
//
// It needs root and /dev/net/tun; otherwise it skips. All traffic is loopback-grade: it proves wiring
// (routing, loop avoidance, DNS hijack, no leaks), not throughput or censorship resistance.

const (
	hostIP  = "10.200.0.1"
	childIP = "10.200.0.2"
)

type dnsRecorder struct {
	mu    sync.Mutex
	names []string
	table map[string]string
}

func (d *dnsRecorder) serve(t *testing.T, addr string) {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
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
			d.mu.Lock()
			d.names = append(d.names, name)
			ip, ok := d.table[name]
			d.mu.Unlock()
			r := dnsmessage.Message{Header: dnsmessage.Header{ID: m.ID, Response: true}, Questions: m.Questions}
			if ok && q.Type == dnsmessage.TypeA {
				r.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 1},
					Body: &dnsmessage.AResource{A: netip.MustParseAddr(ip).As4()}}}
			} else if !ok {
				r.Header.RCode = dnsmessage.RCodeNameError
			}
			out, _ := r.Pack()
			pc.WriteTo(out, a)
		}
	}()
}

func (d *dnsRecorder) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.names...)
}

func TestTUNNetns(t *testing.T) {
	if os.Getenv("SNOWLINK_TUN_CHILD") != "" {
		t.Skip("child process")
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if _, err := os.Stat("/dev/net/tun"); err != nil {
		t.Skip("no /dev/net/tun")
	}
	la := netlink.NewLinkAttrs()
	la.Name = "slh0"
	veth := &netlink.Veth{LinkAttrs: la, PeerName: "slc0"}
	if err := netlink.LinkAdd(veth); err != nil {
		t.Skipf("cannot create veth (no CAP_NET_ADMIN?): %v", err)
	}
	t.Cleanup(func() { netlink.LinkDel(veth) })
	hl, _ := netlink.LinkByName("slh0")
	addr, _ := netlink.ParseAddr(hostIP + "/24")
	if err := netlink.AddrAdd(hl, addr); err != nil {
		t.Fatal(err)
	}
	netlink.LinkSetUp(hl)

	// ---- fixtures in the parent ("internet") ----
	tcpEcho := func(port string) {
		ln, err := net.Listen("tcp", hostIP+":"+port)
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
	}
	tcpEcho("7000")
	upc, err := net.ListenPacket("udp", hostIP+":7001")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upc.Close() })
	go func() {
		b := make([]byte, 2048)
		for {
			n, a, err := upc.ReadFrom(b)
			if err != nil {
				return
			}
			upc.WriteTo(b[:n], a)
		}
	}()
	ispDNS := &dnsRecorder{table: map[string]string{"echo.test": hostIP, "direct.test": hostIP}}
	ispDNS.serve(t, hostIP+":53")
	directDNS := &dnsRecorder{table: map[string]string{"direct.test": hostIP}}
	directDNS.serve(t, hostIP+":5300")
	serverDNS := &dnsRecorder{table: map[string]string{"echo.test": hostIP}}
	serverDNS.serve(t, "127.0.0.1:5301")

	cover := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "cover") }))
	t.Cleanup(cover.Close)
	key := mustKey(t)
	certs, err := tlsx.SelfSignedStore("www.example.com")
	if err != nil {
		t.Fatal(err)
	}
	scfg := &server.Config{
		ListenTCP: []string{hostIP + ":8443"},
		Users:     []server.UserConfig{{Name: "me", Key: key}},
		Certs:     certs,
		Cover:     server.CoverConfig{SNI: []string{"www.example.com"}, Upstream: cover.Listener.Addr().String()},
		Outbound:  server.Outbound{AllowPrivate: true},
		DNS:       server.DNSConfig{Servers: []string{"127.0.0.1:5301"}},
		LogLevel:  "warn",
	}
	if err := scfg.Validate(); err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(scfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	uri, err := srv.URI("me", hostIP)
	if err != nil {
		t.Fatal(err)
	}

	// ---- child in a new network namespace ----
	cmd := exec.Command(os.Args[0], "-test.run=^TestTUNChild$", "-test.v", "-test.timeout=120s")
	cmd.Env = append(os.Environ(), "SNOWLINK_TUN_CHILD=1", "SNOWLINK_TUN_URI="+uri)
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET}
	stdin, _ := cmd.StdinPipe()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start child in new netns: %v", err)
	}
	defer cmd.Process.Kill()
	ns, err := netns.GetFromPid(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	defer ns.Close()
	peer, _ := netlink.LinkByName("slc0")
	if err := netlink.LinkSetNsFd(peer, int(ns)); err != nil {
		t.Fatal(err)
	}
	h, err := netlink.NewHandleAt(ns)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if lo, err := h.LinkByName("lo"); err == nil {
		h.LinkSetUp(lo)
	}
	pc, err := h.LinkByName("slc0")
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := netlink.ParseAddr(childIP + "/24")
	if err := h.AddrAdd(pc, ca); err != nil {
		t.Fatal(err)
	}
	h.LinkSetUp(pc)
	_, def, _ := net.ParseCIDR("0.0.0.0/0")
	if err := h.RouteAdd(&netlink.Route{Dst: def, Gw: net.ParseIP(hostIP), LinkIndex: pc.Attrs().Index}); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(stdin, "go")

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		t.Logf("child output:\n%s", out.String())
		if err != nil {
			t.Fatalf("child failed: %v", err)
		}
	case <-time.After(110 * time.Second):
		t.Logf("child output so far:\n%s", out.String())
		t.Fatal("child timed out")
	}

	// ---- assertions only the parent can make: what reached the "physical" network ----
	for _, n := range ispDNS.asked() {
		t.Errorf("DNS LEAK: the ISP resolver saw a query for %q", n)
	}
	d := directDNS.asked()
	if len(d) == 0 || d[0] != "direct.test" {
		t.Errorf("direct resolver should have seen direct.test, saw %v", d)
	}
	for _, n := range d {
		if n == "echo.test" || n == "block.test" {
			t.Errorf("direct resolver saw proxied/blocked name %q", n)
		}
	}
	if st := srv.Stats(); st.BytesUp < 1<<20 {
		t.Errorf("server carried only %d bytes up, expected the 1 MiB proxied echo", st.BytesUp)
	}
	for _, n := range serverDNS.asked() {
		if n != "echo.test" {
			t.Errorf("server resolved unexpected name %q (direct names must never reach the server)", n)
		}
	}
	if !strings.Contains(out.String(), "TUN-OK") {
		t.Errorf("child did not report success")
	}
}

func mustKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	rand.Read(b)
	return base64RawURL(b)
}

func TestTUNChild(t *testing.T) {
	uri := os.Getenv("SNOWLINK_TUN_URI")
	if os.Getenv("SNOWLINK_TUN_CHILD") == "" || uri == "" {
		t.Skip("not a child")
	}
	// wait for the parent to finish configuring our network
	var line string
	fmt.Fscanln(os.Stdin, &line)

	cfg := Config{Mode: ModeRule, Profile: uri, LogLevel: "debug",
		Rules: []route.Rule{
			{Type: "domain", Value: "direct.test", Action: route.Direct},
			{Type: "domain", Value: "block.test", Action: route.Block},
		}}
	cfg.TUN.Enabled = true
	cfg.TUN.FD = -1
	cfg.DNS.DirectDNS = []string{"udp://" + hostIP + ":5300"}
	e, err := New(Options{Config: cfg, Logf: func(l, m string) { t.Logf("[engine %s] %s", l, m) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := e.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}

	// an "application" whose resolver points at the ISP DNS on the physical network
	res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", hostIP+":53")
	}}
	echo := func(addr string) {
		t.Helper()
		c, err := (&net.Dialer{Timeout: 10 * time.Second}).Dial("tcp", addr)
		if err != nil {
			t.Fatalf("dial %s: %v", addr, err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(20 * time.Second))
		msg := make([]byte, 1<<20)
		rand.Read(msg)
		go func() { c.Write(msg); c.(*net.TCPConn).CloseWrite() }()
		got, err := io.ReadAll(c)
		if err != nil || !bytes.Equal(got, msg) {
			t.Fatalf("echo via %s: err=%v got %d of %d bytes", addr, err, len(got), len(msg))
		}
	}

	// 1. proxied name: fake IPv4 -> TUN -> engine -> snowlink server (which resolves echo.test)
	ips, err := res.LookupNetIP(ctx, "ip4", "echo.test")
	if err != nil || len(ips) == 0 || !netip.MustParsePrefix("198.18.0.0/15").Contains(ips[0]) {
		t.Fatalf("expected a fake IPv4, got %v %v", ips, err)
	}
	echo(net.JoinHostPort(ips[0].String(), "7000"))
	// 2. same over IPv6 (skipped when the kernel has no IPv6, as in some minimal VMs)
	if _, err := os.Stat("/proc/net/if_inet6"); err != nil {
		t.Log("kernel has no IPv6: skipping the IPv6 step (NOT verified here)")
		if r, _ := res.LookupNetIP(ctx, "ip6", "echo.test"); len(r) != 0 {
			t.Fatalf("AAAA must be empty when the TUN has no IPv6, got %v", r)
		}
	} else {
		ips6, err := res.LookupNetIP(ctx, "ip6", "echo.test")
		if err != nil || len(ips6) == 0 || !netip.MustParsePrefix("fd7a:7a6e:6f77::/64").Contains(ips6[0]) {
			t.Fatalf("expected a fake IPv6, got %v %v", ips6, err)
		}
		echo(net.JoinHostPort(ips6[0].String(), "7000"))
	}
	// 3. direct name: engine resolves it with the direct resolver on a bypassing socket and connects directly
	dips, err := res.LookupNetIP(ctx, "ip4", "direct.test")
	if err != nil || len(dips) == 0 {
		t.Fatalf("direct.test: %v %v", dips, err)
	}
	echo(net.JoinHostPort(dips[0].String(), "7000"))
	// 4. blocked name
	if _, err := res.LookupNetIP(ctx, "ip4", "block.test"); err == nil {
		t.Fatal("block.test must not resolve")
	}
	// 5. DNS over TCP and UDP to a resolver that is NOT reachable: only the hijack can answer
	for _, nw := range []string{"udp", "tcp"} {
		n, _ := dnsmessage.NewName("echo.test.")
		q, _ := (&dnsmessage.Message{Header: dnsmessage.Header{ID: 9, RecursionDesired: true},
			Questions: []dnsmessage.Question{{Name: n, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}).Pack()
		c, err := (&net.Dialer{Timeout: 5 * time.Second}).Dial(nw, "8.8.8.8:53")
		if err != nil {
			t.Fatalf("%s dial 8.8.8.8:53: %v", nw, err)
		}
		c.SetDeadline(time.Now().Add(8 * time.Second))
		if nw == "tcp" {
			c.Write(binary.BigEndian.AppendUint16(nil, uint16(len(q))))
		}
		c.Write(q)
		var resp []byte
		if nw == "tcp" {
			var l [2]byte
			if _, err := io.ReadFull(c, l[:]); err != nil {
				t.Fatalf("tcp dns read: %v", err)
			}
			resp = make([]byte, binary.BigEndian.Uint16(l[:]))
			io.ReadFull(c, resp)
		} else {
			buf := make([]byte, 1500)
			k, err := c.Read(buf)
			if err != nil {
				t.Fatalf("udp dns read: %v", err)
			}
			resp = buf[:k]
		}
		c.Close()
		var m dnsmessage.Message
		if err := m.Unpack(resp); err != nil || len(m.Answers) != 1 {
			t.Fatalf("%s hijacked answer: %v %+v", nw, err, m)
		}
		a := netip.AddrFrom4(m.Answers[0].Body.(*dnsmessage.AResource).A)
		if !netip.MustParsePrefix("198.18.0.0/15").Contains(a) {
			t.Fatalf("%s hijack gave a real address %v", nw, a)
		}
	}
	// 6. UDP through the TUN to a private address is direct (bypass_private) and must work
	uc, err := net.Dial("udp", hostIP+":7001")
	if err != nil {
		t.Fatal(err)
	}
	uc.SetDeadline(time.Now().Add(5 * time.Second))
	uc.Write([]byte("udp-through-tun"))
	ub := make([]byte, 100)
	if k, err := uc.Read(ub); err != nil || string(ub[:k]) != "udp-through-tun" {
		t.Fatalf("udp echo: %q %v", ub[:k], err)
	}
	uc.Close()

	st := e.Status()
	if !st.TUN || st.DNS.Leaks != 0 || st.Up == 0 {
		t.Fatalf("status: %+v", st)
	}

	// 7. stopping must undo every route, rule and the device
	if err := e.Stop(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	rules, _ := netlink.RuleList(netlink.FAMILY_ALL)
	for _, r := range rules {
		if r.Priority >= 9000 && r.Priority <= 9100 {
			t.Errorf("rule left behind: %v", r)
		}
	}
	if _, err := netlink.LinkByName("snowlink0"); err == nil {
		t.Error("tun device still exists after Stop")
	}
	fmt.Println("TUN-OK")
}
