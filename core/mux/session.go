// Package mux multiplexes many proxy streams over one reliable connection
// (normally a TLS 1.3 connection).
//
// Design (protocol-spec v0.3 §4, fixes for AnyTLS C1–C4):
//   - one writer goroutine per session; frames from many streams are batched
//     into large writes (C1, C2, C6);
//   - the reader never blocks on a single slow stream: every stream has a credit
//     based receive window, so received data always fits in its buffer (C3, C4);
//   - windows start at 256 KiB and auto-tune up to 16 MiB per stream and
//     32 MiB per session (always room for a second stream next to a paused
//     one), bounded by a process-wide memory budget (spec X1);
//   - streams that sent < 64 KiB in the last second are written before bulk.
package mux

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"snowlink.local/core/frame"
	"snowlink.local/core/pool"
)

var (
	ErrClosed  = errors.New("mux: session closed")
	ErrStalled = errors.New("mux: session stalled")
	// ErrRejected: the first bytes from the peer were not a frame. On a client
	// this means the server did not accept the key and answered as a web site.
	ErrRejected        = errors.New("mux: peer does not speak the protocol (authentication rejected)")
	ErrTooMany         = errors.New("mux: too many streams")
	ErrFlowViolated    = errors.New("mux: peer exceeded flow-control window")
	ErrControlOverflow = errors.New("mux: control write queue overflow")
)

// Budget bounds the receive memory of all sessions of a process: once the
// data received but not yet read by the applications reaches Limit, receive
// windows stop growing.
//
// Only buffered data is counted, not the windows granted. A granted window
// cannot be taken back, so when grants were charged, idle keep-alive streams
// held on to what they had once needed. A client that had been running for a
// while had nothing left, and new downloads stayed at the 256 KiB initial
// window (about 15 Mbit/s each at 130 ms).
type Budget struct {
	Limit int64
	used  atomic.Int64
}

func (b *Budget) add(n int) {
	if b != nil {
		b.used.Add(int64(n))
	}
}

// allow reports whether a window may grow by n bytes.
func (b *Budget) allow(n int64) bool {
	return b == nil || b.used.Load()+n <= b.Limit
}

// allowSoft is allow, but refuses once half of the budget is in use, so that
// speculative grants never starve windows that are actually being filled.
func (b *Budget) allowSoft(n int64) bool {
	return b == nil || b.used.Load()+n <= b.Limit/2
}

// Used reports the bytes received but not yet read by the applications.
func (b *Budget) Used() int64 { return b.used.Load() }

// Config of a session. Zero values get defaults.
type Config struct {
	Client               bool
	InitialStreamWindow  uint32 // 256 KiB
	MaxStreamWindow      uint32 // 16 MiB
	InitialSessionWindow uint32 // 1 MiB
	MaxSessionWindow     uint32 // 32 MiB; twice MaxStreamWindow, see growFor
	MaxStreams           int    // concurrent streams accepted from the peer, default 256
	Budget               *Budget
	Padding              bool          // pad the first 8 writes (handshake phase)
	InnerTLSPad          bool          // pad frames that carry an inner TLS handshake
	KeepaliveMin         time.Duration // 5 s
	KeepaliveMax         time.Duration // 15 s
	StallTimeout         time.Duration // 3 s: session dead if nothing received this long after sending
	StreamQueue          int           // max bytes queued per stream in user space, default 128 KiB
	MaxControlQueue      int           // max bytes queued in high-priority control queue, default 4 MiB
	IdleTimeout          time.Duration // close when nothing was received for this long; 0 = never
	NoKeepalive          bool          // never send periodic pings (the peer does)
	Hello                bool          // send a Settings frame at once (server: confirms authentication)
	PadTargets           [][2]int      // optional custom handshake padding targets (overrides default)
	// FirstStreamWindow / FirstSessionWindow: receive windows granted up front
	// (as an immediate window update, so the wire constants stay the same).
	// A new stream otherwise needs one round trip per doubling, which at
	// 133 ms costs ~3 RTT for a 2 MB object. 0 = protocol default.
	FirstStreamWindow  uint32
	FirstSessionWindow uint32
}

