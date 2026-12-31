package mux

import (
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"sync"
	"time"

	"snowlink.local/core/frame"
	"snowlink.local/core/pool"
)

// ResetError is returned when the peer reset the stream.
type ResetError struct {
	Code byte
	Msg  string
}

func (e *ResetError) Error() string {
	if e.Msg != "" {
		return "mux: stream reset: " + e.Msg
	}
	return "mux: stream reset"
}

var errDeadline = os.ErrDeadlineExceeded

type chunk struct {
	buf *[]byte
	off int
	end int
}

// Stream is one logical bidirectional byte stream. It implements net.Conn.
type Stream struct {
	sess   *Session
	id     uint32
	kind   byte
	target string
	hedge  uint64

	mu sync.Mutex
	// receive side (ring buffer)
	rbuf      []chunk
	rhead     int
	rcount    int
	rlen      int
	rwin      uint32 // current window size
	rconsumed uint32 // consumed since last update
	repoch    time.Time
	rgranted  uint64 // total bytes the peer may send
	rtotal    uint64 // total bytes received
	remoteFin bool
	// send side
	credit     int64
	queued     int
	hiPrio     bool
	recentSent int
	recentAt   time.Time
	localFin   bool
	err        error // terminal error (reset/abort)
	rstSent    bool
	// optimistic open
	synPayload []byte
	synSent    bool
	synTimer   *time.Timer
	synAcked   bool
	synClosed  bool
	synCh      chan struct{}
	gotData    bool
	innerPads  int

	readCh  chan struct{}
	writeCh chan struct{}
	rdl     time.Time
	wdl     time.Time
	rtimer  *time.Timer
	wtimer  *time.Timer
}

func newStream(s *Session, id uint32) *Stream {
	now := time.Now()
	st := &Stream{
		sess:     s,
		id:       id,
		rwin:     s.cfg.InitialStreamWindow,
		repoch:   now,
		rgranted: uint64(s.cfg.InitialStreamWindow),
		credit:   int64(s.cfg.InitialStreamWindow),
		hiPrio:   true,
		recentAt: now,
		synCh:    make(chan struct{}),
		readCh:   make(chan struct{}, 1),
		writeCh:  make(chan struct{}, 1),
	}
	if s.cfg.InnerTLSPad {
		st.innerPads = 4
	}
	return st
}

// ID returns the stream id.
func (st *Stream) ID() uint32 { return st.id }

// Kind returns the stream kind from the SYN.
func (st *Stream) Kind() byte { return st.kind }

// Target returns the address from the SYN.
func (st *Stream) Target() string { return st.target }

// Session returns the owning session.
func (st *Stream) Session() *Session { return st.sess }

// Hedge returns the hedge id from the SYN (0 = none).
func (st *Stream) Hedge() uint64 { return st.hedge }

// Acked reports whether the peer has shown any sign of serving this stream
// (SYNACK, data, FIN) or the stream has failed.
func (st *Stream) Acked() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.synAcked || st.gotData || st.remoteFin || st.err != nil
}

// GotData reports whether any byte was received from the peer.
func (st *Stream) GotData() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.gotData
}

func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (st *Stream) notifyRead()  { notify(st.readCh) }
func (st *Stream) notifyWrite() { notify(st.writeCh) }

// ---- receive path ----

func (st *Stream) pushChunkLocked(c chunk) {
	if st.rcount == len(st.rbuf) {
		newCap := len(st.rbuf) * 2
		if newCap < 8 {
			newCap = 8
		}
		nb := make([]chunk, newCap)
		if st.rcount > 0 {
			tail := len(st.rbuf) - st.rhead
			if tail >= st.rcount {
				copy(nb, st.rbuf[st.rhead:st.rhead+st.rcount])
			} else {
				copy(nb, st.rbuf[st.rhead:])
				copy(nb[tail:], st.rbuf[:st.rcount-tail])
			}
		}
		st.rbuf = nb
		st.rhead = 0
	}
	idx := (st.rhead + st.rcount) % len(st.rbuf)
	st.rbuf[idx] = c
	st.rcount++
}

func (st *Stream) peekChunkLocked() *chunk {
	return &st.rbuf[st.rhead]
}

