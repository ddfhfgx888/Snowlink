// Package e2e contains end-to-end tests: real server, real client, loopback.
package e2e

import (
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"snowlink.local/core/tlsx"
	"strconv"
	"testing"

	snowlink "snowlink.local/api"
	"snowlink.local/server"
)

// Env is a running server plus helper targets.
type Env struct {
	Srv     *server.Server
	Key     string
	Pin     string
	TCPAddr string
	UDPAddr string
	Cover   *httptest.Server
	Echo    string // TCP echo
	Source  string // sends N bytes: client writes uint64 N
	UDPEcho string
}

func StartEnv(t testing.TB, udp bool) *Env {
	e := &Env{Key: snowlink.GenerateKey()}
	e.Cover = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "cover") }))
	t.Cleanup(e.Cover.Close)
	e.Echo = listenTCP(t, func(c net.Conn) { io.Copy(c, c); c.(*net.TCPConn).CloseWrite() })
	e.Source = listenTCP(t, func(c net.Conn) {
		var h [8]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint64(h[:])
		buf := make([]byte, 256<<10)
		for n > 0 {
			k := uint64(len(buf))
			if k > n {
				k = n
			}
			if _, err := c.Write(buf[:k]); err != nil {
				return
			}
			n -= k
		}
		c.(*net.TCPConn).CloseWrite()
		io.Copy(io.Discard, c)
	})
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		b := make([]byte, 65535)
		for {
			n, a, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			pc.WriteTo(b[:n], a)
		}
	}()
	e.UDPEcho = pc.LocalAddr().String()
	certs, err := tlsx.SelfSignedStore("www.example.com")
	if err != nil {
		t.Fatal(err)
	}
	e.Pin = base64.RawURLEncoding.EncodeToString(certs.Pin())
	cfg := &server.Config{
		ListenTCP: []string{"127.0.0.1:0"},
		Users:     []server.UserConfig{{Name: "me", Key: e.Key}},
		Certs:     certs,
		Cover:     server.CoverConfig{Upstream: e.Cover.Listener.Addr().String()},
		Outbound:  server.Outbound{AllowPrivate: true},
		LogLevel:  "warn",
	}
	if udp {
		cfg.ListenUDP = []string{"127.0.0.1:0"}
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	s, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e.Srv = s
	e.TCPAddr = s.Addrs()[0].String()
	if udp {
		e.UDPAddr = s.UDPAddrs()[0].String()
	}
	return e
}

// ClientConfig returns a config pointing at the env.
func (e *Env) ClientConfig() snowlink.ClientConfig {
	host, ps, _ := net.SplitHostPort(e.TCPAddr)
	p, _ := strconv.Atoi(ps)
	c := snowlink.ClientConfig{Server: host, Ports: []int{p}, Key: e.Key, SNI: "www.example.com", CertPin: e.Pin, UDPMode: snowlink.UDPOff}
	if e.UDPAddr != "" {
		_, us, _ := net.SplitHostPort(e.UDPAddr)
		up, _ := strconv.Atoi(us)
		c.UDPPorts = []int{up}
		c.UDPMode = snowlink.UDPAuto
	}
	return c
}

func listenTCP(t testing.TB, h func(net.Conn)) string {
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
			go func() { defer c.Close(); h(c) }()
		}
	}()
	return ln.Addr().String()
}
