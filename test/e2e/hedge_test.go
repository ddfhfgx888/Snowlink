package e2e

import (
	"bytes"
	"context"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A request whose SYN is stuck on one connection (as after a lost packet at
// high RTT) must be hedged onto another connection, and the target must still
// see each request exactly once, even after the stuck SYN finally arrives.
func TestHedgedOpen(t *testing.T) {
	e := StartEnv(t, false)
	var accepts atomic.Int64
	target := listenTCP(t, func(c net.Conn) {
		accepts.Add(1)
		io.Copy(c, c)
		c.(*net.TCPConn).CloseWrite()
	})
	// TCP relay in front of the server; the upstream of connection #0 can be frozen
	var frozen atomic.Bool
	var idx atomic.Int64
	relay := listenTCP(t, func(c net.Conn) {
		n := idx.Add(1) - 1
		up, err := net.Dial("tcp", e.TCPAddr)
		if err != nil {
			return
		}
		defer up.Close()
		go io.Copy(c, up)
		buf := make([]byte, 32<<10)
		for {
			k, err := c.Read(buf)
			for n == 0 && frozen.Load() {
				time.Sleep(5 * time.Millisecond)
			}
			if k > 0 {
				up.Write(buf[:k])
			}
			if err != nil {
				return
			}
		}
	})
	cfg := e.ClientConfig()
	_, ps, _ := net.SplitHostPort(relay)
	p, _ := strconv.Atoi(ps)
	cfg.Ports = []int{p}
	cfg.WarmupBytes = -1
	cfg.Hedge = true
	c := newClient(t, cfg)
	deadline := time.Now().Add(3 * time.Second)
	for c.Stats().TCPConns < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if c.Stats().TCPConns < 2 {
		t.Fatal("pool did not reach 2 connections")
	}
	time.Sleep(100 * time.Millisecond)
	frozen.Store(true)
	const n = 6
	var wg sync.WaitGroup
	start := time.Now()
	var slowest atomic.Int64
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := c.DialTCP(context.Background(), target)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			msg := bytes.Repeat([]byte{byte(i)}, 2000)
			conn.SetDeadline(time.Now().Add(2500 * time.Millisecond))
			conn.Write(msg)
			got := make([]byte, len(msg))
			if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, msg) {
				t.Errorf("request %d: %v", i, err)
			}
			if d := int64(time.Since(start)); d > slowest.Load() {
				slowest.Store(d)
			}
		}()
	}
	wg.Wait()
	st := c.Stats()
	t.Logf("slowest request %v; hedges sent=%d won=%d", time.Duration(slowest.Load()), st.Hedges, st.HedgeWins)
	if st.HedgeWins == 0 {
		t.Error("no hedge won although one connection was frozen")
	}
	frozen.Store(false) // the stuck SYNs now reach the server: they must be refused as duplicates
	time.Sleep(500 * time.Millisecond)
	if a := accepts.Load(); a != n {
		t.Errorf("target saw %d connections for %d requests", a, n)
	}
}
