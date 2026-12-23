package snowlink

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"snowlink.local/core/frame"
	"snowlink.local/core/mux"
	"snowlink.local/core/pool"
)

const maxReplay = 64 << 10

// tcpConn is the net.Conn returned by DialTCP. Until the first response byte
// arrives it remembers what was written (≤ 64 KiB), so that if the carrier
// dies (black hole, stall) the stream can be reopened once on another carrier
// (spec §4.3 phase-one behaviour).
type tcpConn struct {
	c      *Client
	target string

	mu       sync.Mutex
	st       carrierStream
	owner    any
	rec      []byte
	recOK    bool
	gotData  bool
	reopened bool
	closed   bool
	wclosed  bool
	hedge    uint64
	hedging  chan struct{} // non-nil while a hedge attempt is being resolved
	htimer   *time.Timer
	rdl, wdl time.Time
}

func (t *tcpConn) cur() carrierStream {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.st
}

func (t *tcpConn) waitSynAck(dl time.Time) error {
	for {
		st := t.cur()
		err := st.WaitSynAck(dl)
		if err == nil {
			return nil
		}
		if t.waitHedge(st) {
			continue
		}
		if isCarrierFailure(err) && t.tryReopen(st) {
			continue
		}
		return err
	}
}

func isCarrierFailure(err error) bool {
	if err == nil || errors.Is(err, io.EOF) {
		return false
	}
	if _, ok := mux.IsReset(err); ok {
		return false
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return false
	}
	return true
}

func (t *tcpConn) tryReopen(failed carrierStream) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.st != failed {
		return true // someone else already reopened
	}
	if t.gotData || !t.recOK || t.reopened || t.closed {
		return false
	}
	t.reopened = true
	ctx, cancel := context.WithTimeout(t.c.ctx, 5*time.Second)
	defer cancel()
	st, owner, err := t.c.openStream(ctx, frame.KindTCP, t.target, t.owner, t.hedge)
	if err != nil {
		return false
	}
	if !t.rdl.IsZero() {
		st.SetReadDeadline(t.rdl)
	}
	if !t.wdl.IsZero() {
		st.SetWriteDeadline(t.wdl)
	}
	if len(t.rec) > 0 {
		if _, err := st.Write(t.rec); err != nil {
			st.Close()
			return false
		}
	}
	if t.wclosed {
		st.CloseWrite()
	}
	failed.Close()
	t.st, t.owner = st, owner
	t.c.logf(LogInfo, "stream to %s reopened on another carrier", t.target)
	return true
}

func (t *tcpConn) Read(b []byte) (int, error) {
	for {
		st := t.cur()
		n, err := st.Read(b)
		if n > 0 {
			t.c.down.Add(uint64(n))
			t.mu.Lock()
			if !t.gotData {
				t.gotData = true
				t.rec = nil
			}
			t.mu.Unlock()
			return n, nil
		}
		if err != nil {
			if t.waitHedge(st) {
				continue // the hedge switched streams (or is still deciding)
			}
			if isCarrierFailure(err) && t.tryReopen(st) {
				continue
			}
			t.mu.Lock()
			got := t.gotData
			t.mu.Unlock()
			return 0, mapErr(t.target, err, got)
		}
		return 0, nil
	}
}

func (t *tcpConn) Write(b []byte) (int, error) {
	t.mu.Lock()
	recorded := false
	if !t.gotData && t.recOK {
		if len(t.rec)+len(b) <= maxReplay {
			t.rec = append(t.rec, b...)
			recorded = true
		} else {
			t.recOK = false
			t.rec = nil
		}
	}
	st := t.st
	t.mu.Unlock()
	n, err := st.Write(b)
	if err != nil && recorded && t.waitHedge(st) {
		// the hedge moved us to another stream and replayed the recorded bytes
		t.c.up.Add(uint64(len(b)))
		return len(b), nil
	}
	if err != nil && recorded && isCarrierFailure(err) && t.tryReopen(st) {
		// the recorded bytes were replayed on the new stream
		t.c.up.Add(uint64(len(b)))
		return len(b), nil
	}
	t.c.up.Add(uint64(n))
	if err != nil {
		t.mu.Lock()
		got := t.gotData
		t.mu.Unlock()
		return n, mapErr(t.target, err, got)
	}
	return n, nil
}

