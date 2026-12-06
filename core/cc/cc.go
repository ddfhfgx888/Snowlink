// Package cc provides the QUIC congestion controllers used by the UDP carrier
// (protocol-spec v0.3 §8.3): BBR (stable, vendored from Hysteria) and a capped
// Brutal sender (aggressive), plus a Meter that observes any controller so the
// carrier state machine can detect policing (§9.4).
package cc

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apernet/quic-go/congestion"
	"github.com/apernet/quic-go/monotime"

	"snowlink.local/core/cc/pacer"
)

// ---- Brutal ----

const (
	brutalSlots      = 5
	brutalMinAckRate = 0.8 // never compensate more than 1/0.8 = 1.25x
	brutalMinSamples = 50
	// MinBrutalBps prevents zero/tiny rates from causing pacer division by zero or stalling.
	MinBrutalBps uint64 = 64 << 10 // 64 KiB/s (~0.5 Mbps)
	// MaxBrutalBps prevents signed int64 overflow in ByteCount pacing and cwnd math.
	MaxBrutalBps uint64 = 1 << 40 // 1 TiB/s
)

// ClampBrutalRate bounds bytesPerSec to a safe non-zero range.
func ClampBrutalRate(bytesPerSec uint64) uint64 {
	if bytesPerSec < MinBrutalBps {
		return MinBrutalBps
	}
	if bytesPerSec > MaxBrutalBps {
		return MaxBrutalBps
	}
	return bytesPerSec
}

type slot struct {
	sec       int64
	ack, loss uint64
}

// Brutal sends at a fixed target rate and compensates for loss
// (rate / ackRate), with compensation capped at 1.25x. The target can be
// changed at any time (the state machine pins it to 0.9 x a detected
// policing plateau, spec §9.4).
type Brutal struct {
	bps     atomic.Uint64 // bytes per second
	rtt     congestion.RTTStatsProvider
	mds     congestion.ByteCount
	pacer   *pacer.Pacer
	mu      sync.Mutex
	slots   [brutalSlots]slot
	ackRate float64
}

// NewBrutal creates a sender targeting bytesPerSec.
func NewBrutal(bytesPerSec uint64, initialPacketSize congestion.ByteCount) *Brutal {
	b := &Brutal{mds: initialPacketSize, ackRate: 1}
	b.bps.Store(ClampBrutalRate(bytesPerSec))
	b.pacer = pacer.NewPacer(func() congestion.ByteCount {
		rate := float64(b.bps.Load()) / b.getAckRate()
		if rate < float64(MinBrutalBps) {
			rate = float64(MinBrutalBps)
		}
		if rate > float64(MaxBrutalBps)*2 {
			rate = float64(MaxBrutalBps) * 2
		}
		return congestion.ByteCount(rate)
	})
	b.pacer.SetMaxDatagramSize(initialPacketSize)
	return b
}

// SetRate changes the target rate (bytes/s).
func (b *Brutal) SetRate(bytesPerSec uint64) { b.bps.Store(ClampBrutalRate(bytesPerSec)) }

// Rate returns the target rate.
func (b *Brutal) Rate() uint64 { return b.bps.Load() }

func (b *Brutal) getAckRate() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ackRate
}

