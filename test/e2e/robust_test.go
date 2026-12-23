package e2e

import (
	"context"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	snowlink "snowlink.local/api"
)

// The Go resolver returns IPv4 addresses in IPv4-mapped IPv6 form.
func TestQUICWithMappedIPv4FromResolver(t *testing.T) {
	e := StartEnv(t, true)
	cfg := e.ClientConfig()
	cfg.Server = "proxy.test"
	cfg.UDPMode = snowlink.UDPForce
	cfg.Resolver = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}, nil
	}
	c := newClient(t, cfg)
	waitMode(t, c, "active", 10*time.Second)
	echoOnce(t, c, e.Echo, 1<<10)
}

// An application that gives up on a dial says nothing about the UDP path.
func TestCancelledDialKeepsUDPCarrier(t *testing.T) {
	e := StartEnv(t, true)
	cfg := e.ClientConfig()
	cfg.UDPMode = snowlink.UDPForce
	c := newClient(t, cfg)
	waitMode(t, c, "active", 10*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if conn, err := c.DialTCP(ctx, e.Echo); err == nil {
		conn.Close()
	}
	if h := c.Health()[0]; h.UDPState != "active" {
		t.Fatalf("a cancelled dial took the UDP carrier down: %s", h.UDPState)
	}
}

// Switching networks right after connecting closes connections the server has
// not answered on yet; that is not a rejected key.
func TestNetworkResetIsNotAuthFailure(t *testing.T) {
	e := StartEnv(t, false)
	c := newClient(t, e.ClientConfig())
	for i := 0; i < 15; i++ {
		c.ResetNetwork()
		time.Sleep(time.Duration(i) * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := c.DialTCPWait(ctx, e.Echo)
	if err != nil {
		t.Fatalf("dial after network switches: %v", err)
	}
	conn.Close()
}

func TestBurstRespectsPoolMax(t *testing.T) {
	e := StartEnv(t, false)
	cfg := e.ClientConfig()
	cfg.PoolMinIdle, cfg.PoolMax = 1, 4
	var dials atomic.Int32
	cfg.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		time.Sleep(30 * time.Millisecond) // a round trip: the burst arrives while dials are running
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	c := newClient(t, cfg)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := c.DialTCPWait(context.Background(), e.Echo)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			time.Sleep(300 * time.Millisecond)
		}()
	}
	wg.Wait()
	if n := dials.Load(); n > 4 {
		t.Fatalf("a burst of 40 streams opened %d connections, PoolMax is 4", n)
	}
}

// Idle pooled connections must not make a restart wait out the grace period.
func TestShutdownDoesNotWaitForIdleSessions(t *testing.T) {
	e := StartEnv(t, false)
	c := newClient(t, e.ClientConfig())
	echoOnce(t, c, e.Echo, 1<<10)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	e.Srv.Shutdown(ctx)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("shutdown with only idle connections took %v", d)
	}
}

// Running transfers get the grace period, on both carriers.
func TestShutdownLetsStreamsFinish(t *testing.T) {
	for _, udp := range []bool{false, true} {
		e := StartEnv(t, udp)
		cfg := e.ClientConfig()
		if udp {
			cfg.UDPMode = snowlink.UDPForce
		}
		c := newClient(t, cfg)
		if udp {
			waitMode(t, c, "active", 10*time.Second)
		}
		conn, err := c.DialTCPWait(context.Background(), e.Echo)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		done := make(chan struct{})
		go func() { e.Srv.Shutdown(ctx); close(done) }()
		time.Sleep(300 * time.Millisecond)
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		b := make([]byte, 4)
		if _, err := conn.Write([]byte("ping")); err != nil {
			t.Fatalf("udp=%v: %v", udp, err)
		}
		if _, err := io.ReadFull(conn, b); err != nil {
			t.Fatalf("udp=%v: running stream cut by shutdown: %v", udp, err)
		}
		conn.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("udp=%v: shutdown did not end with the last stream", udp)
		}
		cancel()
	}
}

// When new connections cannot be made, streams use the ones that still work
// instead of waiting for the dial to time out.
func TestStuckDialFallsBackToLiveConnection(t *testing.T) {
	e := StartEnv(t, false)
	cfg := e.ClientConfig()
	cfg.PoolMinIdle, cfg.PoolMax = 1, 8
	var stuck atomic.Bool
	cfg.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if stuck.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	c := newClient(t, cfg)
	stuck.Store(true)
	first, err := c.DialTCPWait(context.Background(), e.Echo)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	time.Sleep(700 * time.Millisecond)
	start := time.Now()
	conn, err := c.DialTCPWait(context.Background(), e.Echo)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("new stream waited %v although a live connection was there", d)
	}
}

// A target that ignores half-close and stays silent must not keep its socket
// on the server after the client is gone.
func testTargetReleased(t *testing.T, udp bool) {
	e := StartEnv(t, udp)
	gone := make(chan struct{}, 1)
	target := listenTCP(t, func(c net.Conn) {
		io.WriteString(c, "hi")
		b := make([]byte, 16)
		for {
			if _, err := c.Read(b); err == io.EOF { // half-closed: a push server just keeps going
				for {
					time.Sleep(200 * time.Millisecond)
					if e.Srv.Stats().Streams == 0 {
						gone <- struct{}{}
						return
					}
				}
			} else if err != nil {
				gone <- struct{}{}
				return
			}
		}
	})
	cfg := e.ClientConfig()
	if udp {
		cfg.UDPMode = snowlink.UDPForce
	}
	c := newClient(t, cfg)
	if udp {
		waitMode(t, c, "active", 10*time.Second)
	}
	conn, err := c.DialTCPWait(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 2)); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	select {
	case <-gone:
	case <-time.After(4 * time.Second):
		t.Fatalf("target connection still held: %+v", e.Srv.Stats())
	}
}

func TestTargetReleasedAfterClientCloseTCP(t *testing.T)  { testTargetReleased(t, false) }
func TestTargetReleasedAfterClientCloseQUIC(t *testing.T) { testTargetReleased(t, true) }
