// Package qcarrier is the QUIC/UDP carrier (protocol-spec v0.3 §8): one QUIC
// connection per path, one QUIC stream per proxy stream, a control stream for
// authentication, congestion mode and per-second sender statistics.
package qcarrier

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/apernet/quic-go"
	"github.com/apernet/quic-go/congestion"

	"snowlink.local/core/auth"
	"snowlink.local/core/cc"
	"snowlink.local/core/cc/bbr"
	"snowlink.local/core/frame"
	"snowlink.local/core/mux"
)

const (
	ALPN       = "h3"
	exportName = "snowlink quic v1"
	version    = 1
)

// Congestion modes sent in SETCC.
const (
	ModeStable     = 0
	ModeAggressive = 1
)

var ErrAuth = errors.New("qcarrier: authentication failed")

// Config returns the QUIC transport config for clients. Windows follow spec §4.2 (no 64 KiB mistake).
func Config() *quic.Config {
	c := config()
	if os.Getenv("SNOW_NODG") != "" {
		c.EnableDatagrams = false // benchmarks: compare with stream-carried UDP
	}
	return c
}

// ServerConfig returns the server QUIC transport config. It allows incoming
// unidirectional streams so unauthenticated HTTP/3 probers can open standard
// HTTP/3 control/QPACK streams and receive real HTTP/3 cover responses.
func ServerConfig() *quic.Config {
	c := Config()
	c.MaxIncomingUniStreams = 100
	return c
}

func config() *quic.Config {
	// Receive windows are fixed and large (Hysteria 2 also starts big: 8 MiB
	// stream / 20 MiB connection). On a lossy long-distance line every hole
	// in a stream stalls its window for one or more round trips; with the
	// former 512 KiB start / 16 MiB auto-tuned window that capped a single
	// stream at 11-63 Mbit/s at 5 % loss and 250 ms in the simulator
	// (BENCHMARK.md §10). A window is a limit, not an allocation: memory is
	// only used for data that has arrived and is not yet read.
	return &quic.Config{
		InitialStreamReceiveWindow:     32 << 20,
		MaxStreamReceiveWindow:         32 << 20,
		InitialConnectionReceiveWindow: 64 << 20,
		MaxConnectionReceiveWindow:     64 << 20,
		MaxIncomingStreams:             1024,
		MaxIncomingUniStreams:          -1,
		MaxIdleTimeout:                 30 * time.Second,
		KeepAlivePeriod:                10 * time.Second,
		HandshakeIdleTimeout:           5 * time.Second,
		EnableDatagrams:                true,
		// Port hopping (Hysteria 2 style): the client's address changes on
		// every hop. As in Hysteria 2, the server follows the newest
		// authenticated packet's address instead of running RFC 9000 path
		// validation, which black-holed the connection at the first hop.
		DisablePathManager: true,
	}
}

// ServerTLS returns the QUIC TLS config. The certificate is the same one the
// TCP carrier presents (as Hysteria 2 does), so both look like one web server.
func ServerTLS(getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error)) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{ALPN}, GetCertificate: getCert}
}

// ClientTLS returns the client TLS config. verify != nil replaces chain
// verification (certificate pinning for self-signed servers).
func ClientTLS(sni string, verify func([][]byte, [][]*x509.Certificate) error) *tls.Config {
	c := &tls.Config{ServerName: sni, MinVersion: tls.VersionTLS13, NextProtos: []string{ALPN}}
	if verify != nil {
		c.InsecureSkipVerify = true
		c.VerifyPeerCertificate = verify
	}
	return c
}