func (b *Brutal) SetRTTStatsProvider(p congestion.RTTStatsProvider) { b.rtt = p }
func (b *Brutal) TimeUntilSend(congestion.ByteCount) monotime.Time  { return b.pacer.TimeUntilSend() }
func (b *Brutal) HasPacingBudget(now monotime.Time) bool {
	return b.pacer.Budget(now) >= b.mds
}
func (b *Brutal) CanSend(inflight congestion.ByteCount) bool {
	return inflight <= b.GetCongestionWindow()
}
func (b *Brutal) GetCongestionWindow() congestion.ByteCount {
	srtt := time.Duration(0)
	if b.rtt != nil {
		srtt = b.rtt.SmoothedRTT()
	}
	if srtt <= 0 {
		return 10240
	}
	cwF := float64(b.bps.Load()) * srtt.Seconds() * 2 / b.getAckRate()
	if cwF > float64(1<<60) {
		cwF = float64(1 << 60)
	}
	cw := congestion.ByteCount(cwF)
	if min := 10 * b.mds; cw < min {
		cw = min
	}
	return cw
}
func (b *Brutal) OnPacketSent(t monotime.Time, _ congestion.ByteCount, _ congestion.PacketNumber, n congestion.ByteCount, _ bool) {
	b.pacer.SentPacket(t, n)
}
func (b *Brutal) OnPacketAcked(_ congestion.PacketNumber, _, _ congestion.ByteCount, _ monotime.Time) {
	b.record(1, 0)
}
func (b *Brutal) OnCongestionEvent(_ congestion.PacketNumber, lost, _ congestion.ByteCount) {
	if lost > 0 {
		b.record(0, 1)
	}
}
func (b *Brutal) record(ack, loss uint64) {
	sec := time.Now().Unix()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := &b.slots[sec%brutalSlots]
	if s.sec != sec {
		*s = slot{sec: sec}
	}
	s.ack += ack
	s.loss += loss
	var a, l uint64
	for _, x := range b.slots {
		if sec-x.sec < brutalSlots {
			a += x.ack
			l += x.loss
		}
	}
	if a+l < brutalMinSamples {
		b.ackRate = 1
		return
	}
	r := float64(a) / float64(a+l)
	b.ackRate = math.Max(r, brutalMinAckRate)
}
func (b *Brutal) OnRetransmissionTimeout(bool) {}
func (b *Brutal) MaybeExitSlowStart()          {}
func (b *Brutal) SetMaxDatagramSize(s congestion.ByteCount) {
	b.mds = s
	b.pacer.SetMaxDatagramSize(s)
}
func (b *Brutal) InSlowStart() bool { return false }
func (b *Brutal) InRecovery() bool  { return false }

// ---- Meter ----

// Sample is one measurement window.
type Sample struct {
	Dur       time.Duration
	SentBytes uint64
	AckBytes  uint64
	LostBytes uint64
	SRTT      time.Duration
	MinRTT    time.Duration
}

// Loss is lost/(acked+lost) in the window.
func (s Sample) Loss() float64 {
	if s.AckBytes+s.LostBytes == 0 {
		return 0
	}
	return float64(s.LostBytes) / float64(s.AckBytes+s.LostBytes)
}

// Goodput in bytes/s.
func (s Sample) Goodput() float64 {
	if s.Dur <= 0 {
		return 0
	}
	return float64(s.AckBytes) / s.Dur.Seconds()
}

// SendRate in bytes/s.
func (s Sample) SendRate() float64 {
	if s.Dur <= 0 {
		return 0
	}
	return float64(s.SentBytes) / s.Dur.Seconds()
}

// Meter wraps a controller and counts bytes. The inner controller can be
// swapped at runtime (stable <-> aggressive) without reinstalling on the conn.
type Meter struct {
	mu    sync.Mutex
	inner congestion.CongestionControl
	rtt   congestion.RTTStatsProvider
	mds   congestion.ByteCount

	sent, acked, lost   atomic.Uint64
	lastAt              time.Time
	lastS, lastA, lastL uint64
}

// NewMeter wraps inner.
func NewMeter(inner congestion.CongestionControl, mds congestion.ByteCount) *Meter {
	return &Meter{inner: inner, mds: mds, lastAt: time.Now()}
}

// Swap replaces the inner controller.
func (m *Meter) Swap(inner congestion.CongestionControl) {
	m.mu.Lock()
	if m.rtt != nil {
		inner.SetRTTStatsProvider(m.rtt)
	}
	inner.SetMaxDatagramSize(m.mds)
	m.inner = inner
	m.mu.Unlock()
}

// Inner returns the current controller.
func (m *Meter) Inner() congestion.CongestionControl {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inner
}

func (m *Meter) in() congestion.CongestionControl {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inner
}

// Take2 returns the raw cumulative acked and sent byte counters.
func (m *Meter) Take2() (acked, sent uint64) { return m.acked.Load(), m.sent.Load() }

// Take returns the counters since the previous Take.
func (m *Meter) Take() Sample {
	now := time.Now()
	s, a, l := m.sent.Load(), m.acked.Load(), m.lost.Load()
	m.mu.Lock()
	smp := Sample{Dur: now.Sub(m.lastAt), SentBytes: s - m.lastS, AckBytes: a - m.lastA, LostBytes: l - m.lastL}
	m.lastAt, m.lastS, m.lastA, m.lastL = now, s, a, l
	if m.rtt != nil {
		smp.SRTT, smp.MinRTT = m.rtt.SmoothedRTT(), m.rtt.MinRTT()
	}
	m.mu.Unlock()
	return smp
}