// ReadFrom lets io.Copy(conn, src) avoid an extra buffer. Until the first
// response byte the data goes through Write, which records it for replay.
func (t *tcpConn) ReadFrom(r io.Reader) (int64, error) {
	var total int64
	bp := pool.Get()
	defer func() { pool.Put(bp) }()
	for {
		t.mu.Lock()
		direct := t.gotData || !t.recOK
		st := t.st
		t.mu.Unlock()
		if rf, ok := st.(io.ReaderFrom); ok && direct {
			n, err := rf.ReadFrom(countReader{r, t.c})
			return total + n, err
		}
		n, err := r.Read((*bp)[:16<<10])
		if n > 0 {
			k, werr := t.Write((*bp)[:n])
			total += int64(k)
			if werr != nil {
				return total, werr
			}
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// WriteTo lets io.Copy(dst, conn) avoid an extra copy once data flows.
func (t *tcpConn) WriteTo(w io.Writer) (int64, error) {
	var total int64
	// first bytes go through Read so the replay logic sees them
	bp := pool.Get()
	buf := (*bp)[:16<<10]
	for !t.hasData() {
		n, err := t.Read(buf)
		if n > 0 {
			k, werr := w.Write(buf[:n])
			total += int64(k)
			if werr != nil {
				pool.Put(bp)
				return total, werr
			}
		}
		if err != nil {
			pool.Put(bp)
			if err == io.EOF {
				return total, nil
			}
			return total, err
		}
	}
	pool.Put(bp)
	st := t.cur()
	if wt, ok := st.(io.WriterTo); ok {
		n, err := wt.WriteTo(countWriter{w, t.c})
		return total + n, err
	}
	n, err := io.Copy(w, readerOnly{t})
	return total + n, err
}

func (t *tcpConn) hasData() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.gotData
}

type readerOnly struct{ io.Reader }

// countReader counts uploaded bytes as they pass, so the rates in Stats move
// during a long upload and not only once it is over.
type countReader struct {
	r io.Reader
	c *Client
}

func (cr countReader) Read(b []byte) (int, error) {
	n, err := cr.r.Read(b)
	cr.c.up.Add(uint64(n))
	return n, err
}

type countWriter struct {
	w io.Writer
	c *Client
}

func (cw countWriter) Write(b []byte) (int, error) {
	n, err := cw.w.Write(b)
	cw.c.down.Add(uint64(n))
	return n, err
}

func (t *tcpConn) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	st := t.st
	if t.htimer != nil {
		t.htimer.Stop()
	}
	t.mu.Unlock()
	t.c.streams.Add(-1)
	return st.Close()
}

func (t *tcpConn) CloseWrite() error {
	t.mu.Lock()
	t.wclosed = true
	st := t.st
	t.mu.Unlock()
	return st.CloseWrite()
}
func (t *tcpConn) LocalAddr() net.Addr  { return t.cur().LocalAddr() }
func (t *tcpConn) RemoteAddr() net.Addr { return t.cur().RemoteAddr() }
func (t *tcpConn) SetDeadline(d time.Time) error {
	t.SetReadDeadline(d)
	return t.SetWriteDeadline(d)
}
func (t *tcpConn) SetReadDeadline(d time.Time) error {
	t.mu.Lock()
	t.rdl = d
	st := t.st
	t.mu.Unlock()
	return st.SetReadDeadline(d)
}
func (t *tcpConn) SetWriteDeadline(d time.Time) error {
	t.mu.Lock()
	t.wdl = d
	st := t.st
	t.mu.Unlock()
	return st.SetWriteDeadline(d)
}

// ---- hedged open ----
//
// If the server shows no sign of life for a new stream within
// max(2 x RTT, 300 ms) (typically because the packet carrying the SYN was
// lost and the connection is waiting for a retransmission), the same stream
// is opened again on another connection with the same hedge id and the
// recorded request bytes. The server serves a hedge id once and refuses the
// other copy with CodeDuplicate, so the target never sees the request twice.

const maxHedgeReplay = 16 << 10

func (t *tcpConn) armHedge() {
	if !t.c.cfg.Hedge || t.c.cfg.NoHedge {
		return
	}
	d := 300 * time.Millisecond
	if r := t.c.bestRTT(); 2*r > d {
		d = 2 * r
	}
	t.mu.Lock()
	t.htimer = time.AfterFunc(d, t.runHedge)
	t.mu.Unlock()
}

func (t *tcpConn) runHedge() {
	t.mu.Lock()
	a := t.st
	if t.closed || t.reopened || t.gotData || !t.recOK || len(t.rec) > maxHedgeReplay || a.Acked() {
		t.mu.Unlock()
		return
	}
	done := make(chan struct{})
	t.hedging = done
	replayed := len(t.rec)
	rec := append([]byte(nil), t.rec...)
	owner := t.owner
	t.mu.Unlock()
	finish := func() {
		t.mu.Lock()
		t.hedging = nil
		t.mu.Unlock()
		close(done)
	}
	ctx, cancel := context.WithTimeout(t.c.ctx, 5*time.Second)
	b, ownerB, err := t.c.openStream(ctx, frame.KindTCP, t.target, owner, t.hedge)
	cancel()
	if err != nil || ownerB == owner {
		if err == nil {
			b.Close()
		}
		finish()
		return
	}
	t.c.hedges.Add(1)
	if len(rec) > 0 {
		if _, err := b.Write(rec); err != nil {
			b.Close()
			finish()
			return
		}
	}
	ackA, ackB := make(chan error, 1), make(chan error, 1)
	deadline := time.Now().Add(20 * time.Second)
	go func() { ackA <- a.WaitSynAck(deadline) }()
	go func() { ackB <- b.WaitSynAck(deadline) }()
	isDup := func(err error) bool {
		r, ok := mux.IsReset(err)
		return ok && r.Code == frame.CodeDuplicate
	}
	var errA, errB error
	gotA, gotB := false, false
	for !(gotA && gotB) {
		select {
		case errA = <-ackA:
			gotA = true
			if errA == nil { // the original is being served; the copy is (or will be) refused
				b.Close()
				finish()
				return
			}
		case errB = <-ackB:
			gotB = true
			if errB == nil { // the copy won: switch to it
				for {
					t.mu.Lock()
					if t.closed || !t.recOK || t.gotData {
						t.mu.Unlock()
						b.Close()
						finish()
						return
					}
					if len(t.rec) > replayed {
						extra := append([]byte(nil), t.rec[replayed:]...)
						replayed = len(t.rec)
						t.mu.Unlock()
						if _, err := b.Write(extra); err != nil {
							b.Close()
							finish()
							return
						}
						continue
					}
					if !t.rdl.IsZero() {
						b.SetReadDeadline(t.rdl)
					}
					if !t.wdl.IsZero() {
						b.SetWriteDeadline(t.wdl)
					}
					if t.wclosed {
						b.CloseWrite()
					}
					t.st, t.owner = b, ownerB
					t.mu.Unlock()
					t.c.hedgeWins.Add(1)
					a.Close()
					finish()
					return
				}
			}
		}
	}
	// neither was acknowledged: keep whichever was not refused as duplicate
	if isDup(errA) && !isDup(errB) {
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			b.Close()
		} else {
			t.st, t.owner = b, ownerB
			t.mu.Unlock()
			a.Close()
		}
	} else {
		b.Close()
	}
	finish()
}

