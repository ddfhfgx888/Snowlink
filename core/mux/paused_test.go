package mux

import (
	"io"
	"testing"
	"time"

	"snowlink.local/core/pool"
)

// An application that stops reading one download (a paused video, a throttled
// updater) must not take the other streams of the connection down with it.
func TestPausedStreamDoesNotBlockSession(t *testing.T) {
	c, s := pair(t, Config{FirstStreamWindow: 4 << 20, FirstSessionWindow: 4 << 20}, Config{})
	defer c.Close()
	defer s.Close()
	go func() {
		for {
			st, err := s.Accept()
			if err != nil {
				return
			}
			go func() {
				if st.Target() == "flood:1" {
					buf := make([]byte, 64<<10)
					for {
						if _, err := st.Write(buf); err != nil {
							return
						}
					}
				}
				io.Copy(st, st)
			}()
		}
	}()
	paused, err := c.Open(1, "flood:1")
	if err != nil {
		t.Fatal(err)
	}
	paused.flushSYN()
	// wait until the sender has filled the whole stream window
	for i := 0; i < 300; i++ {
		paused.mu.Lock()
		full := paused.rlen == int(paused.rwin)
		paused.mu.Unlock()
		if full {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, err := c.Open(1, "echo:1")
	if err != nil {
		t.Fatal(err)
	}
	st.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := st.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(st, b); err != nil {
		t.Fatalf("second stream blocked by the paused one: %v", err)
	}
}

// Every received frame used to keep a 16 KiB buffer, however small it was.
func TestSmallFramesShareBuffers(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	const n = 20000
	go func() {
		st, err := s.Accept()
		if err != nil {
			return
		}
		for i := 0; i < n; i++ {
			st.Write([]byte{byte(i)})
		}
		st.CloseWrite()
	}()
	st, _ := c.Open(1, "x:1")
	st.flushSYN()
	for i := 0; i < 500; i++ {
		st.mu.Lock()
		done := st.rlen == n
		st.mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st.mu.Lock()
	held, l := st.rcount*pool.FrameSize, st.rlen
	st.mu.Unlock()
	if l != n {
		t.Fatalf("received %d of %d", l, n)
	}
	if held > 2*l+2*pool.FrameSize {
		t.Fatalf("%d bytes of data hold %d bytes of buffers", l, held)
	}
	got, err := io.ReadAll(st)
	if err != nil || len(got) != n {
		t.Fatalf("read %d, %v", len(got), err)
	}
	for i := range got {
		if got[i] != byte(i) {
			t.Fatalf("byte %d out of order", i)
		}
	}
}