// Both ends must agree on initial windows; they are protocol constants.
const (
	DefaultStreamWindow  = 256 << 10
	DefaultSessionWindow = 1 << 20
)

func (c *Config) defaults() {
	if c.InitialStreamWindow == 0 {
		c.InitialStreamWindow = DefaultStreamWindow
	}
	if c.MaxStreamWindow == 0 {
		c.MaxStreamWindow = 16 << 20
	}
	if c.InitialSessionWindow == 0 {
		c.InitialSessionWindow = DefaultSessionWindow
	}
	if c.MaxSessionWindow == 0 {
		c.MaxSessionWindow = 32 << 20
	}
	if c.MaxStreams == 0 {
		c.MaxStreams = 256
	}
	if c.KeepaliveMin == 0 {
		c.KeepaliveMin = 5 * time.Second
	}
	if c.KeepaliveMax <= c.KeepaliveMin {
		c.KeepaliveMax = c.KeepaliveMin + 10*time.Second
	}
	if c.StallTimeout == 0 {
		c.StallTimeout = 3 * time.Second
	}
	if c.StreamQueue == 0 {
		c.StreamQueue = 128 << 10
	}
	if c.MaxControlQueue == 0 {
		c.MaxControlQueue = 4 << 20
	}
}

type wframe struct {
	buf  *[]byte // pooled, or nil when small is used
	sm   []byte
	off  int
	n    int
	s    *Stream // non-nil for stream-ordered frames that count against queue
	data int     // data bytes (for queue accounting)
	pad  int     // append a PAD frame of this payload length
}

func (f *wframe) bytes() []byte {
	if f.buf != nil {
		return (*f.buf)[f.off : f.off+f.n]
	}
	return f.sm
}

// Session is one multiplexed connection.
type Session struct {
	conn  net.Conn
	cfg   Config
	start time.Time

	mu       sync.Mutex
	streams  map[uint32]*Stream
	nextID   uint32
	credit   int64 // session send credit
	waiters  map[*Stream]struct{}
	draining bool

	// session receive window (consumption by application)
	rwin      uint32
	learned   atomic.Uint32 // largest stream receive window that was actually needed (capped)
	rconsumed uint32
	repoch    time.Time

	wmu        sync.Mutex
	hi, lo     []wframe
	hiBytes    int
	padTargets [][2]int
	wake       chan struct{}
	flushes    int

	peerVersion    atomic.Uint32
	peerMaxStreams atomic.Uint32

	accept    chan *Stream
	closed    chan struct{}
	confirmed chan struct{}
	closeErr  error
	once      sync.Once

	srtt, minrtt     atomic.Int64 // ns
	lastRecv         atomic.Int64 // ns since start
	firstSendPending atomic.Int64 // ns since start of first send after last recv, 0 = none
	lastSend         atomic.Int64

	BytesIn, BytesOut atomic.Uint64 // payload bytes
	active            atomic.Int32
}

// NewSession starts a session over conn.
func NewSession(conn net.Conn, cfg Config) *Session {
	cfg.defaults()
	s := &Session{
		conn:      conn,
		cfg:       cfg,
		start:     time.Now(),
		streams:   map[uint32]*Stream{},
		credit:    int64(cfg.InitialSessionWindow),
		waiters:   map[*Stream]struct{}{},
		rwin:      cfg.InitialSessionWindow,
		repoch:    time.Now(),
		wake:      make(chan struct{}, 1),
		accept:    make(chan *Stream, 64),
		closed:    make(chan struct{}),
		confirmed: make(chan struct{}),
	}
	if len(cfg.PadTargets) > 0 {
		s.padTargets = append([][2]int(nil), cfg.PadTargets...)
	} else {
		s.padTargets = padTargets[:]
	}
	if cfg.Client {
		s.nextID = 1
	} else {
		s.nextID = 2
	}
	// The session window does not depend on the budget: it is only refilled by
	// data the applications have read, so it bounds what one session can buffer.
	if fw := cfg.FirstSessionWindow; fw > s.rwin && fw <= cfg.MaxSessionWindow {
		inc := fw - s.rwin
		s.rwin = fw
		defer s.windowUpdate(0, inc)
	}
	if cfg.Hello {
		defer s.sendSettings()
	}
	go s.readLoop()
	go s.writeLoop()
	go s.keepalive()
	s.ping()
	return s
}