func (st *Stream) tailChunkLocked() *chunk {
	if st.rcount == 0 {
		return nil
	}
	return &st.rbuf[(st.rhead+st.rcount-1)%len(st.rbuf)]
}

func (st *Stream) popChunkLocked() chunk {
	c := st.rbuf[st.rhead]
	st.rbuf[st.rhead] = chunk{}
	st.rhead++
	if st.rhead == len(st.rbuf) {
		st.rhead = 0
	}
	st.rcount--
	if st.rcount == 0 {
		st.rhead = 0
	}
	return c
}

func (st *Stream) push(buf *[]byte, n int) error {
	st.mu.Lock()
	st.rtotal += uint64(n)
	if st.rtotal > st.rgranted {
		st.mu.Unlock()
		pool.Put(buf)
		return ErrFlowViolated
	}
	if st.err != nil || st.remoteFin {
		st.mu.Unlock()
		pool.Put(buf)
		st.sess.consumed(n)
		return nil
	}
	st.gotData = true
	// Small frames share a buffer: each one keeping its own 16 KiB made a slow
	// reader hold up to 16384 times the memory that windows and budget count.
	if t := st.tailChunkLocked(); t != nil && n <= pool.FrameSize-t.end {
		copy((*t.buf)[t.end:], (*buf)[:n])
		t.end += n
		pool.Put(buf)
	} else {
		st.pushChunkLocked(chunk{buf: buf, end: n})
	}
	st.rlen += n
	st.sess.cfg.Budget.add(n)
	st.mu.Unlock()
	st.notifyRead()
	return nil
}

// afterRead must be called with st.mu held; returns window increment to send (0 = none).
func (st *Stream) afterReadLocked(n int) uint32 {
	st.rconsumed += uint32(n)
	if st.remoteFin || st.err != nil || st.rconsumed < creditThreshold(st.rwin, st.sess.cfg.MaxStreamWindow) {
		return 0
	}
	inc := st.rconsumed
	now := time.Now()
	cfg := &st.sess.cfg
	// a quarter of the window consumed within one RTT: the window is what limits the sender
	if now.Sub(st.repoch) < st.sess.effRTT() && st.rwin < cfg.MaxStreamWindow {
		grow := st.rwin
		if st.rwin+grow > cfg.MaxStreamWindow {
			grow = cfg.MaxStreamWindow - st.rwin
		}
		if cfg.Budget.allow(int64(grow)) {
			st.rwin += grow
			inc += grow
			st.sess.growFor(st.rwin)
			if l := min(st.rwin, maxLearnedWindow); l > st.sess.learned.Load() {
				st.sess.learned.Store(l)
			}
		}
	}
	st.rconsumed = 0
	st.repoch = now
	st.rgranted += uint64(inc)
	return inc
}

// maxLearnedWindow caps the window a new stream may start with.
const maxLearnedWindow = 4 << 20

// boostLocked raises the receive window of a fresh stream to what earlier
// streams of this session needed (or the configured first window) and
// returns the extra credit to announce to the peer. st.mu must be held.
func (st *Stream) boostLocked() uint32 {
	cfg := &st.sess.cfg
	target := max(st.sess.learned.Load(), cfg.FirstStreamWindow)
	target = min(target, cfg.MaxStreamWindow)
	if target <= st.rwin || !cfg.Budget.allowSoft(int64(target-st.rwin)) {
		return 0
	}
	inc := target - st.rwin
	st.rwin = target
	st.rgranted += uint64(inc)
	st.sess.growFor(st.rwin)
	return inc
}

// putSYN writes the SYN frame, followed by the up-front window grant if any,
// and returns the number of bytes written. st.mu must be held.
func (st *Stream) putSYN(b []byte, syn []byte) int {
	frame.PutHeader(b, frame.SYN, st.id, len(syn))
	copy(b[frame.HeaderLen:], syn)
	n := frame.HeaderLen + len(syn)
	if inc := st.boostLocked(); inc > 0 {
		frame.PutHeader(b[n:], frame.Window, st.id, 4)
		binary.BigEndian.PutUint32(b[n+frame.HeaderLen:], inc)
		n += frame.HeaderLen + 4
	}
	return n
}

func (st *Stream) waitRead() error {
	st.mu.Lock()
	dl := st.rdl
	st.mu.Unlock()
	if !dl.IsZero() && !time.Now().Before(dl) {
		return errDeadline
	}
	select {
	case <-st.readCh:
		return nil
	case <-st.sess.closed:
		return nil
	}
}

