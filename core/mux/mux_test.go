package mux

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"snowlink.local/core/frame"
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

func TestSynChDoubleCloseNoPanic(t *testing.T) {
	for i := 0; i < 64; i++ {
		c, s := pair(t, Config{}, Config{})
		go func() {
			st, err := s.Accept()
			if err != nil {
				return
			}
			st.SynAck()
		}()
		st, err := c.Open(frame.KindTCP, "race.test:80")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); st.flushSYN() }()
		go func() { defer wg.Done(); time.Sleep(time.Millisecond); st.Close() }()
		wg.Wait()
		c.Close()
		s.Close()
	}
}

func TestWriteDeadlineDoesNotDropSYN(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go echo(s)
	st, err := c.Open(frame.KindTCP, "deadline.test:80")
	if err != nil {
		t.Fatal(err)
	}
	// Expired write deadline before first Write must fail WITHOUT consuming synSent.
	st.SetWriteDeadline(time.Now().Add(-time.Second))
	if _, err := st.Write([]byte("nope")); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("want deadline exceeded, got %v", err)
	}
	st.SetWriteDeadline(time.Time{})
	if _, err := st.Write([]byte("ok")); err != nil {
		t.Fatalf("write after clearing deadline failed: %v", err)
	}
	st.CloseWrite()
	got, err := io.ReadAll(st)
	if err != nil || string(got) != "ok" {
		t.Fatalf("got %q err %v (SYN dropped?)", got, err)
	}
}

func TestReadFromServerSpeaksFirstNoDeadlock(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		st, err := s.Accept()
		if err != nil {
			return
		}
		st.SynAck()
		st.Write([]byte("SSH-2.0-banner\n"))
		io.Copy(io.Discard, st)
		st.Close()
	}()
	st, err := c.Open(frame.KindTCP, "ssh.test:22")
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	// Start io.Copy(st, pr) while pr is blocked waiting for server banner.
	copyDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(st, pr)
		copyDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	st.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, err := st.Read(buf)
	if err != nil || string(buf[:n]) != "SSH-2.0-banner\n" {
		t.Fatalf("banner read failed: %q %v", buf[:n], err)
	}
	pw.Close()
	<-copyDone
}

func TestStreamZeroSYNAndOversizedPingRejected(t *testing.T) {
	// Stream ID 0 SYN must close session with ErrBadFrame.
	a, b := net.Pipe()
	ss := NewSession(b, Config{})
	defer ss.Close()
	var hdr [frame.HeaderLen]byte
	frame.PutHeader(hdr[:], frame.SYN, 0, 1)
	a.Write(append(hdr[:], frame.KindTCP))
	select {
	case <-ss.Closed():
		if !errors.Is(ss.Err(), frame.ErrBadFrame) {
			t.Fatalf("stream 0 SYN: got err %v, want ErrBadFrame", ss.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream 0 SYN did not close session")
	}
	a.Close()

	// Oversized Ping (>64 bytes) must close session with ErrBadFrame.
	a2, b2 := net.Pipe()
	ss2 := NewSession(b2, Config{})
	defer ss2.Close()
	frame.PutHeader(hdr[:], frame.Ping, 0, 128)
	go func() {
		a2.Write(append(hdr[:], make([]byte, 128)...))
	}()
	select {
	case <-ss2.Closed():
		if !errors.Is(ss2.Err(), frame.ErrBadFrame) {
			t.Fatalf("oversized ping: got err %v, want ErrBadFrame", ss2.Err())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("oversized ping did not close session")
	}
	a2.Close()
}

func TestControlQueueOverflowClosesSession(t *testing.T) {
	a, b := net.Pipe()
	ss := NewSession(b, Config{MaxControlQueue: 1024})
	defer ss.Close()
	defer a.Close()
	// Flood Ping frames without reading Pong responses from a; server's hi queue must overflow.
	var hdr [frame.HeaderLen]byte
	frame.PutHeader(hdr[:], frame.Ping, 0, 8)
	ping := append(hdr[:], make([]byte, 8)...)
	go func() {
		for i := 0; i < 1000; i++ {
			if _, err := a.Write(ping); err != nil {
				return
			}
		}
	}()
	select {
	case <-ss.Closed():
		if !errors.Is(ss.Err(), ErrControlOverflow) {
			t.Fatalf("expected ErrControlOverflow, got %v", ss.Err())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("control queue overflow not enforced")
	}
}

func TestSettingsTLVPaddingNegotiation(t *testing.T) {
	want := [][2]int{{400, 800}, {600, 1200}}
	c, s := pair(t, Config{}, Config{Hello: true, PadTargets: want})
	defer c.Close()
	defer s.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.wmu.Lock()
		got := append([][2]int(nil), c.padTargets...)
		c.wmu.Unlock()
		if len(got) == 2 && got[0] == want[0] && got[1] == want[1] {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("client did not adopt server PadTargets from Settings TLV")
}

func TestRingBufferWraparound(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		st, err := s.Accept()
		if err != nil {
			return
		}
		st.SynAck()
		chunk := make([]byte, 137)
		for i := range chunk {
			chunk[i] = byte(i)
		}
		for i := 0; i < 500; i++ {
			if _, err := st.Write(chunk); err != nil {
				return
			}
		}
		st.CloseWrite()
	}()
	st, err := c.Open(frame.KindTCP, "ring.test:80")
	if err != nil {
		t.Fatal(err)
	}
	st.flushSYN()
	var got []byte
	buf := make([]byte, 53) // prime size to force wraparound across ring boundaries
	for {
		n, err := st.Read(buf)
		if n > 0 {
			got = append(got, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 500*137 {
		t.Fatalf("len=%d want %d", len(got), 500*137)
	}
	for i := 0; i < len(got); i++ {
		if got[i] != byte(i%137) {
			t.Fatalf("mismatch at byte %d: got %d want %d", i, got[i], byte(i%137))
		}
	}
}

// Idle keep-alive streams hold large granted windows but no data. They must
// not use up the budget: a new download still gets its first window and may
// grow. (When grants were charged, a long-running client ended up with
// 256 KiB windows, about 15 Mbit/s per stream at 130 ms.)
func TestIdleStreamsDoNotStarveNewOnes(t *testing.T) {
	b := &Budget{Limit: 16 << 20}
	c, s := pair(t, Config{Budget: b, FirstStreamWindow: 2 << 20, FirstSessionWindow: 4 << 20}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		for {
			if _, err := s.Accept(); err != nil {
				return
			}
		}
	}()
	win := func(st *Stream) uint32 {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.rwin
	}
	for i := 0; i < 100; i++ {
		st, err := c.Open(1, "idle:1")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if w := win(st); w != 2<<20 {
			t.Fatalf("stream %d: first window %d, want %d", i, w, 2<<20)
		}
	}
	if u := b.Used(); u != 0 {
		t.Fatalf("idle streams use %d bytes of the budget", u)
	}
	// data nobody reads does count, and stops speculative grants
	b.add(12 << 20)
	st, err := c.Open(1, "late:1")
	if err != nil {
		t.Fatal(err)
	}
	st.Write([]byte("x"))
	if w := win(st); w != DefaultStreamWindow {
		t.Fatalf("window %d granted although the budget is in use", w)
	}
	b.add(-12 << 20)
}