func (s *Session) now() int64 { return int64(time.Since(s.start)) + 1 }

// RTT returns the smoothed RTT (0 if unknown).
func (s *Session) RTT() time.Duration { return time.Duration(s.srtt.Load()) }

// MinRTT returns the minimum observed RTT.
func (s *Session) MinRTT() time.Duration { return time.Duration(s.minrtt.Load()) }

// NumStreams returns the number of open streams.
func (s *Session) NumStreams() int { return int(s.active.Load()) }

// Closed is closed when the session ends.
func (s *Session) Closed() <-chan struct{} { return s.closed }

// Confirmed is closed when the first valid frame from the peer arrived.
func (s *Session) Confirmed() <-chan struct{} { return s.confirmed }

// Err returns why the session closed.
func (s *Session) Err() error {
	select {
	case <-s.closed:
		return s.closeErr
	default:
		return nil
	}
}

// QueuedBytes reports bytes waiting in the user-space write queue.
func (s *Session) QueuedBytes() int {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	n := 0
	for i := range s.lo {
		n += s.lo[i].n
	}
	return n
}

// Drain stops new streams from being opened locally.
func (s *Session) Drain() {
	s.mu.Lock()
	s.draining = true
	s.mu.Unlock()
}

// Draining reports whether Drain was called.
func (s *Session) Draining() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.draining
}

// Close tears the session down.
func (s *Session) Close() error {
	s.closeWith(ErrClosed)
	return nil
}

func (s *Session) closeWith(err error) {
	s.once.Do(func() {
		s.closeErr = err
		close(s.closed)
		s.conn.Close()
		s.mu.Lock()
		sts := make([]*Stream, 0, len(s.streams))
		for _, st := range s.streams {
			sts = append(sts, st)
		}
		s.streams = map[uint32]*Stream{}
		s.mu.Unlock()
		for _, st := range sts {
			st.abort(err)
		}
		s.wmu.Lock()
		for _, q := range [][]wframe{s.hi, s.lo} {
			for i := range q {
				if q[i].buf != nil {
					pool.Put(q[i].buf)
				}
			}
		}
		s.hi, s.lo = nil, nil
		s.hiBytes = 0
		s.wmu.Unlock()
	})
}

// Open creates a new outgoing stream. The SYN is sent together with the
// first Write (optimistic open), on first Read, or after 2 ms, whichever first.
func (s *Session) Open(kind byte, addr string) (*Stream, error) {
	return s.OpenHedged(kind, addr, 0)
}

