package mux

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"snowlink.local/core/frame"
)

// Deterministic flow-control model: 1 Gbit/s, an ACK loop of 220 ms, no
// network loss or CPU cost. Only credit returned a full RTT ago is usable.
func TestLongRTTCredit(t *testing.T) {
	const window, rttMS, perMS = 32 << 20, 220, 125000
	s := &Session{cfg: Config{InitialStreamWindow: window, MaxStreamWindow: window}}
	st := newStream(s, 1)
	var pending [rttMS]int
	credit := window
	for ms := 0; ms < 30000; ms++ {
		slot := ms % rttMS
		credit += pending[slot]
		if credit < perMS {
			t.Fatalf("sender ran out of credit at %d ms (%d bytes left)", ms, credit)
		}
		credit -= perMS
		pending[slot] = int(st.afterReadLocked(perMS))
	}
	if st.rwin != window || st.rgranted+uint64(st.rconsumed) != window+30000*perMS {
		t.Fatalf("credit accounting drifted: window=%d granted=%d consumed=%d", st.rwin, st.rgranted, st.rconsumed)
	}
}

func TestBulkReadFromBoundaries(t *testing.T) {
	c, s := pair(t, Config{}, Config{})
	defer c.Close()
	defer s.Close()
	st, err := c.Open(frame.KindTCP, "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	want := make([]byte, 3<<20+frame.MaxPayload+1)
	rand.Read(want)
	done := make(chan error, 1)
	go func() {
		peer, err := s.Accept()
		if err == nil {
			_, err = peer.ReadFrom(bytes.NewReader(want))
			if err == nil {
				err = peer.CloseWrite()
			}
		}
		done <- err
	}()
	st.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAll(st)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("received %d bytes, want %d: %v", len(got), len(want), err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Count writes below TLS, including partial records at the end of a batch.
type countedConn struct {
	net.Conn
	writes atomic.Int64
}

func (c *countedConn) Write(p []byte) (int, error) {
	c.writes.Add(1)
	return c.Conn.Write(p)
}

type bulkSource struct{}

func (bulkSource) Read(b []byte) (int, error) {
	clear(b)
	return len(b), nil
}

// Exercise the download path, including TLS and receiver backpressure. Stop
// the clock only after the receiver has drained the last byte.
func BenchmarkTLSDownload(b *testing.B) {
	ts := httptest.NewTLSServer(nil)
	defer ts.Close()
	roots := x509.NewCertPool()
	roots.AddCert(ts.Certificate())
	a, z := tcpPair(b)
	raw := &countedConn{Conn: z}
	c := NewSession(tls.Client(a, &tls.Config{RootCAs: roots, ServerName: "127.0.0.1"}),
		Config{Client: true, FirstStreamWindow: 2 << 20, FirstSessionWindow: 4 << 20,
			MaxStreamWindow: 32 << 20, MaxSessionWindow: 64 << 20})
	s := NewSession(tls.Server(raw, ts.TLS.Clone()), Config{Hello: true})
	defer c.Close()
	defer s.Close()
	rx, err := c.Open(1, "example.com:443")
	if err != nil {
		b.Fatal(err)
	}
	rx.flushSYN()
	tx, err := s.Accept()
	if err != nil {
		b.Fatal(err)
	}
	const block = 1 << 20
	want := int64(b.N) * block
	done := make(chan error, 1)
	go func() {
		n, err := rx.WriteTo(io.Discard)
		if n != want && err == nil {
			err = io.ErrUnexpectedEOF
		}
		done <- err
	}()
	raw.writes.Store(0)
	b.SetBytes(block)
	b.ResetTimer()
	start := time.Now()
	var peak, tail float64
	var last uint64
	for i := 0; i < b.N; i++ {
		if n, err := tx.ReadFrom(io.LimitReader(bulkSource{}, block)); err != nil || n != block {
			b.Fatalf("sent %d: %v", n, err)
		}
		if elapsed := time.Since(start); elapsed >= time.Second {
			got := c.BytesIn.Load()
			tail = float64(got-last) / elapsed.Seconds() / 1e6
			peak = max(peak, tail)
			last, start = got, time.Now()
		}
	}
	tx.CloseWrite()
	if err := <-done; err != nil {
		b.Fatal(err)
	}
	b.StopTimer()
	b.ReportMetric(float64(raw.writes.Load())/float64(b.N), "writes/MiB")
	if peak > 0 {
		b.ReportMetric(peak, "peak-MB/s")
		b.ReportMetric(tail, "last-MB/s")
	}
}