// waitHedge is called when an operation on st failed. It waits for a pending
// hedge decision and reports whether the caller should retry on t.st.
func (t *tcpConn) waitHedge(st carrierStream) bool {
	t.mu.Lock()
	ch := t.hedging
	t.mu.Unlock()
	if ch != nil {
		<-ch
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.st != st && !t.closed
}

// ---- UDP association ----

type udpConn struct {
	c    *Client
	st   carrierStream
	br   *bufio.Reader
	wmu  sync.Mutex
	rmu  sync.Mutex
	once sync.Once
	wbuf []byte
}

func newUDPConn(c *Client, st carrierStream) *udpConn {
	return &udpConn{
		c:    c,
		st:   st,
		br:   bufio.NewReaderSize(st, 2+65535), // holds any whole record, see ReadFrom
		wbuf: make([]byte, 0, 2048),
	}
}

func (u *udpConn) WriteTo(p []byte, target string) (int, error) {
	u.wmu.Lock()
	defer u.wmu.Unlock()
	b := append(u.wbuf[:0], 0, 0)
	b, err := frame.AppendAddr(b, target)
	if err != nil {
		return 0, err
	}
	if len(b)-2+len(p) > 65535 {
		return 0, errors.New("snowlink: datagram too large")
	}
	binary.BigEndian.PutUint16(b, uint16(len(b)-2+len(p)))
	b = append(b, p...)
	u.wbuf = b[:0]
	if _, err := u.st.Write(b); err != nil {
		return 0, err
	}
	u.c.up.Add(uint64(len(p)))
	return len(p), nil
}

func (u *udpConn) ReadFrom(p []byte) (int, string, error) {
	u.rmu.Lock()
	defer u.rmu.Unlock()
	// Take a record out of the buffer only once all of it is there: a read
	// deadline in the middle must leave the next call at a record boundary.
	h, err := u.br.Peek(2)
	if err != nil {
		return 0, "", err
	}
	l := int(binary.BigEndian.Uint16(h))
	rec, err := u.br.Peek(2 + l)
	if err != nil {
		return 0, "", err
	}
	defer u.br.Discard(2 + l)
	rec = rec[2:]
	from, k, err := frame.ParseAddr(rec)
	if err != nil {
		return 0, "", err
	}
	n := copy(p, rec[k:])
	u.c.down.Add(uint64(n))
	return n, from, nil
}

func (u *udpConn) SetReadDeadline(t time.Time) error { return u.st.SetReadDeadline(t) }

func (u *udpConn) Close() error {
	u.once.Do(func() { u.c.udps.Add(-1) })
	return u.st.Close()
}

// runSpeed sends the byte count and measures the download rate in bytes/s.
// speedSettle is how long a speed test runs before its rate is measured.
const speedSettle = time.Second

func runSpeed(ctx context.Context, st carrierStream, n int) (float64, error) {
	defer st.Close()
	if dl, ok := ctx.Deadline(); ok {
		st.SetDeadline(dl)
	}
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(n))
	if _, err := st.Write(h[:]); err != nil {
		return 0, err
	}
	buf := make([]byte, 32<<10)
	got := 0
	var first, mark time.Time
	markGot := 0
	for got < n {
		k, err := st.Read(buf)
		now := time.Now()
		if k > 0 && first.IsZero() {
			first = now
		}
		got += k
		if !first.IsZero() && mark.IsZero() && now.Sub(first) >= speedSettle {
			mark, markGot = now, got
		}
		if err != nil {
			break
		}
	}
	// Rate after the first second when the transfer lasted long enough: a
	// token-bucket policer lets its burst allowance through at full speed, so
	// the first second says little about the sustained rate (and both carriers
	// are past slow start by then).
	if !mark.IsZero() {
		if el := time.Since(mark).Seconds(); el >= 0.4 && got > markGot {
			return float64(got-markGot) / el, nil
		}
	}
	if first.IsZero() {
		return 0, errors.New("speed test: no data")
	}
	// A transfer cut short by the deadline still measured something: a slow
	// carrier must report a low rate, not "unknown" (an unknown TCP rate used
	// to let a policed UDP path win the comparison by default).
	el := time.Since(first).Seconds()
	if el <= 0 {
		el = 1e-3
	}
	return float64(got) / el, nil
}