// OpenHedged is Open with a hedge id (0 = none). The server serves each
// non-zero id at most once per user, so the same request may be sent on two
// connections without the target ever seeing it twice.
func (s *Session) OpenHedged(kind byte, addr string, hedge uint64) (*Stream, error) {
	syn := make([]byte, 1, 1+2+255+2+8)
	syn[0] = kind
	syn, err := frame.AppendAddr(syn, addr)
	if err != nil {
		return nil, err
	}
	if hedge != 0 {
		syn = binary.BigEndian.AppendUint64(syn, hedge)
	}
	s.mu.Lock()
	if s.draining {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	select {
	case <-s.closed:
		s.mu.Unlock()
		return nil, ErrClosed
	default:
	}
	id := s.nextID
	s.nextID += 2
	st := newStream(s, id)
	st.synPayload = syn
	st.kind = kind
	st.target = addr
	s.streams[id] = st
	s.mu.Unlock()
	s.active.Add(1)
	st.mu.Lock()
	st.synTimer = time.AfterFunc(2*time.Millisecond, st.flushSYN)
	st.mu.Unlock()
	return st, nil
}

// Accept waits for a stream opened by the peer.
func (s *Session) Accept() (*Stream, error) {
	select {
	case st, ok := <-s.accept:
		if !ok {
			return nil, s.closeErr
		}
		return st, nil
	case <-s.closed:
		return nil, s.closeErr
	}
}

func (s *Session) remove(id uint32) {
	s.mu.Lock()
	st, ok := s.streams[id]
	if ok {
		delete(s.streams, id)
		delete(s.waiters, st)
	}
	s.mu.Unlock()
	if ok {
		s.active.Add(-1)
	}
}

// ---- writing ----

func (s *Session) enqueue(f wframe, hi bool) error {
	s.wmu.Lock()
	select {
	case <-s.closed:
		s.wmu.Unlock()
		if f.buf != nil {
			pool.Put(f.buf)
		}
		return s.closeErr
	default:
	}
	if hi {
		if f.s == nil && s.hiBytes+f.n > s.cfg.MaxControlQueue {
			s.wmu.Unlock()
			if f.buf != nil {
				pool.Put(f.buf)
			}
			go s.closeWith(ErrControlOverflow)
			return ErrControlOverflow
		}
		s.hi = append(s.hi, f)
		if f.s == nil {
			s.hiBytes += f.n
		}
	} else {
		s.lo = append(s.lo, f)
	}
	s.wmu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return nil
}

func (s *Session) control(t frame.Type, sid uint32, payload []byte) {
	b := make([]byte, frame.HeaderLen+len(payload))
	frame.PutHeader(b, t, sid, len(payload))
	copy(b[frame.HeaderLen:], payload)
	s.enqueue(wframe{sm: b, n: len(b)}, true)
}

func (s *Session) windowUpdate(sid uint32, inc uint32) {
	var p [4]byte
	binary.BigEndian.PutUint32(p[:], inc)
	s.control(frame.Window, sid, p[:])
}

func (s *Session) ping() {
	var p [8]byte
	binary.BigEndian.PutUint64(p[:], uint64(s.now()))
	s.control(frame.Ping, 0, p[:])
}

func (s *Session) sendSettings() {
	var p []byte
	p = frame.AppendSetting(p, frame.SettingVersion, []byte{0, 1})
	var ms [4]byte
	binary.BigEndian.PutUint32(ms[:], uint32(s.cfg.MaxStreams))
	p = frame.AppendSetting(p, frame.SettingMaxStreams, ms[:])
	if len(s.cfg.PadTargets) > 0 {
		var pt []byte
		for _, r := range s.cfg.PadTargets {
			if r[0] < 0 || r[1] < r[0] || r[1] > 1400 {
				continue
			}
			pt = binary.BigEndian.AppendUint16(pt, uint16(r[0]))
			pt = binary.BigEndian.AppendUint16(pt, uint16(r[1]))
		}
		if len(pt) > 0 {
			p = frame.AppendSetting(p, frame.SettingPadScheme, pt)
		}
	}
	s.control(frame.Settings, 0, p)
}

// handshake-phase padding targets (bytes per write), loosely following AnyTLS' default scheme.
var padTargets = [8][2]int{{100, 400}, {400, 500}, {500, 1000}, {500, 1000}, {500, 1000}, {300, 1200}, {300, 1200}, {300, 1200}}

const maxBatch = 64 << 10

func (s *Session) writeLoop() {
	wbuf := make([]byte, 0, maxBatch+2*pool.FrameSize)
	batch := make([]wframe, 0, 64)
	for {
		select {
		case <-s.wake:
		case <-s.closed:
			return
		}
		for {
			batch = batch[:0]
			size := 0
			s.wmu.Lock()
			take := func(q *[]wframe, isHi bool) {
				i := 0
				for ; i < len(*q) && (size == 0 || size+(*q)[i].n <= maxBatch); i++ {
					size += (*q)[i].n
					if isHi && (*q)[i].s == nil {
						s.hiBytes -= (*q)[i].n
					}
					batch = append(batch, (*q)[i])
				}
				rest := copy(*q, (*q)[i:])
				for j := rest; j < len(*q); j++ {
					(*q)[j] = wframe{}
				}
				*q = (*q)[:rest]
			}
			take(&s.hi, true)
			if size < maxBatch {
				take(&s.lo, false)
			}
			pts := s.padTargets
			s.wmu.Unlock()
			if len(batch) == 0 {
				break
			}
			padTarget := 0
			if s.cfg.Padding && s.flushes < len(pts) {
				r := pts[s.flushes]
				padTarget = r[0] + rand.IntN(r[1]-r[0]+1)
			}
			s.flushes++
			needPad := padTarget > size
			for i := range batch {
				if batch[i].pad > 0 {
					needPad = true
				}
			}
			var out []byte
			if len(batch) == 1 && !needPad {
				out = batch[0].bytes()
			} else {
				wbuf = wbuf[:0]
				for i := range batch {
					wbuf = append(wbuf, batch[i].bytes()...)
					if p := batch[i].pad; p > 0 {
						wbuf = appendPad(wbuf, p)
					}
				}
				if padTarget > len(wbuf)+frame.HeaderLen {
					wbuf = appendPad(wbuf, padTarget-len(wbuf)-frame.HeaderLen)
				}
				out = wbuf
			}
			now := s.now()
			s.firstSendPending.CompareAndSwap(0, now)
			s.lastSend.Store(now)
			_, err := s.conn.Write(out)
			for i := range batch {
				f := &batch[i]
				if f.buf != nil {
					pool.Put(f.buf)
				}
				if f.s != nil {
					f.s.dequeued(f.data)
				}
				*f = wframe{}
			}
			if err != nil {
				s.closeWith(err)
				return
			}
		}
	}
}

func appendPad(b []byte, n int) []byte {
	if n > 1400 {
		n = 1400
	}
	var h [frame.HeaderLen]byte
	frame.PutHeader(h[:], frame.Pad, 0, n)
	b = append(b, h[:]...)
	for i := 0; i < n; i++ {
		b = append(b, 0)
	}
	return b
}

// ---- reading ----

func (s *Session) readLoop() {
	br := bufio.NewReaderSize(s.conn, 32<<10)
	var hdr [frame.HeaderLen]byte
	var small [512]byte
	first := false
	for {
		h, err := frame.ReadHeader(br, hdr[:])
		if err != nil {
			if !first && s.cfg.Client && errors.Is(err, frame.ErrBadFrame) {
				err = ErrRejected
			}
			s.closeWith(errOr(err))
			return
		}
		if !first {
			first = true
			close(s.confirmed)
		}
		s.lastRecv.Store(s.now())
		s.firstSendPending.Store(0)
		switch h.Type {
		case frame.Data:
			if h.Length == 0 {
				continue
			}
			buf := pool.Get()
			if _, err := io.ReadFull(br, (*buf)[:h.Length]); err != nil {
				pool.Put(buf)
				s.closeWith(errOr(err))
				return
			}
			s.BytesIn.Add(uint64(h.Length))
			s.mu.Lock()
			st := s.streams[h.Stream]
			s.mu.Unlock()
			if st == nil {
				pool.Put(buf)
				s.consumed(int(h.Length))
				continue
			}
			if err := st.push(buf, int(h.Length)); err != nil {
				s.closeWith(err)
				return
			}
		default:
			if !validControlLen(h.Type, h.Length) {
				s.closeWith(frame.ErrBadFrame)
				return
			}
			var p []byte
			if int(h.Length) <= len(small) {
				p = small[:h.Length]
			} else {
				p = make([]byte, h.Length)
			}
			if _, err := io.ReadFull(br, p); err != nil {
				s.closeWith(errOr(err))
				return
			}
			if err := s.handleControl(h, p); err != nil {
				s.closeWith(err)
				return
			}
		}
	}
}

func errOr(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return ErrClosed
	}
	return err
}