// Read implements io.Reader.
func (st *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	st.flushSYN()
	for {
		st.mu.Lock()
		if st.rlen > 0 {
			n := 0
			for n < len(p) && st.rcount > 0 {
				c := st.peekChunkLocked()
				k := copy(p[n:], (*c.buf)[c.off:c.end])
				n += k
				c.off += k
				if c.off == c.end {
					pool.Put(c.buf)
					st.popChunkLocked()
				}
			}
			st.rlen -= n
			st.sess.cfg.Budget.add(-n)
			inc := st.afterReadLocked(n)
			st.mu.Unlock()
			st.sess.consumed(n)
			if inc > 0 {
				st.sess.windowUpdate(st.id, inc)
			}
			return n, nil
		}
		if st.err != nil {
			err := st.err
			st.mu.Unlock()
			return 0, err
		}
		if st.remoteFin {
			st.mu.Unlock()
			return 0, io.EOF
		}
		st.mu.Unlock()
		if err := st.waitRead(); err != nil {
			return 0, err
		}
		if st.sess.Err() != nil {
			st.abort(st.sess.Err())
		}
	}
}

// WriteTo implements io.WriterTo without an intermediate copy.
func (st *Stream) WriteTo(w io.Writer) (int64, error) {
	st.flushSYN()
	var total int64
	for {
		st.mu.Lock()
		if st.rcount > 0 {
			c := st.popChunkLocked()
			n := c.end - c.off
			st.rlen -= n
			st.mu.Unlock()
			k, err := w.Write((*c.buf)[c.off:c.end])
			pool.Put(c.buf)
			st.sess.cfg.Budget.add(-n)
			total += int64(k)
			if err != nil {
				st.sess.consumed(n)
				st.Close()
				return total, err
			}
			st.mu.Lock()
			inc := st.afterReadLocked(n)
			st.mu.Unlock()
			st.sess.consumed(n)
			if inc > 0 {
				st.sess.windowUpdate(st.id, inc)
			}
			continue
		}
		if st.err != nil {
			err := st.err
			st.mu.Unlock()
			return total, err
		}
		if st.remoteFin {
			st.mu.Unlock()
			return total, nil
		}
		st.mu.Unlock()
		if err := st.waitRead(); err != nil {
			return total, err
		}
		if st.sess.Err() != nil {
			st.abort(st.sess.Err())
		}
	}
}

// ---- send path ----

func (st *Stream) addCredit(n int64) {
	st.mu.Lock()
	st.credit += n
	st.mu.Unlock()
	st.notifyWrite()
}

func (st *Stream) dequeued(n int) {
	st.mu.Lock()
	st.queued -= n
	st.mu.Unlock()
	st.notifyWrite()
}

func (st *Stream) waitWrite() error {
	st.mu.Lock()
	dl := st.wdl
	st.mu.Unlock()
	if !dl.IsZero() && !time.Now().Before(dl) {
		return errDeadline
	}
	select {
	case <-st.writeCh:
		return nil
	case <-st.sess.closed:
		return st.sess.closeErr
	}
}

// reserve waits until up to max bytes may be sent; returns n>0 and whether
// the frame goes to the high-priority queue.
func (st *Stream) reserve(max int) (int, bool, error) {
	for {
		st.mu.Lock()
		if st.err != nil {
			err := st.err
			st.mu.Unlock()
			return 0, false, err
		}
		if st.localFin {
			st.mu.Unlock()
			return 0, false, io.ErrClosedPipe
		}
		if !st.wdl.IsZero() && !time.Now().Before(st.wdl) {
			st.mu.Unlock()
			return 0, false, errDeadline
		}
		if st.credit > 0 && st.queued < st.sess.cfg.StreamQueue {
			want := max
			if int64(want) > st.credit {
				want = int(st.credit)
			}
			n := st.sess.takeCredit(st, want)
			if n > 0 {
				st.credit -= int64(n)
				st.queued += n
				// priority may only change when nothing of ours is queued, to keep order
				now := time.Now()
				if now.Sub(st.recentAt) > time.Second {
					st.recentAt = now
					st.recentSent = 0
				}
				if st.queued == n {
					st.hiPrio = st.recentSent < 64<<10
				}
				st.recentSent += n
				hi := st.hiPrio
				st.mu.Unlock()
				return n, hi, nil
			}
		}
		st.mu.Unlock()
		if err := st.waitWrite(); err != nil {
			return 0, false, err
		}
	}
}