func mac(key *[32]byte, parts ...[]byte) []byte {
	m := hmac.New(sha256.New, key[:])
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

func exporter(c *quic.Conn) ([]byte, error) {
	st := c.ConnectionState().TLS
	return st.ExportKeyingMaterial(exportName, nil, 32)
}

// ---- control stream ----

const (
	msgSetCC = 1
	msgStats = 2
)

// Stats is a per-second sender report.
type Stats struct {
	cc.Sample
	Capped bool // aggressive mode was capped/disabled by the sender
}

// Control is the per-connection control stream.
type Control struct {
	s   *quic.Stream
	wmu sync.Mutex
}

func (c *Control) send(t byte, p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	b := make([]byte, 3+len(p))
	b[0] = t
	binary.BigEndian.PutUint16(b[1:], uint16(len(p)))
	copy(b[3:], p)
	_ = c.s.SetWriteDeadline(time.Now().Add(5 * time.Second))
	defer c.s.SetWriteDeadline(time.Time{})
	_, err := c.s.Write(b)
	return err
}

const maxControlMsg = 4096

func (c *Control) recv() (byte, []byte, error) {
	var h [3]byte
	if _, err := io.ReadFull(c.s, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint16(h[1:]))
	if n > maxControlMsg {
		return 0, nil, frame.ErrBadFrame
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(c.s, p); err != nil {
		return 0, nil, err
	}
	return h[0], p, nil
}

// SetCC asks the peer to use mode with the given rate (bytes/s) for its sending direction.
func (c *Control) SetCC(mode byte, bps uint64) error {
	p := make([]byte, 9)
	p[0] = mode
	binary.BigEndian.PutUint64(p[1:], bps)
	return c.send(msgSetCC, p)
}

// SendStats reports one sender sample.
func (c *Control) SendStats(s Stats) error {
	p := make([]byte, 4+8*3+4+4+1)
	binary.BigEndian.PutUint32(p[0:], uint32(s.Dur/time.Millisecond))
	binary.BigEndian.PutUint64(p[4:], s.SentBytes)
	binary.BigEndian.PutUint64(p[12:], s.AckBytes)
	binary.BigEndian.PutUint64(p[20:], s.LostBytes)
	binary.BigEndian.PutUint32(p[28:], uint32(s.SRTT/time.Microsecond))
	binary.BigEndian.PutUint32(p[32:], uint32(s.MinRTT/time.Microsecond))
	if s.Capped {
		p[36] = 1
	}
	return c.send(msgStats, p)
}

// Loop reads control messages until the stream ends.
func (c *Control) Loop(onSetCC func(mode byte, bps uint64), onStats func(Stats)) error {
	for {
		t, p, err := c.recv()
		if err != nil {
			return err
		}
		switch {
		case t == msgSetCC && len(p) >= 9 && onSetCC != nil:
			onSetCC(p[0], binary.BigEndian.Uint64(p[1:]))
		case t == msgStats && len(p) >= 37 && onStats != nil:
			onStats(Stats{Sample: cc.Sample{
				Dur:       time.Duration(binary.BigEndian.Uint32(p[0:])) * time.Millisecond,
				SentBytes: binary.BigEndian.Uint64(p[4:]),
				AckBytes:  binary.BigEndian.Uint64(p[12:]),
				LostBytes: binary.BigEndian.Uint64(p[20:]),
				SRTT:      time.Duration(binary.BigEndian.Uint32(p[28:])) * time.Microsecond,
				MinRTT:    time.Duration(binary.BigEndian.Uint32(p[32:])) * time.Microsecond,
			}, Capped: p[36] == 1})
		}
	}
}

// ---- authentication ----

// ClientAuth authenticates over a fresh connection and verifies the server proof.
// The mode/bps describe what the client wants the server to use for downloads.
func ClientAuth(ctx context.Context, c *quic.Conn, keys *auth.Keys, mode byte, downBps uint64) (*Control, error) {
	exp, err := exporter(c)
	if err != nil {
		return nil, err
	}
	s, err := c.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(time.Now().Unix()))
	msg := []byte{version}
	msg = append(msg, ts[:]...)
	msg = append(msg, mac(&keys.QUIC, exp, ts[:])...)
	msg = append(msg, mode)
	msg = binary.BigEndian.AppendUint64(msg, downBps)
	if dl, ok := ctx.Deadline(); ok {
		s.SetDeadline(dl)
	}
	if _, err := s.Write(msg); err != nil {
		return nil, err
	}
	proof := make([]byte, 32)
	if _, err := io.ReadFull(s, proof); err != nil {
		return nil, ErrAuth
	}
	if !hmac.Equal(proof, mac(&keys.QUIC, exp, []byte("server proof"))) {
		return nil, ErrAuth
	}
	s.SetDeadline(time.Time{})
	return &Control{s: s}, nil
}

// User is one key holder (server side).
type User struct {
	Name string
	Keys auth.Keys
}

// ServerAuth waits for the client's auth message on a newly accepted stream.
func ServerAuth(ctx context.Context, c *quic.Conn, users []User) (string, *Control, byte, uint64, error) {
	s, err := c.AcceptStream(ctx)
	if err != nil {
		return "", nil, 0, 0, err
	}
	return ServerAuthStream(ctx, c, s, users)
}

// ServerAuthStream authenticates a client on an already-accepted bidirectional stream.
func ServerAuthStream(ctx context.Context, c *quic.Conn, s *quic.Stream, users []User) (string, *Control, byte, uint64, error) {
	exp, err := exporter(c)
	if err != nil {
		return "", nil, 0, 0, err
	}
	if dl, ok := ctx.Deadline(); ok {
		s.SetDeadline(dl)
	}
	msg := make([]byte, 1+8+32+1+8)
	if _, err := io.ReadFull(s, msg); err != nil || msg[0] != version {
		return "", nil, 0, 0, ErrAuth
	}
	ts := msg[1:9]
	if !withinSkew(binary.BigEndian.Uint64(ts), time.Now().Unix(), int64(auth.MaxSkew/time.Second)) {
		return "", nil, 0, 0, ErrAuth
	}
	var matched *User
	for i := range users {
		if hmac.Equal(msg[9:41], mac(&users[i].Keys.QUIC, exp, ts)) {
			matched = &users[i]
		}
	}
	if matched != nil {
		if _, err := s.Write(mac(&matched.Keys.QUIC, exp, []byte("server proof"))); err != nil {
			return "", nil, 0, 0, err
		}
		s.SetDeadline(time.Time{})
		return matched.Name, &Control{s: s}, msg[41], binary.BigEndian.Uint64(msg[42:]), nil
	}
	return "", nil, 0, 0, ErrAuth
}

// withinSkew checks |ts - now| <= maxSkewSec without int64 multiplication or subtraction overflow.
func withinSkew(ts uint64, now int64, maxSkewSec int64) bool {
	if now < 0 || maxSkewSec < 0 {
		return false
	}
	unow := uint64(now)
	umax := uint64(maxSkewSec)
	if ts >= unow {
		return ts-unow <= umax
	}
	return unow-ts <= umax
}

// ---- congestion control installation ----

// InstallMeter puts a Meter(BBR) on the connection.
func InstallMeter(c *quic.Conn) *cc.Meter {
	mds := seed(c)
	m := cc.NewMeter(bbr.NewBbrSender(bbr.DefaultClock{}, mds, bbrProfile()), mds)
	c.SetCongestionControl(m)
	return m
}

// bbrProfile: BBR that ignores random loss (see bbr.ProfileLossy). In the
// simulator it doubled to tripled throughput at 5-10 % loss and changed
// nothing measurable on clean or congested lines (BENCHMARK.md §10).
func bbrProfile() bbr.Profile { return bbr.ProfileLossy }

func seed(c *quic.Conn) congestion.ByteCount {
	q := c.InitialPacketSize()
	a := bbr.GetInitialPacketSize(c.RemoteAddr())
	if q <= 0 {
		return a
	}
	return min(q, a)
}

// UseBBR switches the meter to BBR.
func UseBBR(c *quic.Conn, m *cc.Meter) {
	if _, ok := m.Inner().(*cc.Brutal); !ok {
		return
	}
	mds := seed(c)
	m.Swap(bbr.NewBbrSender(bbr.DefaultClock{}, mds, bbrProfile()))
}

// UseBrutal switches the meter to Brutal at bps (or retunes it).
func UseBrutal(c *quic.Conn, m *cc.Meter, bps uint64) {
	if b, ok := m.Inner().(*cc.Brutal); ok {
		b.SetRate(bps)
		return
	}
	m.Swap(cc.NewBrutal(bps, seed(c)))
}

// ---- streams ----

// Stream is a client-side proxy stream over QUIC.
type Stream struct {
	s      *quic.Stream
	conn   *quic.Conn
	target string

	statMu     sync.Mutex // serializes initial status-byte read (retryable on deadline timeout)
	statusDone bool
	ready      chan struct{}
	statErr    error
	gotData    bool
	readDL     time.Time
	mu         sync.Mutex
	dg         *dgAssoc // UDP association carried in datagrams (nil = stream only)
}

// Open starts a proxy stream: header [kind][addr][hedge id 8], then data.
func Open(ctx context.Context, c *quic.Conn, kind byte, target string, hedge uint64) (*Stream, error) {
	hdr := []byte{kind}
	hdr, err := frame.AppendAddr(hdr, target)
	if err != nil {
		return nil, err
	}
	hdr = binary.BigEndian.AppendUint64(hdr, hedge)
	s, err := c.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.Write(hdr); err != nil {
		s.CancelRead(0)
		s.CancelWrite(0)
		return nil, err
	}
	st := &Stream{s: s, conn: c, target: target, ready: make(chan struct{})}
	if kind == frame.KindUDP && dgEnabled(c) {
		st.dg = muxFor(c).register(s.StreamID())
	}
	return st, nil
}

func convErr(err error) error {
	var se *quic.StreamError
	if errors.As(err, &se) && se.Remote {
		return &mux.ResetError{Code: byte(se.ErrorCode)}
	}
	return err
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (st *Stream) readStatus() error {
	st.statMu.Lock()
	defer st.statMu.Unlock()
	if st.statusDone {
		return st.statErr
	}
	var b [1]byte
	_, err := io.ReadFull(st.s, b[:])
	if err != nil && isTimeoutErr(err) {
		// Transient read deadline: do not permanently brick the stream.
		return err
	}
	if err == nil && b[0] != 0 {
		err = &mux.ResetError{Code: b[0]}
	}
	st.statErr = convErr(err)
	st.statusDone = true
	if st.dg != nil {
		if st.statErr == nil {
			// the server has registered the association: datagrams are safe now
			st.dg.sendOK.Store(true)
			st.dg.startStreamReader(st.s)
		} else {
			st.dg.fail(st.statErr)
		}
	}
	close(st.ready)
	return st.statErr
}

func (st *Stream) Read(p []byte) (int, error) {
	if err := st.readStatus(); err != nil {
		return 0, err
	}
	if st.dg != nil {
		n, err := st.dg.read(p)
		if n > 0 {
			st.mu.Lock()
			st.gotData = true
			st.mu.Unlock()
		}
		return n, convErr(err)
	}
	n, err := st.s.Read(p)
	if n > 0 {
		st.mu.Lock()
		st.gotData = true
		st.mu.Unlock()
	}
	return n, convErr(err)
}

func (st *Stream) Write(p []byte) (int, error) {
	if st.dg != nil {
		n, err := st.dg.write(p, st.s)
		return n, convErr(err)
	}
	n, err := st.s.Write(p)
	return n, convErr(err)
}

// WaitSynAck waits for the server's status byte.
func (st *Stream) WaitSynAck(deadline time.Time) error {
	if !deadline.IsZero() {
		st.s.SetReadDeadline(deadline)
		defer func() {
			st.mu.Lock()
			dl := st.readDL
			st.mu.Unlock()
			if st.dg == nil {
				st.s.SetReadDeadline(dl)
			} else {
				st.s.SetReadDeadline(time.Time{})
			}
		}()
	}
	return st.readStatus()
}

// Acked reports whether the status byte arrived or the stream failed.
func (st *Stream) Acked() bool {
	select {
	case <-st.ready:
		return true
	default:
		return false
	}
}

// GotData reports whether payload arrived.
func (st *Stream) GotData() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.gotData
}

func (st *Stream) CloseWrite() error { return st.s.Close() }
func (st *Stream) Close() error {
	if st.dg != nil {
		st.dg.close()
	}
	st.s.CancelRead(0)
	return st.s.Close()
}
func (st *Stream) LocalAddr() net.Addr  { return st.conn.LocalAddr() }
func (st *Stream) RemoteAddr() net.Addr { return addr(st.target) }
func (st *Stream) SetDeadline(t time.Time) error {
	st.SetReadDeadline(t)
	return st.s.SetWriteDeadline(t)
}
func (st *Stream) SetReadDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDL = t
	st.mu.Unlock()
	if st.dg != nil {
		// the stream itself is read by the record reader, which must not time out
		st.dg.setReadDeadline(t)
		return nil
	}
	return st.s.SetReadDeadline(t)
}
func (st *Stream) SetWriteDeadline(t time.Time) error { return st.s.SetWriteDeadline(t) }

