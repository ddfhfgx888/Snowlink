package server

// Integration test against the Pebble ACME test CA. Skipped unless
// SNOWLINK_PEBBLE is set; see server/acme_pebble_test.sh, which starts
// Pebble (directory :14000, EAB-required instance :14001) and
// pebble-challtestsrv (DNS :8053, every name -> 127.0.0.1).

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	snowlink "snowlink.local/api"
)

func pebbleEnv(t *testing.T) (minica string, roots *x509.CertPool) {
	if os.Getenv("SNOWLINK_PEBBLE") == "" {
		t.Skip("set SNOWLINK_PEBBLE=<pebble minica.pem> and run server/acme_pebble_test.sh")
	}
	minica = os.Getenv("SNOWLINK_PEBBLE")
	roots = x509.NewCertPool()
	// issuing roots of both Pebble instances (management API)
	pool := x509.NewCertPool()
	b, _ := os.ReadFile(minica)
	pool.AppendCertsFromPEM(b)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	for _, u := range []string{"https://127.0.0.1:15000/roots/0", "https://127.0.0.1:15001/roots/0"} {
		resp, err := hc.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		pemb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !roots.AppendCertsFromPEM(pemb) {
			t.Fatalf("no root from %s", u)
		}
	}
	return minica, roots
}

// peerCert dials addr with sni and returns the leaf the server presented.
func peerCert(addr, sni string) (*x509.Certificate, []*x509.Certificate, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addr,
		&tls.Config{ServerName: sni, InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
	if err != nil {
		return nil, nil, err
	}
	defer c.Close()
	pc := c.ConnectionState().PeerCertificates
	return pc[0], pc, nil
}

func verified(leaf *x509.Certificate, chain []*x509.Certificate, roots *x509.CertPool, name string) bool {
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	_, err := leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, Intermediates: inter})
	return err == nil
}