func validControlLen(t frame.Type, n uint16) bool {
	switch t {
	case frame.FIN, frame.SYNACK:
		return n == 0
	case frame.Window:
		return n == 4
	case frame.Ping, frame.Pong:
		return n <= 64
	case frame.SYN, frame.RST:
		return n <= 512
	case frame.Pad, frame.Settings:
		return n <= 4096
	default:
		return false
	}
}

func (s *Session) handleControl(h frame.Header, p []byte) error {
	switch h.Type {
	case frame.SYN:
		if h.Stream == 0 || len(p) < 2 {
			return frame.ErrBadFrame
		}
		addr, an, err := frame.ParseAddr(p[1:])
		if err != nil {
			return err
		}
		var hedge uint64
		if len(p) >= 1+an+8 {
			hedge = binary.BigEndian.Uint64(p[1+an:])
		}
		s.mu.Lock()
		if _, dup := s.streams[h.Stream]; dup || len(s.streams) >= s.cfg.MaxStreams {
			s.mu.Unlock()
			s.control(frame.RST, h.Stream, []byte{frame.CodeInternal})
			return nil
		}
		st := newStream(s, h.Stream)
		st.kind = p[0]
		st.target = addr
		st.hedge = hedge
		st.synSent = true
		s.streams[h.Stream] = st
		s.mu.Unlock()
		s.active.Add(1)
		st.mu.Lock()
		inc := st.boostLocked()
		st.mu.Unlock()
		if inc > 0 {
			s.windowUpdate(h.Stream, inc)
		}
		select {
		case s.accept <- st:
		default:
			s.remove(h.Stream)
			s.control(frame.RST, h.Stream, []byte{frame.CodeInternal})
		}
	case frame.SYNACK, frame.FIN, frame.RST:
		s.mu.Lock()
		st := s.streams[h.Stream]
		s.mu.Unlock()
		if st == nil {
			return nil
		}
		switch h.Type {
		case frame.SYNACK:
			st.gotSynAck()
		case frame.FIN:
			st.remoteFIN()
		case frame.RST:
			code, msg := byte(frame.CodeCancel), ""
			if len(p) > 0 {
				code, msg = p[0], string(p[1:])
			}
			st.remoteRST(code, msg)
		}
	case frame.Window:
		if len(p) != 4 {
			return frame.ErrBadFrame
		}
		inc := binary.BigEndian.Uint32(p)
		if h.Stream == 0 {
			s.mu.Lock()
			s.credit += int64(inc)
			ws := make([]*Stream, 0, len(s.waiters))
			for w := range s.waiters {
				ws = append(ws, w)
			}
			s.mu.Unlock()
			for _, w := range ws {
				w.notifyWrite()
			}
			return nil
		}
		s.mu.Lock()
		st := s.streams[h.Stream]
		s.mu.Unlock()
		if st != nil {
			st.addCredit(int64(inc))
		}
	case frame.Ping:
		s.control(frame.Pong, 0, p)
	case frame.Pong:
		if len(p) == 8 {
			sent := int64(binary.BigEndian.Uint64(p))
			s.rttSample(time.Duration(s.now() - sent))
		}
	case frame.Pad:
	case frame.Settings:
		if len(p) > 0 {
			settings, err := frame.ParseSettings(p)
			if err != nil {
				return err
			}
			for _, kv := range settings {
				switch kv.ID {
				case frame.SettingVersion:
					if len(kv.Value) == 2 {
						s.peerVersion.Store(uint32(binary.BigEndian.Uint16(kv.Value)))
					}
				case frame.SettingMaxStreams:
					if len(kv.Value) == 4 {
						s.peerMaxStreams.Store(binary.BigEndian.Uint32(kv.Value))
					}
				case frame.SettingPadScheme:
					if len(kv.Value) >= 4 && len(kv.Value)%4 == 0 && len(kv.Value) <= 64 {
						pts := make([][2]int, 0, len(kv.Value)/4)
						ok := true
						for i := 0; i < len(kv.Value); i += 4 {
							lo := int(binary.BigEndian.Uint16(kv.Value[i:]))
							hi := int(binary.BigEndian.Uint16(kv.Value[i+2:]))
							if hi < lo || hi > 1400 {
								ok = false
								break
							}
							pts = append(pts, [2]int{lo, hi})
						}
						if ok && len(pts) > 0 {
							s.wmu.Lock()
							s.padTargets = pts
							s.wmu.Unlock()
						}
					}
				}
			}
		}
	}
	return nil
}

