package snowlink

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

type pipeStream struct{ net.Conn }

func (pipeStream) CloseWrite() error                   { return nil }
func (pipeStream) WaitSynAck(deadline time.Time) error { return nil }
func (pipeStream) GotData() bool                       { return true }
func (pipeStream) Acked() bool                         { return true }

// serve writes a burst of `burst` bytes at once, then `rate` bytes/s.
func serve(c net.Conn, burst, rate int) {
	var h [4]byte
	c.Read(h[:])
	buf := make([]byte, burst)
	c.Write(buf)
	chunk := make([]byte, rate/20)
	for {
		time.Sleep(50 * time.Millisecond)
		if _, err := c.Write(chunk); err != nil {
			return
		}
	}
}

// A policer's burst allowance must not make a slow carrier look fast, and a
// transfer cut by the deadline must still report its (low) rate.
func TestRunSpeedIgnoresBurstAndReportsSlowRate(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	go serve(b, 4<<20, 1<<20) // 4 MiB burst, then 1 MiB/s
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r, err := runSpeed(ctx, pipeStream{a}, 64<<20)
	if err != nil {
		t.Fatalf("slow transfer reported as error: %v", err)
	}
	if r < 0.7*(1<<20) || r > 1.5*(1<<20) {
		t.Fatalf("rate %.0f B/s, want about the sustained 1 MiB/s", r)
	}
}

func TestUDPModeAliases(t *testing.T) {
	base := "snowlink://" + GenerateKey() + "@example.com:443?udp=443&udpmode="
	for in, want := range map[string]UDPMode{"tcp": UDPOff, "off": UDPOff, "udp": UDPForce, "force": UDPForce, "auto": UDPAuto, "": UDPAuto} {
		c, err := ParseURI(base + in)
		if err != nil || c.UDPMode != want {
			t.Fatalf("udpmode=%q: got %v, %v", in, c.UDPMode, err)
		}
		// links keep the old spelling so clients built before the aliases still parse them
		if out := FormatURI(c); in == "tcp" && !strings.Contains(out, "udpmode=off") || in == "udp" && !strings.Contains(out, "udpmode=force") {
			t.Fatalf("FormatURI for %q: %s", in, out)
		}
	}
}