func (m *Meter) SetRTTStatsProvider(p congestion.RTTStatsProvider) {
	m.mu.Lock()
	m.rtt = p
	in := m.inner
	m.mu.Unlock()
	in.SetRTTStatsProvider(p)
}
func (m *Meter) TimeUntilSend(b congestion.ByteCount) monotime.Time { return m.in().TimeUntilSend(b) }
func (m *Meter) HasPacingBudget(now monotime.Time) bool             { return m.in().HasPacingBudget(now) }
func (m *Meter) OnPacketSent(t monotime.Time, inflight congestion.ByteCount, pn congestion.PacketNumber, n congestion.ByteCount, ackEliciting bool) {
	// Only ack-eliciting packets are ever acknowledged; counting ACK-only
	// packets made an idle connection that merely acks the peer's stats look
	// like "sent but never acked" (a false black hole).
	if ackEliciting {
		m.sent.Add(uint64(n))
	}
	m.in().OnPacketSent(t, inflight, pn, n, ackEliciting)
}
func (m *Meter) CanSend(inflight congestion.ByteCount) bool { return m.in().CanSend(inflight) }
func (m *Meter) MaybeExitSlowStart()                        { m.in().MaybeExitSlowStart() }
func (m *Meter) OnPacketAcked(pn congestion.PacketNumber, n, prior congestion.ByteCount, t monotime.Time) {
	m.acked.Add(uint64(n))
	m.in().OnPacketAcked(pn, n, prior, t)
}
func (m *Meter) OnCongestionEvent(pn congestion.PacketNumber, lost, prior congestion.ByteCount) {
	m.lost.Add(uint64(lost))
	m.in().OnCongestionEvent(pn, lost, prior)
}
func (m *Meter) OnCongestionEventEx(prior congestion.ByteCount, t monotime.Time, acked []congestion.AckedPacketInfo, lost []congestion.LostPacketInfo) {
	if ex, ok := m.in().(congestion.CongestionControlEx); ok {
		ex.OnCongestionEventEx(prior, t, acked, lost)
	}
}
func (m *Meter) OnRetransmissionTimeout(r bool) { m.in().OnRetransmissionTimeout(r) }
func (m *Meter) SetMaxDatagramSize(s congestion.ByteCount) {
	m.mu.Lock()
	m.mds = s
	in := m.inner
	m.mu.Unlock()
	in.SetMaxDatagramSize(s)
}
func (m *Meter) InSlowStart() bool                         { return m.in().InSlowStart() }
func (m *Meter) InRecovery() bool                          { return m.in().InRecovery() }
func (m *Meter) GetCongestionWindow() congestion.ByteCount { return m.in().GetCongestionWindow() }

// ---- policing detection (spec §9.4) ----

// Detector keeps 10 one-second samples and decides whether the path looks policed.
type Detector struct {
	win []Sample
}

// Add appends a 1 s sample.
func (d *Detector) Add(s Sample) {
	d.win = append(d.win, s)
	if len(d.win) > 10 {
		d.win = d.win[len(d.win)-10:]
	}
}

// Reset clears history.
func (d *Detector) Reset() { d.win = d.win[:0] }

// Policed returns (true, plateau bytes/s) when, over a full 10 s window:
// (a) goodput CV < 5 %; (b) send rate ≥ 1.2 × goodput; (c) loss within 3 points
// of 1 − goodput/send; (d) srtt/minrtt < 1.2.
func (d *Detector) Policed() (bool, float64) {
	if len(d.win) < 10 {
		return false, 0
	}
	var gs, ss, ls []float64
	var rttOK = true
	for _, s := range d.win {
		if s.AckBytes == 0 {
			return false, 0
		}
		gs = append(gs, s.Goodput())
		ss = append(ss, s.SendRate())
		ls = append(ls, s.Loss())
		if s.MinRTT > 0 && float64(s.SRTT)/float64(s.MinRTT) >= 1.2 {
			rttOK = false
		}
	}
	g, cv := meanCV(gs)
	snd, _ := meanCV(ss)
	l, _ := meanCV(ls)
	if g <= 0 || snd < 1.2*g || cv >= 0.05 || !rttOK {
		return false, 0
	}
	expect := 1 - g/snd
	if math.Abs(l-expect) >= 0.03 {
		return false, 0
	}
	return true, g
}

func meanCV(x []float64) (float64, float64) {
	var sum float64
	for _, v := range x {
		sum += v
	}
	m := sum / float64(len(x))
	if m == 0 {
		return 0, 0
	}
	var vs float64
	for _, v := range x {
		vs += (v - m) * (v - m)
	}
	return m, math.Sqrt(vs/float64(len(x))) / m
}