// unreserve gives back credit that was reserved but not used.
func (st *Stream) unreserve(n int) {
	if n <= 0 {
		return
	}
	st.mu.Lock()
	st.credit += int64(n)
	st.queued -= n
	st.mu.Unlock()
	st.sess.refundCredit(n)
}

const synReserve = 300

func (st *Stream) hasPendingSYN() bool {
	st.mu.Lock()
	p := !st.synSent && st.synPayload != nil
	st.mu.Unlock()
	return p
}

func (st *Stream) maxChunk(hasSyn bool) int {
	if hasSyn {
		return frame.MaxPayload - synReserve
	}
	return frame.MaxPayload
}

func (st *Stream) innerPadLocked(payload []byte) int {
	if st.innerPads <= 0 {
		return 0
	}
	st.innerPads--
	// only pad what looks like an inner TLS handshake record
	if len(payload) >= 3 && payload[0] == 0x16 && payload[1] == 0x03 && len(payload) < 1500 {
		return 64 + rand.IntN(512)
	}
	if len(payload) >= 3 && payload[0] == 0x17 && payload[1] == 0x03 && len(payload) < 1500 {
		return rand.IntN(256)
	}
	return 0
}

// Write implements io.Writer.
func (st *Stream) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		max := st.maxChunk(st.hasPendingSYN())
		if rem := len(p) - written; rem < max {
			max = rem
		}
		n, hi, err := st.reserve(max)
		if err != nil {
			return written, err
		}
		buf := pool.Get()
		st.mu.Lock()
		off := 0
		if !st.synSent && st.synPayload != nil {
			st.synSent = true
			if st.synTimer != nil {
				st.synTimer.Stop()
				st.synTimer = nil
			}
			off = st.putSYN(*buf, st.synPayload)
		}
		dataOff := off + frame.HeaderLen
		copy((*buf)[dataOff:], p[written:written+n])
		frame.PutHeader((*buf)[off:], frame.Data, st.id, n)
		pad := st.innerPadLocked((*buf)[dataOff : dataOff+n])
		st.sess.BytesOut.Add(uint64(n))
		// enqueue while holding st.mu so no concurrent CloseWrite/Write overtakes SYN or data
		err = st.sess.enqueue(wframe{buf: buf, off: 0, n: dataOff + n, s: st, data: n, pad: pad}, hi)
		st.mu.Unlock()
		if err != nil {
			return written, err
		}
		written += n
	}
	return written, nil
}

// ReadFrom implements io.ReaderFrom: data is read straight into frame buffers.
// Credit is reserved only after data arrived, and synSent is never claimed
// before r.Read returns (so server-speaks-first protocols never deadlock).
func (st *Stream) ReadFrom(r io.Reader) (int64, error) {
	var total int64
	for {
		pending := st.hasPendingSYN()
		readOff := frame.HeaderLen
		// Include the mux header in the 16 KiB TLS plaintext budget. Four
		// full frames then fit a batch without a short trailing TLS record.
		// Keep accepting the original MaxPayload from all peers.
		maxRead := frame.MaxPayload - frame.HeaderLen
		if pending {
			readOff = synReserve
			maxRead = frame.MaxPayload - synReserve
		}
		buf := pool.Get()
		k, rerr := r.Read((*buf)[readOff : readOff+maxRead])
		if k > 0 {
			if err := st.sendBuffered(buf, readOff, k); err != nil {
				return total, err
			}
			total += int64(k)
		} else {
			pool.Put(buf)
		}
		if rerr != nil {
			if rerr == io.EOF {
				return total, nil
			}
			return total, rerr
		}
	}
}

