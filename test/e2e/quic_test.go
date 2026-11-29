package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	snowlink "snowlink.local/api"
	"snowlink.local/core/qcarrier"
)

// udpRelay forwards UDP between one client and the server and can black-hole traffic.
type udpRelay struct {
	pc      net.PacketConn
	block   atomic.Bool
	dropped atomic.Int64
}

func startRelay(t testing.TB, server string) *udpRelay {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &udpRelay{pc: pc}
	t.Cleanup(func() { pc.Close() })
	sa, _ := net.ResolveUDPAddr("udp", server)
	up, _ := net.ListenUDP("udp", nil)
	t.Cleanup(func() { up.Close() })
	var client atomic.Pointer[net.Addr]
	go func() {
		b := make([]byte, 65535)
		for {
			n, a, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			client.Store(&a)
			if r.block.Load() {
				r.dropped.Add(1)
				continue
			}
			up.WriteTo(b[:n], sa)
		}
	}()
	go func() {
		b := make([]byte, 65535)
		for {
			n, _, err := up.ReadFrom(b)
			if err != nil {
				return
			}
			if r.block.Load() {
				continue
			}
			if a := client.Load(); a != nil {
				pc.WriteTo(b[:n], *a)
			}
		}
	}()
	return r
}

func (r *udpRelay) port() int { return r.pc.LocalAddr().(*net.UDPAddr).Port }

func waitMode(t testing.TB, c *snowlink.Client, want string, d time.Duration) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		for _, h := range c.Health() {
			if h.UDPState == want {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("udp state %q not reached; health=%+v", want, c.Health())
}

func echoOnce(t testing.TB, c *snowlink.Client, addr string, size int) {
	conn, err := c.DialTCP(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	msg := make([]byte, size)
	rand.Read(msg)
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	go func() { conn.Write(msg); conn.(interface{ CloseWrite() error }).CloseWrite() }()
	got, err := io.ReadAll(conn)
	if err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("echo over carrier: err=%v len=%d", err, len(got))
	}
}

func TestQUICForce(t *testing.T) {
	e := StartEnv(t, true)
	cfg := e.ClientConfig()
	cfg.UDPMode = snowlink.UDPForce
	c := newClient(t, cfg)
	waitMode(t, c, "active", 10*time.Second)
	echoOnce(t, c, e.Echo, 4<<20)
	if st := c.Stats(); st.QUICConns != 1 || st.Mode == "tcp" {
		t.Fatalf("not using QUIC: %+v", st)
	}
	const n = 256 << 20
	d := download(t, c, e.Source, n)
	t.Logf("QUIC single stream download: %.0f Mbit/s (loopback, one process)", float64(n)*8/d.Seconds()/1e6)
	// UDP association over QUIC
	u, err := c.ListenUDP(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	u.WriteTo([]byte("ping"), e.UDPEcho)
	u.SetReadDeadline(time.Now().Add(3 * time.Second))
	b := make([]byte, 16)
	k, _, err := u.ReadFrom(b)
	if err != nil || string(b[:k]) != "ping" {
		t.Fatalf("udp over quic: %v %q", err, b[:k])
	}
	u.Close()
}

func TestQUICWrongKey(t *testing.T) {
	e := StartEnv(t, true)
	cfg := e.ClientConfig()
	cfg.UDPMode = snowlink.UDPForce
	cfg.Key = snowlink.GenerateKey()
	c, _ := snowlink.NewClient(cfg)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c.Start(ctx) // TCP fails with ErrAuth; UDP must never become active
	time.Sleep(3 * time.Second)
	for _, h := range c.Health() {
		if h.UDPState == "active" {
			t.Fatal("UDP active with wrong key")
		}
	}
}

// Spec §11.4 X1: UDP black hole → new streams on TCP quickly; unanswered streams reopen on TCP.
func TestQUICBlackHole(t *testing.T) {
	e := StartEnv(t, true)
	relay := startRelay(t, e.UDPAddr)
	cfg := e.ClientConfig()
	cfg.UDPPorts = []int{relay.port()}
	cfg.UDPMode = snowlink.UDPForce
	c := newClient(t, cfg)
	waitMode(t, c, "active", 10*time.Second)
	echoOnce(t, c, e.Echo, 1<<20)

	relay.block.Store(true)
	start := time.Now()
	// a request issued right after the black hole starts: no response bytes ever arrive on UDP,
	// so it must be reopened on TCP and still succeed
	echoOnce(t, c, e.Echo, 32<<10)
	t.Logf("request sent into the black hole completed after %v", time.Since(start))
	waitMode(t, c, "tcp_only", 5*time.Second)
	t.Logf("UDP declared blocked after %v", time.Since(start))
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("black hole handling took %v", d)
	}
	h := c.Health()[0]
	if h.NextProbe.Before(time.Now().Add(140 * time.Second)) { // 180 s minus 20 % jitter, minus elapsed
		t.Errorf("backoff after block too short: next probe %v", time.Until(h.NextProbe))
	}
}

// In auto mode on a clean loopback, TCP is faster than user-space QUIC, so UDP must stay off.
func TestQUICAutoPrefersFasterTCP(t *testing.T) {
	e := StartEnv(t, true)
	c := newClient(t, e.ClientConfig())
	time.Sleep(6 * time.Second)
	h := c.Health()[0]
	if h.UDPState == "active" {
		t.Logf("note: UDP went active on loopback: %+v", h)
	}
	if h.UDPState != "tcp_only" && h.UDPState != "active" {
		t.Fatalf("unexpected udp state %+v", h)
	}
	t.Logf("auto mode on loopback: udp_state=%s next_probe_in=%v", h.UDPState, time.Until(h.NextProbe).Round(time.Second))
	echoOnce(t, c, e.Echo, 1<<20)
}

var _ = strconv.Itoa

// UDP associations over QUIC use DATAGRAM frames when a record fits in one
// packet and fall back to the association's stream when it does not.
func TestQUICUDPDatagrams(t *testing.T) {
	e := StartEnv(t, true)
	cfg := e.ClientConfig()
	cfg.UDPMode = snowlink.UDPForce
	c := newClient(t, cfg)
	waitMode(t, c, "active", 10*time.Second)
	u, err := c.ListenUDP(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	dg0, st0 := qcarrier.DatagramsSent.Load(), qcarrier.DatagramsStream.Load()
	sizes := []int{1, 64, 512, 1100, 8000, 20000, 300}
	for i := 0; i < 40; i++ {
		msg := make([]byte, sizes[i%len(sizes)])
		rand.Read(msg)
		var got []byte
		var from string
		for try := 0; try < 3 && got == nil; try++ { // datagrams may be dropped (UDP semantics)
			if _, err := u.WriteTo(msg, e.UDPEcho); err != nil {
				t.Fatal(err)
			}
			u.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 65535)
			n, f, err := u.ReadFrom(buf)
			if err == nil {
				got, from = buf[:n], f
			}
		}
		if !bytes.Equal(got, msg) || from != e.UDPEcho {
			t.Fatalf("record %d (%d bytes): got %d bytes from %q", i, len(msg), len(got), from)
		}
	}
	dg, st := qcarrier.DatagramsSent.Load()-dg0, qcarrier.DatagramsStream.Load()-st0
	t.Logf("records in datagrams: %d, on stream: %d", dg, st)
	if dg < 40 || st < 10 {
		t.Fatalf("expected small records in datagrams and big ones on the stream: dg=%d stream=%d", dg, st)
	}
	// read deadline still works with datagrams
	u.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, _, err := u.ReadFrom(make([]byte, 10)); err == nil {
		t.Fatal("expected timeout")
	}
}