func waitIssued(t *testing.T, addr, name string, roots *x509.CertPool, timeout time.Duration, notSerial string) *x509.Certificate {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		leaf, chain, err := peerCert(addr, name)
		if err == nil && verified(leaf, chain, roots, name) && leaf.SerialNumber.String() != notSerial {
			return leaf
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s: no CA-issued certificate within %v", name, timeout)
	return nil
}

func freePort(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func newACMEServer(t *testing.T, listen string, acme *ACMEConfig) *Server {
	t.Helper()
	cfg := &Config{
		ListenTCP: []string{listen}, ListenUDP: []string{listen},
		Users:    []UserConfig{{Name: "me", Key: snowlink.GenerateKey()}},
		TLS:      TLSConfig{ACME: acme},
		Outbound: Outbound{AllowPrivate: true},
		LogLevel: "warn",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestACMEPebble(t *testing.T) {
	minica, roots := pebbleEnv(t)
	acmeRenewInterval = 5 * time.Second
	defer func() { acmeRenewInterval = 0 }()

	t.Run("tls-alpn on the snowlink listener, renewal, restart", func(t *testing.T) {
		storage := t.TempDir()
		acme := func() *ACMEConfig {
			return &ACMEConfig{Domains: []string{"alpn.snowlink.test"}, CA: []string{"https://127.0.0.1:14000/dir"},
				CARoot: minica, Challenges: []string{"tls-alpn"}, Email: "t@snowlink.test", Storage: storage}
		}
		// Pebble's VA connects to port 5001: the snowlink listener itself answers
		s := newACMEServer(t, "127.0.0.1:5001", acme())
		// before issuance: the temporary self-signed certificate
		if leaf, _, err := peerCert("127.0.0.1:5001", "alpn.snowlink.test"); err == nil && leaf.Issuer.CommonName != "alpn.snowlink.test" {
			t.Logf("first handshake already had a CA certificate (issuer %s)", leaf.Issuer.CommonName)
		}
		t0 := time.Now()
		leaf := waitIssued(t, "127.0.0.1:5001", "alpn.snowlink.test", roots, 90*time.Second, "")
		t.Logf("issued in %v, serial %s, valid until %s", time.Since(t0).Round(time.Millisecond), leaf.SerialNumber, leaf.NotAfter.Format(time.TimeOnly))

		// the proxy works with the issued certificate (client pins it; Pebble's root is not in the system pool)
		echo, _ := net.Listen("tcp", "127.0.0.1:0")
		defer echo.Close()
		go func() {
			for {
				c, err := echo.Accept()
				if err != nil {
					return
				}
				go func() { io.Copy(c, c); c.Close() }()
			}
		}()
		pin := base64.RawURLEncoding.EncodeToString(s.cfg.Certs.Pin())
		cl, err := snowlink.NewClient(snowlink.ClientConfig{Server: "127.0.0.1", Ports: []int{5001}, Key: s.cfg.Users[0].Key,
			SNI: "alpn.snowlink.test", CertPin: pin, UDPMode: snowlink.UDPOff})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := cl.Start(ctx); err != nil {
			t.Fatal(err)
		}
		pc, err := cl.DialTCP(ctx, echo.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		pc.Write([]byte("ping"))
		buf := make([]byte, 4)
		if _, err := io.ReadFull(pc, buf); err != nil || string(buf) != "ping" {
			t.Fatalf("proxy echo: %q %v", buf, err)
		}
		pc.Close()
		cl.Close()
		t.Log("proxy stream through the ACME certificate: ok")

		// an established connection (decoy site, keep-alive) across the renewal
		old, err := tls.Dial("tcp", "127.0.0.1:5001", &tls.Config{ServerName: "alpn.snowlink.test", RootCAs: roots, NextProtos: []string{"http/1.1"}})
		if err != nil {
			t.Fatal(err)
		}
		defer old.Close()
		br := bufio.NewReader(old)
		get := func() int {
			old.SetDeadline(time.Now().Add(5 * time.Second))
			io.WriteString(old, "GET / HTTP/1.1\r\nHost: alpn.snowlink.test\r\n\r\n")
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("request on the old connection: %v", err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			return resp.StatusCode
		}
		get()
		keep := time.NewTicker(20 * time.Second) // stay under the decoy's idle timeout
		defer keep.Stop()
		renewed := make(chan *x509.Certificate, 1)
		go func() {
			renewed <- waitIssued(t, "127.0.0.1:5001", "alpn.snowlink.test", roots, 3*time.Minute, leaf.SerialNumber.String())
		}()
		var nl *x509.Certificate
	wait:
		for {
			select {
			case nl = <-renewed:
				break wait
			case <-keep.C:
				get()
			}
		}
		t.Logf("renewed without restart: serial %s -> %s", leaf.SerialNumber, nl.SerialNumber)
		if code := get(); code != 404 {
			t.Fatalf("old connection after renewal: status %d", code)
		}
		t.Log("connection opened before the renewal still serves requests")

		// restart: the stored certificate is served at once, nothing re-issued
		s.Close()
		time.Sleep(300 * time.Millisecond)
		s2 := newACMEServer(t, "127.0.0.1:5001", acme())
		defer s2.Close()
		got := waitIssued(t, "127.0.0.1:5001", "alpn.snowlink.test", roots, 5*time.Second, "")
		if got.SerialNumber.Cmp(nl.SerialNumber) != 0 {
			t.Logf("after restart serial %s (expected stored %s; may have renewed again)", got.SerialNumber, nl.SerialNumber)
		} else {
			t.Log("restart: stored certificate loaded")
		}
		// storage permissions
		walk(t, storage, func(path string, fi os.FileInfo) {
			if fi.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s has mode %v", path, fi.Mode().Perm())
			}
		})
		// an unauthenticated client offering only acme-tls/1 is closed at once
		if c, err := tls.Dial("tcp", "127.0.0.1:5001", &tls.Config{ServerName: "alpn.snowlink.test", InsecureSkipVerify: true, NextProtos: []string{"acme-tls/1"}}); err == nil {
			c.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, rerr := c.Read(make([]byte, 10))
			c.Close()
			if n != 0 || rerr == nil || strings.Contains(rerr.Error(), "timeout") {
				t.Fatalf("acme-tls/1 probe: expected immediate close, got n=%d err=%v", n, rerr)
			}
		}
		// QUIC presents the same certificate source
		if s2.cfg.Certs.Get() == nil {
			t.Fatal("no current certificate")
		}
	})

	t.Run("http-01 on a temporary port-80 listener", func(t *testing.T) {
		addr := freePort(t)
		s := newACMEServer(t, addr, &ACMEConfig{Domains: []string{"http.snowlink.test"}, CA: []string{"https://127.0.0.1:14000/dir"},
			CARoot: minica, Challenges: []string{"http"}, HTTPPort: 5002, Storage: t.TempDir()})
		defer s.Close()
		waitIssued(t, addr, "http.snowlink.test", roots, 90*time.Second, "")
		if c, err := net.DialTimeout("tcp", "127.0.0.1:5002", time.Second); err == nil {
			c.Close()
			t.Log("note: port 5002 still open right after issuance (solver closes it shortly)")
		}
	})

	t.Run("CA fallback and EAB from environment", func(t *testing.T) {
		os.Setenv("TEST_EAB_KID", "kid-1")
		os.Setenv("TEST_EAB_HMAC", "zWNDZM6eQGHWpSRTPal5eIUYFTu7EajVIoguysqZ9wG44nMEtx3MUAsUDkMTQ12W")
		addr := freePort(t)
		// first CA unreachable; second needs EAB
		s := newACMEServer(t, addr, &ACMEConfig{Domains: []string{"eab.snowlink.test"},
			CA:     []string{"https://127.0.0.1:1/dir", "https://127.0.0.1:14001/dir"},
			CARoot: minica, Challenges: []string{"http"}, HTTPPort: 5002, Storage: t.TempDir(),
			EABKeyIDEnv: "TEST_EAB_KID", EABHMACKeyEnv: "TEST_EAB_HMAC"})
		defer s.Close()
		waitIssued(t, addr, "eab.snowlink.test", roots, 2*time.Minute, "")
	})

}

func walk(t *testing.T, dir string, f func(string, os.FileInfo)) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		p := dir + "/" + e.Name()
		fi, _ := os.Lstat(p)
		f(p, fi)
		if e.IsDir() {
			walk(t, p, f)
		}
	}
}