// sendBuffered sends k bytes already placed at buf[off:], splitting if credit is short.
func (st *Stream) sendBuffered(buf *[]byte, off, k int) error {
	for {
		n, hi, err := st.reserve(k)
		if err != nil {
			pool.Put(buf)
			return err
		}
		var nb *[]byte
		if n < k {
			// move the tail to a fresh buffer, send the head (which may carry the SYN)
			nb = pool.Get()
			copy((*nb)[frame.HeaderLen:], (*buf)[off+n:off+k])
		}
		st.mu.Lock()
		start := off - frame.HeaderLen
		if !st.synSent && st.synPayload != nil {
			st.synSent = true
			if st.synTimer != nil {
				st.synTimer.Stop()
				st.synTimer = nil
			}
			var synBuf [synReserve]byte
			synLen := st.putSYN(synBuf[:], st.synPayload)
			if start >= synLen {
				start -= synLen
				copy((*buf)[start:], synBuf[:synLen])
			} else {
				// fallback: enqueue SYN separately right before the data frame
				sb := pool.Get()
				copy(*sb, synBuf[:synLen])
				st.queued++
				if err := st.sess.enqueue(wframe{buf: sb, off: 0, n: synLen, s: st, data: 1}, hi); err != nil {
					st.mu.Unlock()
					pool.Put(buf)
					if nb != nil {
						pool.Put(nb)
					}
					return err
				}
			}
		}
		frame.PutHeader((*buf)[off-frame.HeaderLen:], frame.Data, st.id, n)
		pad := st.innerPadLocked((*buf)[off : off+n])
		st.sess.BytesOut.Add(uint64(n))
		err = st.sess.enqueue(wframe{buf: buf, off: start, n: off + n - start, s: st, data: n, pad: pad}, hi)
		st.mu.Unlock()
		if err != nil {
			if nb != nil {
				pool.Put(nb)
			}
			return err
		}
		if nb == nil {
			return nil
		}
		buf, off, k = nb, frame.HeaderLen, k-n
	}
}

// flushSYN sends a pending SYN on its own.
func (st *Stream) flushSYN() {
	st.mu.Lock()
	if st.synSent || st.synPayload == nil {
		st.mu.Unlock()
		return
	}
	st.synSent = true
	syn := st.synPayload
	if st.synTimer != nil {
		st.synTimer.Stop()
	}
	st.queued++ // keep ordering with later data frames in the same queue
	hi := st.hiPrio
	buf := pool.Get()
	n := st.putSYN(*buf, syn)
	// enqueue while holding st.mu so no data frame can overtake the SYN
	st.sess.enqueue(wframe{buf: buf, n: n, s: st, data: 1}, hi)
	st.mu.Unlock()
}

// WaitSynAck blocks until the peer confirmed the target connection.
func (st *Stream) WaitSynAck(deadline time.Time) error {
	st.flushSYN()
	var tc <-chan time.Time
	if !deadline.IsZero() {
		t := time.NewTimer(time.Until(deadline))
		defer t.Stop()
		tc = t.C
	}
	select {
	case <-st.synCh:
		st.mu.Lock()
		defer st.mu.Unlock()
		if !st.synAcked && st.err != nil {
			return st.err
		}
		return nil
	case <-tc:
		return errDeadline
	case <-st.sess.closed:
		return st.sess.closeErr
	}
}

// SynAck tells the opener that the target is connected (server side).
func (st *Stream) SynAck() { st.sess.control(frame.SYNACK, st.id, nil) }

func (st *Stream) closeSynChLocked() {
	if !st.synClosed {
		st.synClosed = true
		close(st.synCh)
	}
}

func (st *Stream) gotSynAck() {
	st.mu.Lock()
	st.synAcked = true
	st.closeSynChLocked()
	st.mu.Unlock()
}

// CloseWrite half-closes the stream (sends FIN after queued data).
func (st *Stream) CloseWrite() error {
	st.flushSYN()
	st.mu.Lock()
	if st.localFin || st.err != nil {
		st.mu.Unlock()
		return nil
	}
	st.localFin = true
	done := st.remoteFin
	hi := st.hiPrio
	st.queued++
	b := make([]byte, frame.HeaderLen)
	frame.PutHeader(b, frame.FIN, st.id, 0)
	st.sess.enqueue(wframe{sm: b, n: len(b), s: st, data: 1}, hi)
	st.mu.Unlock()
	if done {
		st.sess.remove(st.id)
	}
	return nil
}

