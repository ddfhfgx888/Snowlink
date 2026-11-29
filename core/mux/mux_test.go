package mux

import (
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func tcpPair(t testing.TB) (net.Conn, net.Conn) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := make(chan net.Conn, 1)
	go func() { c, _ := ln.Accept(); ch <- c }()
	a, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return a, <-ch
}

func pair(t testing.TB, cc, sc Config) (*Session, *Session) {
	a, b := tcpPair(t)
	cc.Client = true
	return NewSession(a, cc), NewSession(b, sc)
}

// echo server: every accepted stream is echoed back.
func echo(s *Session) {
	for {
		st, err := s.Accept()
		if err != nil {
			return
		}
		go func() {
			st.SynAck()
			io.Copy(st, st)
			st.CloseWrite()
		}()
	}
}

func TestEchoAndHalfClose(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go echo(s)
	msg := make([]byte, 3<<20)
	rand.Read(msg)
	st, err := c.Open(1, "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	go func() { st.Write(msg); st.CloseWrite() }()
	got, err := io.ReadAll(st)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("echo mismatch: %d vs %d", len(got), len(msg))
	}
	if err := st.WaitSynAck(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := c.NumStreams(); n != 0 {
		t.Fatalf("stream leak: %d", n)
	}
}

func TestManyConcurrentStreams(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go echo(s)
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			msg := make([]byte, 100<<10+i*997)
			rand.Read(msg)
			st, err := c.Open(1, "h:1")
			if err != nil {
				t.Error(err)
				return
			}
			go func() { st.Write(msg); st.CloseWrite() }()
			got, _ := io.ReadAll(st)
			if !bytes.Equal(got, msg) {
				t.Errorf("stream %d mismatch", i)
			}
		}(i)
	}
	wg.Wait()
}

// A stream whose reader stalls must not block other streams (AnyTLS C3).
func TestSlowStreamIsolation(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		for {
			st, err := s.Accept()
			if err != nil {
				return
			}
			go func() { // source: send forever
				buf := make([]byte, 32<<10)
				for {
					if _, err := st.Write(buf); err != nil {
						return
					}
				}
			}()
		}
	}()
	stalled, _ := c.Open(1, "slow:1")
	stalled.flushSYN()
	time.Sleep(200 * time.Millisecond) // let it fill its window and stall
	fast, _ := c.Open(1, "fast:1")
	fast.flushSYN()
	deadline := time.Now().Add(2 * time.Second)
	fast.SetReadDeadline(deadline)
	var got int64
	buf := make([]byte, 64<<10)
	for got < 64<<20 {
		n, err := fast.Read(buf)
		if err != nil {
			t.Fatalf("fast stream blocked after %d bytes: %v", got, err)
		}
		got += int64(n)
	}
	stalled.mu.Lock()
	buffered := stalled.rlen
	stalled.mu.Unlock()
	if buffered > int(DefaultStreamWindow)*2 {
		t.Fatalf("stalled stream buffered %d bytes beyond its window", buffered)
	}
	t.Logf("fast stream moved %d MiB while other stalled with %d KiB buffered", got>>20, buffered>>10)
}

func TestWindowAutoTune(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		st, _ := s.Accept()
		buf := make([]byte, 64<<10)
		for i := 0; i < 1600; i++ {
			st.Write(buf)
		}
		st.CloseWrite()
	}()
	st, _ := c.Open(1, "x:1")
	n, _ := io.Copy(io.Discard, st)
	st.mu.Lock()
	w := st.rwin
	st.mu.Unlock()
	if n != 1600*64<<10 {
		t.Fatalf("got %d", n)
	}
	if w <= DefaultStreamWindow {
		t.Fatalf("window did not grow: %d", w)
	}
	t.Logf("window grew to %d KiB", w>>10)
}

func TestBudgetCapsGrowth(t *testing.T) {
	b := &Budget{Limit: 0}
	c, s := pair(t, Config{Budget: b}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		st, _ := s.Accept()
		buf := make([]byte, 64<<10)
		for i := 0; i < 200; i++ {
			st.Write(buf)
		}
		st.CloseWrite()
	}()
	st, _ := c.Open(1, "x:1")
	io.Copy(io.Discard, st)
	if st.rwin != DefaultStreamWindow || b.Used() != 0 {
		t.Fatalf("budget not respected: win=%d used=%d", st.rwin, b.Used())
	}
}

func TestResetPropagates(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		st, _ := s.Accept()
		st.Reset(2, "connection refused")
	}()
	st, _ := c.Open(1, "x:1")
	_, err := st.Read(make([]byte, 10))
	r, ok := IsReset(err)
	if !ok || r.Code != 2 {
		t.Fatalf("want reset code 2, got %v", err)
	}
}

func TestStallDetection(t *testing.T) {
	a, b := tcpPair(t)
	defer b.Close()
	c := NewSession(a, Config{Client: true, StallTimeout: 600 * time.Millisecond})
	// peer never answers (black hole): b is never read
	select {
	case <-c.Closed():
		if c.Err() != ErrStalled {
			t.Fatalf("err=%v", c.Err())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stall not detected")
	}
}

func TestRTT(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	time.Sleep(100 * time.Millisecond)
	if c.RTT() <= 0 || c.RTT() > 50*time.Millisecond {
		t.Fatalf("rtt %v", c.RTT())
	}
}

func BenchmarkThroughput(b *testing.B) {
	c, s := pair(b, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		for {
			st, err := s.Accept()
			if err != nil {
				return
			}
			go io.Copy(io.Discard, st)
		}
	}()
	st, _ := c.Open(1, "x:1")
	buf := make([]byte, 128<<10)
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st.Write(buf)
	}
}

// A fresh stream gets the up-front window with its SYN, and all budget is
// returned when the session closes.
func TestFirstWindowAndBudgetRelease(t *testing.T) {
	a, b := net.Pipe()
	bud := &Budget{Limit: 64 << 20}
	cs := NewSession(a, Config{Client: true, Budget: bud, FirstStreamWindow: 2 << 20, FirstSessionWindow: 4 << 20})
	ss := NewSession(b, Config{})
	st, err := cs.Open(1, "example.com:80")
	if err != nil {
		t.Fatal(err)
	}
	st.Write([]byte("x"))
	rs, err := ss.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// the server must be able to send 2 MiB without any window update from a reader
	done := make(chan error, 1)
	go func() {
		_, err := rs.Write(make([]byte, 2<<20))
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("2 MiB write blocked: up-front window not granted")
	}
	if bud.Used() == 0 {
		t.Fatal("budget not charged")
	}
	cs.Close()
	ss.Close()
	time.Sleep(50 * time.Millisecond)
	if u := bud.Used(); u != 0 {
		t.Fatalf("budget leaked: %d", u)
	}
}