func (s *Session) rttSample(r time.Duration) {
	if r <= 0 {
		r = time.Microsecond
	}
	if m := s.minrtt.Load(); m == 0 || int64(r) < m {
		s.minrtt.Store(int64(r))
	}
	old := s.srtt.Load()
	if old == 0 {
		s.srtt.Store(int64(r))
	} else {
		s.srtt.Store(old - old/8 + int64(r)/8)
	}
}

// effRTT is used for window auto-tuning before any sample exists.
func (s *Session) effRTT() time.Duration {
	if r := s.srtt.Load(); r > 0 {
		return time.Duration(r)
	}
	return 100 * time.Millisecond
}

// Keep the quarter-window growth signal during ramp-up. At the ceiling,
// return credit more often so a long RTT doesn't drain the sender between
// updates. This changes neither the memory budget nor the advertised window.
func creditThreshold(window, ceiling uint32) uint32 {
	if window >= ceiling {
		return min(window/4, 2<<20)
	}
	return window / 4
}

// consumed is called when the application has consumed n bytes (session window).
func (s *Session) consumed(n int) {
	s.mu.Lock()
	s.rconsumed += uint32(n)
	if s.rconsumed < creditThreshold(s.rwin, s.cfg.MaxSessionWindow) {
		s.mu.Unlock()
		return
	}
	inc := s.rconsumed
	now := time.Now()
	if now.Sub(s.repoch) < s.effRTT() && s.rwin < s.cfg.MaxSessionWindow {
		grow := s.rwin
		if s.rwin+grow > s.cfg.MaxSessionWindow {
			grow = s.cfg.MaxSessionWindow - s.rwin
		}
		s.rwin += grow
		inc += grow
	}
	s.rconsumed = 0
	s.repoch = now
	s.mu.Unlock()
	s.windowUpdate(0, inc)
}

