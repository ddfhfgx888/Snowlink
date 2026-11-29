package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sort"
	"sync"
	"testing"
	"time"

	snowlink "snowlink.local/api"
)

func newClient(t testing.TB, cfg snowlink.ClientConfig) *snowlink.Client {
	c, err := snowlink.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEchoTCP(t *testing.T) {
	e := StartEnv(t, false)
	c := newClient(t, e.ClientConfig())
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := c.DialTCP(context.Background(), e.Echo)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			msg := make([]byte, 1<<20)
			rand.Read(msg)
			go func() { conn.Write(msg); conn.(interface{ CloseWrite() error }).CloseWrite() }()
			got, err := io.ReadAll(conn)
			if err != nil || !bytes.Equal(got, msg) {
				t.Errorf("echo: %v len=%d", err, len(got))
			}
		}()
	}
	wg.Wait()
}

func TestDialErrors(t *testing.T) {
	e := StartEnv(t, false)
	c := newClient(t, e.ClientConfig())
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.DialTCPWait(ctx, dead)
	var de *snowlink.DialError
	if !errors.As(err, &de) || de.Code != 2 {
		t.Fatalf("want DialError code 2, got %v", err)
	}
	// optimistic dial: error at first read
	conn, err := c.DialTCP(ctx, "no-such-host.invalid:80")
	if err != nil {
		t.Fatal(err)
	}
	conn.Write([]byte("x"))
	_, err = conn.Read(make([]byte, 1))
	if !errors.As(err, &de) || de.Code != 1 {
		t.Fatalf("want DialError code 1, got %v", err)
	}
}

func TestWrongKey(t *testing.T) {
	e := StartEnv(t, false)
	cfg := e.ClientConfig()
	cfg.Key = snowlink.GenerateKey()
	c, _ := snowlink.NewClient(cfg)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Start(ctx); !errors.Is(err, snowlink.ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
}

func TestUDPAssociation(t *testing.T) {
	e := StartEnv(t, false)
	c := newClient(t, e.ClientConfig())
	u, err := c.ListenUDP(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	for i := 0; i < 50; i++ {
		msg := make([]byte, 100+i*20)
		rand.Read(msg)
		if _, err := u.WriteTo(msg, e.UDPEcho); err != nil {
			t.Fatal(err)
		}
		u.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 2048)
		n, from, err := u.ReadFrom(buf)
		if err != nil || !bytes.Equal(buf[:n], msg) || from != e.UDPEcho {
			t.Fatalf("udp %d: %v from=%s", i, err, from)
		}
	}
}

func download(t testing.TB, c *snowlink.Client, src string, n uint64) time.Duration {
	conn, err := c.DialTCP(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var h [8]byte
	binary.BigEndian.PutUint64(h[:], n)
	start := time.Now()
	conn.Write(h[:])
	got, err := io.Copy(io.Discard, conn)
	if err != nil || uint64(got) != n {
		t.Fatalf("download got %d/%d: %v", got, n, err)
	}
	return time.Since(start)
}

func TestThroughputLoopback(t *testing.T) {
	e := StartEnv(t, false)
	c := newClient(t, e.ClientConfig())
	const n = 512 << 20
	d := download(t, c, e.Source, n)
	t.Logf("single stream download: %.0f Mbit/s (client+server+targets in one process, loopback)", float64(n)*8/d.Seconds()/1e6)
}

// Small request latency while a bulk download saturates the session (spec §0: p99 added ≤ 50 ms).
func TestLatencyUnderLoad(t *testing.T) {
	e := StartEnv(t, false)
	cfg := e.ClientConfig()
	cfg.PoolMax = 1 // force sharing one TLS connection: worst case for head-of-line
	cfg.PoolMinIdle = 1
	c := newClient(t, cfg)
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			conn, err := c.DialTCP(context.Background(), e.Source)
			if err != nil {
				return
			}
			var h [8]byte
			binary.BigEndian.PutUint64(h[:], 256<<20)
			conn.Write(h[:])
			io.Copy(io.Discard, conn)
			conn.Close()
		}
	}()
	time.Sleep(300 * time.Millisecond)
	conn, err := c.DialTCP(context.Background(), e.Echo)
	if err != nil {
		t.Fatal(err)
	}
	var lat []time.Duration
	buf := make([]byte, 64)
	for i := 0; i < 200; i++ {
		s := time.Now()
		conn.Write(buf)
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatal(err)
		}
		lat = append(lat, time.Since(s))
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	t.Logf("echo RTT under load: p50=%v p99=%v max=%v", lat[100], lat[198], lat[199])
	if lat[198] > 50*time.Millisecond {
		t.Errorf("p99 %v exceeds 50 ms", lat[198])
	}
}

func TestProbeGetsCover(t *testing.T) {
	e := StartEnv(t, false)
	c, err := tls.Dial("tcp", e.TCPAddr, &tls.Config{InsecureSkipVerify: true, ServerName: "www.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	b, _ := io.ReadAll(c)
	if !bytes.Contains(b, []byte("cover")) {
		t.Fatalf("probe did not reach cover: %q", b)
	}
}