// Close closes both directions. If the peer has not finished sending, the
// stream is reset so the peer stops.
func (st *Stream) Close() error {
	st.mu.Lock()
	remoteDone := st.remoteFin
	st.mu.Unlock()
	if remoteDone {
		st.CloseWrite()
		st.drop(io.ErrClosedPipe)
		return nil
	}
	return st.Reset(frame.CodeCancel, "")
}

// Reset aborts the stream with a code.
func (st *Stream) Reset(code byte, msg string) error {
	st.mu.Lock()
	if st.rstSent {
		st.mu.Unlock()
		return nil
	}
	st.rstSent = true
	alreadyErr := st.err != nil
	if st.synPayload != nil && !st.synSent {
		// peer never heard of this stream
		st.synSent = true
		if st.synTimer != nil {
			st.synTimer.Stop()
		}
		st.mu.Unlock()
		st.drop(io.ErrClosedPipe)
		st.sess.remove(st.id)
		return nil
	}
	st.mu.Unlock()
	if !alreadyErr {
		if len(msg) > 200 {
			msg = msg[:200]
		}
		st.sess.control(frame.RST, st.id, append([]byte{code}, msg...))
	}
	st.drop(io.ErrClosedPipe)
	st.sess.remove(st.id)
	return nil
}

// drop sets a terminal error and releases buffered data and active timers.
func (st *Stream) drop(err error) {
	st.mu.Lock()
	if st.err == nil {
		st.err = err
	}
	var bufs []chunk
	if st.rcount > 0 {
		bufs = make([]chunk, 0, st.rcount)
		for st.rcount > 0 {
			bufs = append(bufs, st.popChunkLocked())
		}
	}
	st.rbuf = nil
	n := st.rlen
	st.rlen = 0
	if st.synTimer != nil {
		st.synTimer.Stop()
		st.synTimer = nil
	}
	if st.rtimer != nil {
		st.rtimer.Stop()
		st.rtimer = nil
	}
	if st.wtimer != nil {
		st.wtimer.Stop()
		st.wtimer = nil
	}
	st.closeSynChLocked()
	st.mu.Unlock()
	for _, c := range bufs {
		pool.Put(c.buf)
	}
	if n > 0 {
		st.sess.cfg.Budget.add(-n)
		st.sess.consumed(n)
	}
	st.notifyRead()
	st.notifyWrite()
}

func (st *Stream) abort(err error) { st.drop(err) }

func (st *Stream) remoteFIN() {
	st.mu.Lock()
	st.remoteFin = true
	done := st.localFin
	st.mu.Unlock()
	st.notifyRead()
	if done {
		st.sess.remove(st.id)
	}
}

func (st *Stream) remoteRST(code byte, msg string) {
	st.mu.Lock()
	st.rstSent = true // never answer a reset with a reset
	st.mu.Unlock()
	st.drop(&ResetError{Code: code, Msg: msg})
	st.sess.remove(st.id)
}

// ---- net.Conn ----

type streamAddr struct{ s string }

func (a streamAddr) Network() string { return "snowlink" }
func (a streamAddr) String() string  { return a.s }

func (st *Stream) LocalAddr() net.Addr  { return st.sess.conn.LocalAddr() }
func (st *Stream) RemoteAddr() net.Addr { return streamAddr{st.target} }

func (st *Stream) SetDeadline(t time.Time) error {
	st.SetReadDeadline(t)
	return st.SetWriteDeadline(t)
}

func (st *Stream) SetReadDeadline(t time.Time) error {
	st.mu.Lock()
	st.rdl = t
	if st.rtimer != nil {
		st.rtimer.Stop()
		st.rtimer = nil
	}
	if !t.IsZero() {
		st.rtimer = time.AfterFunc(time.Until(t), st.notifyRead)
	}
	st.mu.Unlock()
	st.notifyRead()
	return nil
}

func (st *Stream) SetWriteDeadline(t time.Time) error {
	st.mu.Lock()
	st.wdl = t
	if st.wtimer != nil {
		st.wtimer.Stop()
		st.wtimer = nil
	}
	if !t.IsZero() {
		st.wtimer = time.AfterFunc(time.Until(t), st.notifyWrite)
	}
	st.mu.Unlock()
	st.notifyWrite()
	return nil
}

// IsReset reports whether err is a stream reset.
func IsReset(err error) (*ResetError, bool) {
	var r *ResetError
	ok := errors.As(err, &r)
	return r, ok
}