// growFor keeps the session window at least twice as large as the window one of
// its streams just got (up to MaxSessionWindow). With equal windows a single
// stream whose application stopped reading could hold the credit of the whole
// session and freeze every other stream on the connection.
func (s *Session) growFor(streamWindow uint32) {
	want := s.cfg.MaxSessionWindow
	if streamWindow < want/2 {
		want = 2 * streamWindow
	}
	s.mu.Lock()
	if want <= s.rwin {
		s.mu.Unlock()
		return
	}
	inc := want - s.rwin
	s.rwin = want
	s.mu.Unlock()
	s.windowUpdate(0, inc)
}

// takeCredit reserves up to want bytes of session credit.
func (s *Session) takeCredit(st *Stream, want int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.credit <= 0 {
		s.waiters[st] = struct{}{}
		return 0
	}
	delete(s.waiters, st)
	n := int64(want)
	if n > s.credit {
		n = s.credit
	}
	s.credit -= n
	return int(n)
}

func (s *Session) refundCredit(n int) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	s.credit += int64(n)
	ws := make([]*Stream, 0, len(s.waiters))
	for w := range s.waiters {
		ws = append(ws, w)
	}
	s.mu.Unlock()
	for _, w := range ws {
		w.notifyWrite()
	}
}

func (s *Session) keepalive() {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	next := s.randKeepalive()
	lastPing := time.Now()
	for {
		select {
		case <-s.closed:
			return
		case <-tick.C:
		}
		now := s.now()
		if p := s.firstSendPending.Load(); p != 0 && time.Duration(now-p) > s.cfg.StallTimeout {
			s.closeWith(ErrStalled)
			return
		}
		// probe when we are waiting on the peer, so a silent black hole is detected quickly
		if p := s.firstSendPending.Load(); p != 0 && time.Duration(now-p) > s.cfg.StallTimeout/3 && time.Since(lastPing) > s.cfg.StallTimeout/3 {
			s.ping()
			lastPing = time.Now()
			continue
		}
		if s.cfg.IdleTimeout > 0 && time.Duration(now-s.lastRecv.Load()) > s.cfg.IdleTimeout {
			s.closeWith(ErrStalled)
			return
		}
		if !s.cfg.NoKeepalive && time.Since(lastPing) > next {
			s.ping()
			lastPing = time.Now()
			next = s.randKeepalive()
		}
	}
}

func (s *Session) randKeepalive() time.Duration {
	d := s.cfg.KeepaliveMax - s.cfg.KeepaliveMin
	return s.cfg.KeepaliveMin + time.Duration(rand.Int64N(int64(d)+1))
}
