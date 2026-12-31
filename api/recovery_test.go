package snowlink

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"snowlink.local/core/cc"
	"snowlink.local/core/frame"
	"snowlink.local/core/mux"
	"snowlink.local/core/qcarrier"
)

func addIdleSession(t *testing.T, p *path) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { b.Close() })
	s := mux.NewSession(a, mux.Config{Client: true})
	t.Cleanup(func() { s.Close() })
	p.sessions = append(p.sessions, &psess{s: s, raw: a})
}

func TestSilentPortReusesLiveStandby(t *testing.T) {
	c := &Client{cfg: ClientConfig{PoolMax: 4, StreamsPerConn: 64}}
	dead, live := newPath(c, "127.0.0.1", 1), newPath(c, "127.0.0.1", 2)
	c.paths, c.active = []*path{dead, live}, dead
	addIdleSession(t, live)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := c.pickPath(ctx)
	if err != nil || got != live || c.active != live {
		t.Fatalf("failed to reuse live standby: %v", err)
	}
}

func TestSilentPortRacesAlternate(t *testing.T) {
	// Neither port is live. Keep the primary dial pending until the backup
	// is attempted, without opening any sockets.
	backup := make(chan struct{})
	c, err := NewClient(ClientConfig{
		Server: "127.0.0.1", SNI: "example.com", Ports: []int{1, 2}, Key: GenerateKey(),
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr == "127.0.0.1:2" {
				close(backup)
			} else {
				select {
				case <-backup:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, errors.New("unavailable")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.active = c.paths[0]
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := c.pickPath(ctx); !errors.Is(err, ErrNoPath) {
		t.Fatalf("expected both paths to fail before the deadline, got %v", err)
	}
	select {
	case <-backup:
	default:
		t.Fatal("alternate port never tried")
	}
}

func TestParallelOpensUseIdleSessions(t *testing.T) {
	const streams = 8
	c := &Client{cfg: ClientConfig{PoolMax: streams, StreamsPerConn: 64}}
	p := newPath(c, "127.0.0.1", 1)
	for range streams {
		addIdleSession(t, p)
	}
	start := make(chan struct{})
	results := make(chan any, streams)
	for range streams {
		go func() {
			<-start
			_, owner, err := p.openTCPStream(context.Background(), frame.KindTCP, "example.com:443", nil, 0)
			if err != nil {
				t.Error(err)
			}
			results <- owner
		}()
	}
	close(start)
	owners := make(map[any]bool)
	for range streams {
		owners[<-results] = true
	}
	if len(owners) != streams {
		t.Fatalf("%d opens used only %d idle sessions", streams, len(owners))
	}
}

func TestUDPReprobeDiscardsOldMeasurements(t *testing.T) {
	u := &udpCtl{state: udpProbing, gen: 2, policed: true, ackStall: true, capped: true,
		plateau: 1e6, loss: 0.4, ref: 1e8, tcpRef: 1e7, backoff: time.Minute}
	s := qcarrier.Stats{Sample: cc.Sample{Dur: time.Second, SentBytes: 2e6, AckBytes: 1e6, LostBytes: 1e6}, Capped: true}
	for range 10 {
		u.onStats(nil, 2, s)
	}
	u.resetMeasurementsLocked()
	u.onStats(nil, 1, s) // late stats from a draining connection
	if u.policed || u.capped || u.ackStall || u.plateau != 0 || u.loss != 0 || u.ref != 0 ||
		u.tcpRef != 0 || u.lastSample.AckBytes != 0 || !u.lastStats.IsZero() || u.backoff != time.Minute {
		t.Fatal("new probe inherited stale state or lost its backoff")
	}
	if ok, _ := u.det.Policed(); ok {
		t.Fatal("new probe inherited the old rate limit")
	}
}

func TestUDPFirstSendAfterIdle(t *testing.T) {
	u := new(udpCtl)
	now := time.Now()
	u.ackStalledLocked(now, 100, 100, time.Second)
	now = now.Add(time.Minute)
	if u.ackStalledLocked(now, 100, 200, time.Second) {
		t.Fatal("idle period counted as a stall")
	}
	if !u.ackStalledLocked(now.Add(2*time.Second), 100, 300, time.Second) {
		t.Fatal("persistent lack of ACKs missed")
	}
	if u.ackStalledLocked(now.Add(3*time.Second), 300, 400, time.Second) {
		t.Fatal("progress did not clear the stall")
	}
}

func TestAutoDefersProbeDuringBulk(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Client{ctx: ctx, cfg: ClientConfig{UDPPorts: []int{443}}, udpMode: UDPAuto}
	p := newPath(c, "127.0.0.1", 443)
	u := p.udp
	u.nextProbe = time.Now().Add(-time.Second)
	u.tick(true, 130*time.Millisecond, true)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.state != udpTCPOnly || u.gen != 0 {
		t.Fatal("auto probe competed with a bulk transfer")
	}
}