type addr string

func (a addr) Network() string { return "snowlink-quic" }
func (a addr) String() string  { return string(a) }

// ServerStream is the server side of a proxy stream.
type ServerStream struct {
	s      *quic.Stream
	dg     *dgAssoc
	kind   byte
	target string
	hedge  uint64
	acked  bool
	mu     sync.Mutex
}

// Hedge returns the hedge id from the header (0 = none).
func (s *ServerStream) Hedge() uint64 { return s.hedge }

// Done is closed when nothing more can be sent to the client: it stopped
// reading, the connection ended, or we closed our side.
func (s *ServerStream) Done() <-chan struct{} { return s.s.Context().Done() }

// ReadHeader reads the header of a proxy stream just accepted on c. It waits for
// the client's first packet of this stream, so call it on a goroutine of its
// own: in the accept loop one lost packet would hold up every later stream.
// A UDP association is registered for datagrams here, before the handler sends
// its status byte. On error the stream has been reset.
func ReadHeader(c *quic.Conn, s *quic.Stream) (*ServerStream, error) {
	ss, err := readHeader(s)
	if err == nil && ss.kind == frame.KindUDP && dgEnabled(c) {
		ss.dg = muxFor(c).register(ss.s.StreamID())
		ss.dg.sendOK.Store(true)
		ss.dg.startStreamReader(ss.s)
	}
	return ss, err
}

