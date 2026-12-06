package tlsx

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"snowlink.local/core/auth"
)

func keys() auth.Keys {
	b := make([]byte, 32)
	rand.Read(b)
	return auth.Derive(b)
}

// the web site behind the server: plain HTTP answering "cover"
func cover(t *testing.T) string {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "cover") }))
	t.Cleanup(s.Close)
	return s.Listener.Addr().String()
}

func front(t *testing.T, k auth.Keys, fb string) (string, *CertStore) {
	cs, err := SelfSignedStore("site.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(ServerConfig{Users: []User{{Name: "me", Keys: k}}, Cert: cs, Fallback: fb, HandshakeTimeout: 2 * time.Second})
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				tc, user, err := srv.Handshake(c)
				if err != nil {
					return
				}
				b := make([]byte, 5)
				io.ReadFull(tc, b)
				io.WriteString(tc, string(b)+" "+user)
				tc.Close()
			}()
		}
	}()
	return ln.Addr().String(), cs
}

func dial(t *testing.T, addr string, k auth.Keys, pin []byte) (net.Conn, error) {
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return Client(ctx, raw, &k, "site.test", "chrome", pin)
}

func TestAuthOK(t *testing.T) {
	k := keys()
	addr, cs := front(t, k, cover(t))
	for _, fp := range []string{"chrome", "firefox", "safari", "edge", "ios"} {
		raw, _ := net.Dial("tcp", addr)
		c, err := Client(context.Background(), raw, &k, "site.test", fp, cs.Pin())
		if err != nil {
			t.Fatalf("%s: %v", fp, err)
		}
		io.WriteString(c, "hello")
		b, _ := io.ReadAll(c)
		if string(b) != "hello me" {
			t.Fatalf("%s: got %q", fp, b)
		}
		c.Close()
	}
}

// A client with the wrong key completes TLS but is served the web site.
func TestWrongKeyGetsSite(t *testing.T) {
	addr, cs := front(t, keys(), cover(t))
	c, err := dial(t, addr, keys(), cs.Pin())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// end the line: the random auth pad only sometimes contains a newline,
	// and without one the site keeps waiting for the rest of the request line
	io.WriteString(c, "hello\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	b, _ := io.ReadAll(c)
	if !strings.Contains(string(b), "HTTP/1.1 400") {
		t.Fatalf("expected the site's answer to garbage, got %q", b)
	}
}

// A browser-like probe gets the site, through the upstream and through the built-in one.
func TestProbeSeesSite(t *testing.T) {
	for _, fb := range []string{cover(t), ""} {
		addr, _ := front(t, keys(), fb)
		tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: "site.test"}}
		start := time.Now()
		resp, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Get("https://" + addr + "/")
		if err != nil {
			t.Fatalf("fallback %q: %v", fb, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if fb != "" && string(b) != "cover" {
			t.Fatalf("got %q", b)
		}
		if fb == "" && resp.StatusCode != 404 {
			t.Fatalf("built-in site: status %d", resp.StatusCode)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("probe answered after %v: a short request must not wait for more bytes", d)
		}
		tr.CloseIdleConnections()
	}
}

func TestPinAndChainVerification(t *testing.T) {
	k := keys()
	addr, _ := front(t, k, "")
	// wrong pin
	if _, err := dial(t, addr, k, make([]byte, 32)); !errors.Is(err, ErrCertMismatch) {
		t.Fatalf("wrong pin: %v", err)
	}
	// no pin: a self-signed certificate must be rejected by chain verification
	if _, err := dial(t, addr, k, nil); !errors.Is(err, ErrCertMismatch) {
		t.Fatalf("self-signed without pin: %v", err)
	}
}

// A token is bound to its TLS session: replaying the first record's
// plaintext on another connection does not authenticate.
func TestTokenNotReplayable(t *testing.T) {
	k := keys()
	addr, _ := front(t, k, cover(t))
	c1, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	st := c1.ConnectionState()
	ekm, _ := st.ExportKeyingMaterial(auth.ExporterLabel, nil, 32)
	hdr := append(auth.Token(&k, ekm), 0, 0)
	c2, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.Write(append(hdr, "hello"...))
	// on its own session the token works
	c1.Write(append(hdr, "hello"...))
	b, _ := io.ReadAll(c1)
	if string(b) != "hello me" {
		t.Fatalf("own session: %q", b)
	}
	c2.SetReadDeadline(time.Now().Add(3 * time.Second))
	b, _ = io.ReadAll(c2)
	if strings.Contains(string(b), "hello me") {
		t.Fatal("token from another session was accepted")
	}
}

// The ClientHello must still carry renegotiation_info (as the browser does)
// although renegotiation is disabled locally for the exporter.
func TestHelloKeepsRenegotiationInfo(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	k := keys()
	go Client(context.Background(), a, &k, "site.test", "chrome", nil)
	buf := make([]byte, 4096)
	b.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _ := io.ReadAtLeast(b, buf, 600)
	if !strings.Contains(string(buf[:n]), "\xff\x01\x00\x01\x00") {
		t.Fatal("renegotiation_info missing from ClientHello")
	}
	if !strings.Contains(string(buf[:n]), "site.test") {
		t.Fatal("SNI missing")
	}
}

func TestRandomFingerprintAuth(t *testing.T) {
	k := keys()
	addr, cs := front(t, k, cover(t))
	for i := 0; i < 10; i++ {
		raw, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		c, err := Client(context.Background(), raw, &k, "site.test", "random", cs.Pin())
		if err != nil {
			raw.Close()
			t.Fatalf("random iter %d: %v", i, err)
		}
		io.WriteString(c, "hello")
		b, _ := io.ReadAll(c)
		c.Close()
		if string(b) != "hello me" {
			t.Fatalf("random iter %d: got %q", i, b)
		}
	}
}

func TestHTTP2CoverFallbackAndFallbackConn(t *testing.T) {
	k := keys()
	cs, err := SelfSignedStore("site.test")
	if err != nil {
		t.Fatal(err)
	}
	fb := cover(t)
	srv := NewServer(ServerConfig{
		Users:              []User{{Name: "me", Keys: k}},
		Cert:               cs,
		Fallback:           fb,
		HandshakeTimeout:   2 * time.Second,
		AllowHTTP2Fallback: true,
	})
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
			go func() {
				tc, _, err := srv.Handshake(c)
				if err != nil {
					return
				}
				// Simulate MaxSessions hit by routing authenticated conn to FallbackConn.
				srv.FallbackConn(tc)
			}()
		}
	}()
	// Test 1: HTTP/2 probe via Handshake negotiates h2 and receives cover body.
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, ServerName: "site.test"},
		ForceAttemptHTTP2: true,
	}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Get("https://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatalf("h2 probe: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.ProtoMajor != 2 || string(b) != "cover" {
		t.Fatalf("expected HTTP/2 cover, got HTTP/%d.%d %q", resp.ProtoMajor, resp.ProtoMinor, b)
	}

	// Test 2: FallbackConn on a raw accepted TCP conn serves cover directly (used on MaxSessions).
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln2.Close() })
	go func() {
		for {
			c, err := ln2.Accept()
			if err != nil {
				return
			}
			go srv.FallbackConn(c)
		}
	}()
	resp2, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Get("https://" + ln2.Addr().String() + "/")
	if err != nil {
		t.Fatalf("FallbackConn h2 probe: %v", err)
	}
	b2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.ProtoMajor != 2 || string(b2) != "cover" {
		t.Fatalf("FallbackConn expected HTTP/2 cover, got HTTP/%d.%d %q", resp2.ProtoMajor, resp2.ProtoMinor, b2)
	}
}
