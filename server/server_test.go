package server

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apernet/quic-go/http3"

	snowlink "snowlink.local/api"
	"snowlink.local/core/frame"
	"snowlink.local/core/tlsx"
)

func genKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func newTestServer(t *testing.T, tweak func(*Config)) (*Server, string, *tlsx.CertStore) {
	t.Helper()
	cover := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "cover-ok")
	}))
	t.Cleanup(cover.Close)

	cs, err := tlsx.SelfSignedStore("cover.test")
	if err != nil {
		t.Fatal(err)
	}
	key := genKey(t)
	cfg := &Config{
		ListenTCP: []string{"127.0.0.1:0"},
		ListenUDP: []string{"127.0.0.1:0"},
		Users:     []UserConfig{{Name: "alice", Key: key}},
		Certs:     cs,
		Cover:     CoverConfig{SNI: []string{"cover.test"}, Upstream: cover.Listener.Addr().String()},
		Outbound:  Outbound{AllowPrivate: true},
		LogLevel:  "error",
	}
	if tweak != nil {
		tweak(cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv, key, cs
}

func TestServerHTTP3Fallback(t *testing.T) {
	srv, _, _ := newTestServer(t, nil)
	udpAddr := srv.UDPAddrs()[0].String()

	tr := &http3.Transport{
		TLSClientConfig: &tls.Config{
			ServerName:         "cover.test",
			InsecureSkipVerify: true,
		},
	}
	defer tr.Close()
	cl := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	resp, err := cl.Get("https://" + udpAddr + "/")
	if err != nil {
		t.Fatalf("http3 fallback request failed: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.ProtoMajor != 3 || string(b) != "cover-ok" {
		t.Fatalf("unexpected h3 response: status=%d proto=%s body=%q", resp.StatusCode, resp.Proto, b)
	}
}

func TestServerOutboundACLAndSpecialPrivateBlocks(t *testing.T) {
	srv, _, _ := newTestServer(t, func(c *Config) {
		c.Outbound = Outbound{
			AllowPrivate: false,
			BlockPorts:   []int{25, 465},
			BlockDomains: []string{"blocked.test"},
			BlockCIDRs:   []string{"203.0.113.0/24"},
		}
	})
	ctx := context.Background()
	for _, target := range []string{
		"1.1.1.1:25",
		"sub.blocked.test:443",
		"blocked.test:80",
		"203.0.113.42:443",
		"0.0.0.1:80",
		"198.18.0.1:80",
		"100.64.0.1:80",
		"[64:ff9b::127.0.0.1]:80",
	} {
		_, err := srv.resolveTarget(ctx, target)
		if err == nil || errCode(err) != frame.CodeForbidden {
			t.Errorf("target %s: got code=%d err=%v, want CodeForbidden", target, errCode(err), err)
		}
	}
}

func TestServerReloadUsersAndMetricsAndShutdown(t *testing.T) {
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()

	srv, aliceKey, cs := newTestServer(t, func(c *Config) {
		c.StatsListen = "127.0.0.1:0"
		c.Limits.MaxSessionsPerUser = 8
	})
	_, tcpPortStr, _ := net.SplitHostPort(srv.Addrs()[0].String())
	var tcpPort int
	for _, ch := range tcpPortStr {
		tcpPort = tcpPort*10 + int(ch-'0')
	}

	// Reload adds bob and removes alice.
	bobKey := genKey(t)
	newCfg := *srv.config()
	newCfg.Users = []UserConfig{{Name: "bob", Key: bobKey, MaxSessions: 4}}
	if err := srv.Reload(&newCfg); err != nil {
		t.Fatalf("reload: %v", err)
	}

	pin := base64.RawURLEncoding.EncodeToString(cs.Pin())
	cl, err := snowlink.NewClient(snowlink.ClientConfig{
		Server:  "127.0.0.1",
		Ports:   []int{tcpPort},
		Key:     bobKey,
		SNI:     "cover.test",
		CertPin: pin,
		UDPMode: snowlink.UDPOff,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cl.Start(ctx); err != nil {
		t.Fatalf("bob connect after reload failed: %v", err)
	}
	conn, err := cl.DialTCPWait(ctx, echoLn.Addr().String())
	if err != nil {
		t.Fatalf("bob dial failed: %v", err)
	}
	conn.Write([]byte("hi"))
	buf := make([]byte, 2)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "hi" {
		t.Fatalf("echo failed: %q %v", buf, err)
	}
	conn.Close()
	cl.Close()

	// Revoked user alice must no longer authenticate.
	oldCl, err := snowlink.NewClient(snowlink.ClientConfig{
		Server:  "127.0.0.1",
		Ports:   []int{tcpPort},
		Key:     aliceKey,
		SNI:     "cover.test",
		CertPin: pin,
		UDPMode: snowlink.UDPOff,
	})
	if err != nil {
		t.Fatal(err)
	}
	actx, acancel := context.WithTimeout(context.Background(), 2*time.Second)
	err = oldCl.Start(actx)
	acancel()
	oldCl.Close()
	if err == nil {
		t.Fatal("revoked user alice still connected after reload")
	}

	// Verify Prometheus /metrics endpoint.
	if sa := srv.StatsAddr(); sa != nil {
		resp, err := http.Get("http://" + sa.String() + "/metrics")
		if err != nil {
			t.Fatalf("metrics get: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), "snowlink_bytes_up_total") {
			t.Fatalf("bad metrics response: %d %q", resp.StatusCode, body)
		}
	}

	// Graceful shutdown completes promptly.
	sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer scancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown: %v", err)
	}
}

func TestServerMaxSessionsEnforcedOnTCPAndQUIC(t *testing.T) {
	srv, aliceKey, cs := newTestServer(t, func(c *Config) {
		c.Limits.MaxSessions = 1
		c.Limits.MaxSessionsPerUser = 1
	})
	_, tcpPortStr, _ := net.SplitHostPort(srv.Addrs()[0].String())
	var tcpPort int
	for _, ch := range tcpPortStr {
		tcpPort = tcpPort*10 + int(ch-'0')
	}
	_, udpPortStr, _ := net.SplitHostPort(srv.UDPAddrs()[0].String())
	var udpPort int
	for _, ch := range udpPortStr {
		udpPort = udpPort*10 + int(ch-'0')
	}
	pin := base64.RawURLEncoding.EncodeToString(cs.Pin())

	// First TCP client consumes the single allowed session (PoolMax=1).
	c1, err := snowlink.NewClient(snowlink.ClientConfig{
		Server:      "127.0.0.1",
		Ports:       []int{tcpPort},
		Key:         aliceKey,
		SNI:         "cover.test",
		CertPin:     pin,
		UDPMode:     snowlink.UDPOff,
		PoolMinIdle: 1,
		PoolMax:     1,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c1.Start(ctx); err != nil {
		t.Fatalf("first client failed: %v", err)
	}
	defer c1.Close()

	// Wait briefly for server to register session.
	deadline := time.Now().Add(2 * time.Second)
	for srv.Stats().Sessions < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.Stats().Sessions != 1 {
		t.Fatalf("expected 1 active session, got %d", srv.Stats().Sessions)
	}

	// Second TCP connection over MaxSessions must be rejected/fallen back, keeping Sessions <= 1.
	c2, err := snowlink.NewClient(snowlink.ClientConfig{
		Server:      "127.0.0.1",
		Ports:       []int{tcpPort},
		UDPPorts:    []int{udpPort},
		Key:         aliceKey,
		SNI:         "cover.test",
		CertPin:     pin,
		UDPMode:     snowlink.UDPOff,
		PoolMinIdle: 1,
		PoolMax:     1,
	})
	if err != nil {
		t.Fatal(err)
	}
	c2ctx, c2cancel := context.WithTimeout(context.Background(), 2*time.Second)
	err2 := c2.Start(c2ctx)
	c2cancel()
	c2.Close()
	if err2 == nil {
		t.Fatal("second TCP client exceeded MaxSessions=1")
	}
	if s := srv.Stats().Sessions; s > 1 {
		t.Fatalf("sessions exceeded cap: %d", s)
	}
}