func readHeader(s *quic.Stream) (*ServerStream, error) {
	cancelBad := func(e error) (*ServerStream, error) {
		s.CancelRead(frame.CodeInternal)
		s.CancelWrite(frame.CodeInternal)
		return nil, e
	}
	s.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer s.SetReadDeadline(time.Time{})
	var h [2]byte
	if _, err := io.ReadFull(s, h[:]); err != nil {
		return cancelBad(err)
	}
	var rest int
	switch h[1] {
	case 1:
		rest = 4 + 2
	case 4:
		rest = 16 + 2
	case 3:
		var l [1]byte
		if _, err := io.ReadFull(s, l[:]); err != nil {
			return cancelBad(err)
		}
		b := make([]byte, int(l[0])+2+8)
		if _, err := io.ReadFull(s, b); err != nil {
			return cancelBad(err)
		}
		a, _, err := frame.ParseAddr(append([]byte{3, l[0]}, b[:len(b)-8]...))
		if err != nil {
			return cancelBad(err)
		}
		return &ServerStream{s: s, kind: h[0], target: a, hedge: binary.BigEndian.Uint64(b[len(b)-8:])}, nil
	default:
		return cancelBad(frame.ErrBadAddr)
	}
	b := make([]byte, rest+8)
	if _, err := io.ReadFull(s, b); err != nil {
		return cancelBad(err)
	}
	a, _, err := frame.ParseAddr(append([]byte{h[1]}, b[:rest]...))
	if err != nil {
		return cancelBad(err)
	}
	return &ServerStream{s: s, kind: h[0], target: a, hedge: binary.BigEndian.Uint64(b[rest:])}, nil
}

func (s *ServerStream) Kind() byte     { return s.kind }
func (s *ServerStream) Target() string { return s.target }
func (s *ServerStream) Read(p []byte) (int, error) {
	if s.dg != nil {
		return s.dg.read(p)
	}
	return s.s.Read(p)
}
func (s *ServerStream) Write(p []byte) (int, error) {
	if s.dg != nil {
		return s.dg.write(p, s.s)
	}
	return s.s.Write(p)
}
func (s *ServerStream) SynAck() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.acked {
		s.acked = true
		s.s.Write([]byte{0})
	}
}
func (s *ServerStream) CloseWrite() error { return s.s.Close() }
func (s *ServerStream) Close() error {
	if s.dg != nil {
		s.dg.close()
	}
	s.s.CancelRead(0)
	return s.s.Close()
}
func (s *ServerStream) Reset(code byte, msg string) error {
	if s.dg != nil {
		s.dg.close()
	}
	s.s.CancelWrite(quic.StreamErrorCode(code))
	s.s.CancelRead(quic.StreamErrorCode(code))
	return nil
}
