package cc

import (
	"math"
	"testing"
	"time"

	"github.com/apernet/quic-go/congestion"

	"snowlink.local/core/cc/pacer"
)

func TestDetectorPoliced(t *testing.T) {
	var d Detector
	for i := 0; i < 10; i++ {
		// 10 MB/s plateau, sending 20 MB/s, 50 % loss, no RTT inflation
		d.Add(Sample{Dur: time.Second, SentBytes: 20e6, AckBytes: 10e6 + uint64(i%2)*50e3, LostBytes: 10e6, SRTT: 134 * time.Millisecond, MinRTT: 133 * time.Millisecond})
	}
	ok, g := d.Policed()
	if !ok || g < 9.9e6 || g > 10.1e6 {
		t.Fatalf("policing not detected: %v %v", ok, g)
	}
}

func TestDetectorCongestionNotPoliced(t *testing.T) {
	var d Detector
	for i := 0; i < 10; i++ {
		// RTT inflated: queueing, i.e. congestion
		d.Add(Sample{Dur: time.Second, SentBytes: 12e6, AckBytes: 10e6, LostBytes: 2e6, SRTT: 250 * time.Millisecond, MinRTT: 133 * time.Millisecond})
	}
	if ok, _ := d.Policed(); ok {
		t.Fatal("congestion classified as policing")
	}
	d.Reset()
	for i := 0; i < 10; i++ {
		// random 1 % loss, not rate limited: send ≈ goodput
		d.Add(Sample{Dur: time.Second, SentBytes: 10.1e6, AckBytes: 10e6, LostBytes: 0.1e6, SRTT: 134 * time.Millisecond, MinRTT: 133 * time.Millisecond})
	}
	if ok, _ := d.Policed(); ok {
		t.Fatal("random loss classified as policing")
	}
}

func TestBrutalCompensationCapped(t *testing.T) {
	b := NewBrutal(1e6, 1252)
	for i := 0; i < 100; i++ {
		b.OnPacketAcked(0, 0, 0, 0)
		b.OnCongestionEvent(0, 1200, 0)
	}
	if r := b.getAckRate(); r != brutalMinAckRate {
		t.Fatalf("ack rate %v, want floor %v", r, brutalMinAckRate)
	}
}

func TestBrutalZeroAndOverflowSafe(t *testing.T) {
	// Zero rate must clamp to MinBrutalBps and never divide by zero in pacer.
	b0 := NewBrutal(0, 1252)
	b0.SetRate(0)
	_ = b0.TimeUntilSend(0)
	if cwnd := b0.GetCongestionWindow(); cwnd <= 0 {
		t.Fatalf("zero-rate cwnd=%d", cwnd)
	}
	// Extreme uint64 rate must clamp to MaxBrutalBps and never overflow to negative.
	bMax := NewBrutal(math.MaxUint64, 1252)
	bMax.SetRate(math.MaxUint64)
	_ = bMax.TimeUntilSend(0)
	if cwnd := bMax.GetCongestionWindow(); cwnd <= 0 {
		t.Fatalf("max-rate cwnd=%d", cwnd)
	}
	// Direct pacer zero-bandwidth guard.
	p := pacer.NewPacer(func() congestion.ByteCount { return 0 })
	if d := p.TimeUntilSend(); d != 0 {
		t.Fatalf("pacer with 0 bw returned %v", d)
	}
}
