package inbound

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"
)

type stubHandler struct {
	tcpEcho string
	udpRecv chan string
}

func (h *stubHandler) DialTCP(ctx context.Context, hostport, src string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", h.tcpEcho)
}

func (h *stubHandler) OpenUDP(ctx context.Context, src string, onRecv func(from string, p []byte)) (UDPSession, error) {
	return &stubUDP{onRecv: onRecv, got: h.udpRecv}, nil
}

type stubUDP struct {
	onRecv func(string, []byte)
	got    chan string
}

func (u *stubUDP) Send(dest string, p []byte) error {
	u.got <- dest + ":" + string(p)
	u.onRecv(dest, p)
	return nil
}

func (u *stubUDP) Close() error { return nil }

func TestSOCKS5AuthConnectAndShortDomainUDP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()

	h := &stubHandler{tcpEcho: ln.Addr().String(), udpRecv: make(chan string, 4)}
	srv, err := ListenSOCKS("127.0.0.1:0", h, "user", "pass")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Wrong credentials must fail.
	bad, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	bad.SetDeadline(time.Now().Add(3 * time.Second))
	bad.Write([]byte{5, 1, 2})
	var m [2]byte
	if _, err := io.ReadFull(bad, m[:]); err != nil || m[1] != 2 {
		t.Fatalf("method reply: %v %v", m, err)
	}
	bad.Write([]byte{1, 4, 'u', 's', 'e', 'r', 5, 'w', 'r', 'o', 'n', 'g'})
	var ar [2]byte
	if _, err := io.ReadFull(bad, ar[:]); err != nil || ar[1] == 0 {
		t.Fatalf("bad password accepted: %v %v", ar, err)
	}
	bad.Close()

	// Valid credentials + UDP ASSOCIATE with 1-char domain ("a:53", total packet 9 bytes < 10).
	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	c.Write([]byte{5, 1, 2})
	io.ReadFull(c, m[:])
	c.Write([]byte{1, 4, 'u', 's', 'e', 'r', 4, 'p', 'a', 's', 's'})
	if _, err := io.ReadFull(c, ar[:]); err != nil || ar[1] != 0 {
		t.Fatalf("auth failed: %v %v", ar, err)
	}
	c.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
	var rep [10]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil || rep[1] != 0 {
		t.Fatalf("udp assoc rep: %v %v", rep, err)
	}
	relayAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(binary.BigEndian.Uint16(rep[8:10]))}
	uc, err := net.DialUDP("udp", nil, relayAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	uc.SetDeadline(time.Now().Add(3 * time.Second))
	// 3(rsv+frag) + 1(atyp=3) + 1(len=1) + 1('a') + 2(port=53) + 1('x') = 9 bytes
	pkt := []byte{0, 0, 0, 3, 1, 'a', 0, 53, 'x'}
	uc.Write(pkt)
	select {
	case got := <-h.udpRecv:
		if got != "a:53:x" {
			t.Fatalf("got %q want a:53:x", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("short domain UDP packet dropped")
	}
}

func TestHTTPProxyAuth(t *testing.T) {
	origin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	go http.Serve(origin, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ok")
	}))

	h := &stubHandler{tcpEcho: origin.Addr().String()}
	srv, err := ListenHTTP("127.0.0.1:0", h, "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Missing auth returns 407.
	pu, _ := url.Parse("http://" + srv.Addr().String())
	cl := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}, Timeout: 3 * time.Second}
	resp, err := cl.Get("http://example.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("expected 407, got %d", resp.StatusCode)
	}

	// Valid auth succeeds.
	req, _ := http.NewRequest("GET", "http://example.test/", nil)
	req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("u:p")))
	resp, err = cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "ok" {
		t.Fatalf("got %d %q", resp.StatusCode, b)
	}
}
