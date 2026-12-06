package qcarrier

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apernet/quic-go"
	"github.com/apernet/quic-go/quicvarint"
)

// UDP associations over QUIC DATAGRAM frames (RFC 9221), as Hysteria 2 does.
//
// A UDP association is still opened as a QUIC stream (kind UDP); the stream
// carries the status byte, gives the association its id (the stream id) and
// its lifetime, and carries records that do not fit in one datagram. Every
// record that fits goes in a datagram instead:
//
//	datagram = [stream id, QUIC varint][addr][payload]
//
// so a lost packet is just lost, as UDP would be, instead of holding up every
// later packet of the association until it is retransmitted (games, calls,
// and QUIC/HTTP3 inside the tunnel all suffer from that on lossy lines).
//
// Compatibility: datagrams are used only when the peer advertised datagram
// support (only builds with this code do). The client starts sending
// datagrams after the server's status byte, i.e. after the server has
// registered the association, so no first packet (a DNS query) is dropped
// for lack of a receiver.

const dgQueue = 256

var errDgClosed = errors.New("qcarrier: udp association closed")

// DatagramsSent / DatagramsStream count UDP records sent in QUIC datagrams and
// on association streams, process-wide (tests and diagnostics).
var DatagramsSent, DatagramsStream atomic.Uint64

type dgMux struct {
	c  *quic.Conn
	mu sync.Mutex
	m  map[quic.StreamID]*dgAssoc
}

var dgMuxes sync.Map // *quic.Conn -> *dgMux

func dgEnabled(c *quic.Conn) bool {
	st := c.ConnectionState().SupportsDatagrams
	return st.Remote && st.Local
}

func muxFor(c *quic.Conn) *dgMux {
	if v, ok := dgMuxes.Load(c); ok {
		return v.(*dgMux)
	}
	x := &dgMux{c: c, m: map[quic.StreamID]*dgAssoc{}}
	if v, loaded := dgMuxes.LoadOrStore(c, x); loaded {
		return v.(*dgMux)
	}
	go x.loop()
	return x
}

func (x *dgMux) loop() {
	defer dgMuxes.Delete(x.c)
	ctx := x.c.Context()
	for {
		b, err := x.c.ReceiveDatagram(ctx)
		if err != nil {
			return
		}
		id, n, err := quicvarint.Parse(b)
		if err != nil {
			continue
		}
		x.mu.Lock()
		a := x.m[quic.StreamID(id)]
		x.mu.Unlock()
		if a != nil {
			a.push(b[n:], false)
		}
	}
}

func (x *dgMux) register(id quic.StreamID) *dgAssoc {
	a := &dgAssoc{mux: x, id: id, in: make(chan []byte, dgQueue), done: make(chan struct{}), wake: make(chan struct{}, 1)}
	a.hdr = quicvarint.Append(nil, uint64(id))
	x.mu.Lock()
	x.m[id] = a
	x.mu.Unlock()
	return a
}

// dgAssoc merges the records of one association arriving as datagrams and on
// its stream, and sends records as datagrams when they fit.
type dgAssoc struct {
	mux  *dgMux
	id   quic.StreamID
	hdr  []byte
	in   chan []byte // record bodies: [addr][payload]
	done chan struct{}
	once sync.Once

	sendOK  atomic.Bool
	readers sync.Once
	errMu   sync.Mutex
	err     error // stream side ended

	rmu     sync.Mutex
	pending []byte // current record, with its 2-byte length, partly read
	dlMu    sync.Mutex
	dl      time.Time
	wake    chan struct{}

	// counters (tests, stats)
	SentDg, SentStream, RecvDg, Dropped atomic.Uint64
}

func (a *dgAssoc) push(body []byte, reliable bool) {
	if !reliable {
		a.RecvDg.Add(1)
		select {
		case a.in <- body:
		default:
			a.Dropped.Add(1) // reader is behind: drop, as a full socket buffer would
		}
		return
	}
	select {
	case a.in <- body:
	case <-a.done:
	}
}

// startStreamReader reads length-prefixed records from the stream into the
// queue (called once the status byte has been consumed).
func (a *dgAssoc) startStreamReader(r io.Reader) {
	a.readers.Do(func() {
		go func() {
			var h [2]byte
			for {
				if _, err := io.ReadFull(r, h[:]); err != nil {
					a.fail(err)
					return
				}
				b := make([]byte, binary.BigEndian.Uint16(h[:]))
				if _, err := io.ReadFull(r, b); err != nil {
					a.fail(err)
					return
				}
				a.push(b, true)
			}
		}()
	})
}

func (a *dgAssoc) fail(err error) {
	a.errMu.Lock()
	if a.err == nil {
		a.err = err
	}
	a.errMu.Unlock()
	a.close()
}

func (a *dgAssoc) close() {
	a.once.Do(func() {
		close(a.done)
		a.mux.mu.Lock()
		if a.mux.m[a.id] == a {
			delete(a.mux.m, a.id)
		}
		a.mux.mu.Unlock()
	})
}

func (a *dgAssoc) setReadDeadline(t time.Time) {
	a.dlMu.Lock()
	a.dl = t
	a.dlMu.Unlock()
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// read returns record bytes ([len 2][addr][payload]), one record at a time.
func (a *dgAssoc) read(p []byte) (int, error) {
	a.rmu.Lock()
	defer a.rmu.Unlock()
	for len(a.pending) == 0 {
		a.dlMu.Lock()
		dl := a.dl
		a.dlMu.Unlock()
		var tc <-chan time.Time
		var t *time.Timer
		if !dl.IsZero() {
			d := time.Until(dl)
			if d <= 0 {
				return 0, os.ErrDeadlineExceeded
			}
			t = time.NewTimer(d)
			tc = t.C
		}
		select {
		case b := <-a.in:
			if t != nil {
				t.Stop()
			}
			a.pending = binary.BigEndian.AppendUint16(make([]byte, 0, 2+len(b)), uint16(len(b)))
			a.pending = append(a.pending, b...)
		case <-a.done:
			if t != nil {
				t.Stop()
			}
			select { // deliver what already arrived first
			case b := <-a.in:
				a.pending = binary.BigEndian.AppendUint16(make([]byte, 0, 2+len(b)), uint16(len(b)))
				a.pending = append(a.pending, b...)
				continue
			default:
			}
			a.errMu.Lock()
			err := a.err
			a.errMu.Unlock()
			if err == nil {
				err = errDgClosed
			}
			return 0, err
		case <-tc:
			return 0, os.ErrDeadlineExceeded
		case <-a.wake:
			if t != nil {
				t.Stop()
			}
		}
	}
	n := copy(p, a.pending)
	a.pending = a.pending[n:]
	return n, nil
}

// write sends one whole record ([len 2][addr][payload]) as a datagram if it
// fits, else on the stream.
func (a *dgAssoc) write(p []byte, stream io.Writer) (int, error) {
	if a.sendOK.Load() && len(p) >= 2 && int(binary.BigEndian.Uint16(p[:2])) == len(p)-2 {
		b := make([]byte, 0, len(a.hdr)+len(p)-2)
		b = append(append(b, a.hdr...), p[2:]...)
		if err := a.mux.c.SendDatagram(b); err == nil {
			a.SentDg.Add(1)
			DatagramsSent.Add(1)
			return len(p), nil
		}
		// too large for one packet (or the queue refused it): use the stream
	}
	a.SentStream.Add(1)
	DatagramsStream.Add(1)
	return stream.Write(p)
}
