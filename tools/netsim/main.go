//go:build linux

// Command netsim is a user-space, packet-level network emulator for hosts
// without sch_netem. It bridges two TUN devices that live in two network
// namespaces and applies, per direction: random or Gilbert-Elliott loss, a
// rate shaper with a finite tail-drop buffer, a UDP-only or all-traffic
// token-bucket policer, and a fixed one-way delay (with optional jitter that
// preserves order). Parameters can be changed at runtime over HTTP.
//
//	netsim -a cli:tun0 -b srv:tun0 -delay 66.5ms -ctl 127.0.0.1:7070
//	curl '127.0.0.1:7070/set?dir=both&loss=0.01'
//
// Linux only; needs root (setns + /dev/net/tun).
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Params of one direction.
type Params struct {
	Delay      time.Duration `json:"delay"`
	Jitter     time.Duration `json:"jitter"`
	Loss       float64       `json:"loss"`        // random loss probability
	GEpGB      float64       `json:"ge_p_gb"`     // Gilbert-Elliott: P(good->bad)
	GEpBG      float64       `json:"ge_p_bg"`     // P(bad->good)
	GELossBad  float64       `json:"ge_loss_bad"` // loss in bad state
	RateMbps   float64       `json:"rate_mbps"`   // 0 = unlimited
	BufBytes   int           `json:"buf_bytes"`   // shaper queue, default 1 BDP-ish
	PoliceMbps float64       `json:"police_mbps"` // 0 = off
	PoliceUDP  bool          `json:"police_udp_only"`
	BlackUDP   bool          `json:"blackhole_udp"`
	Burst      int           `json:"police_burst"`
}

type counters struct {
	Pkts, Bytes, Dropped, Policed, Lost, Queued atomic.Uint64
}

type pkt struct {
	b   []byte
	due time.Time
}

type dir struct {
	name string
	mu   sync.Mutex
	p    Params
	in   int
	out  int
	c    counters

	// shaper / policer / GE state
	nextDepart time.Time
	tokens     float64
	tokAt      time.Time
	bad        bool
	lastDue    time.Time

	q    chan pkt
	pool sync.Pool
}

func openTun(nsName, dev string) (int, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	orig, err := unix.Open("/proc/self/ns/net", unix.O_RDONLY, 0)
	if err != nil {
		return -1, err
	}
	defer unix.Close(orig)
	ns, err := unix.Open("/var/run/netns/"+nsName, unix.O_RDONLY, 0)
	if err != nil {
		return -1, err
	}
	defer unix.Close(ns)
	if err := unix.Setns(ns, unix.CLONE_NEWNET); err != nil {
		return -1, err
	}
	defer unix.Setns(orig, unix.CLONE_NEWNET)
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR, 0)
	if err != nil {
		return -1, err
	}
	var req [unix.IFNAMSIZ + 64]byte
	copy(req[:], dev)
	*(*uint16)(unsafe.Pointer(&req[unix.IFNAMSIZ])) = unix.IFF_TUN | unix.IFF_NO_PI
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.TUNSETIFF), uintptr(unsafe.Pointer(&req[0]))); e != 0 {
		unix.Close(fd)
		return -1, e
	}
	return fd, nil
}

func isUDP(b []byte) bool {
	if len(b) < 20 {
		return false
	}
	switch b[0] >> 4 {
	case 4:
		return b[9] == 17
	case 6:
		return len(b) > 40 && b[6] == 17
	}
	return false
}

// admit decides drop/delay for one packet; returns due time and ok.
func (d *dir) admit(b []byte, now time.Time) (time.Time, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := &d.p
	n := len(b)
	udp := isUDP(b)
	if p.BlackUDP && udp {
		d.c.Dropped.Add(1)
		return time.Time{}, false
	}
	// loss
	if p.GEpGB > 0 {
		if d.bad {
			if rand.Float64() < p.GEpBG {
				d.bad = false
			}
		} else if rand.Float64() < p.GEpGB {
			d.bad = true
		}
		if d.bad && rand.Float64() < p.GELossBad {
			d.c.Lost.Add(1)
			return time.Time{}, false
		}
	} else if p.Loss > 0 && rand.Float64() < p.Loss {
		d.c.Lost.Add(1)
		return time.Time{}, false
	}
	// policer: token bucket, drops without queueing (RTT does not grow)
	if p.PoliceMbps > 0 && (!p.PoliceUDP || udp) {
		rate := p.PoliceMbps * 1e6 / 8
		burst := float64(p.Burst)
		if burst == 0 {
			burst = rate * 0.05 // 50 ms of tokens
		}
		if d.tokAt.IsZero() {
			d.tokens = burst
		} else {
			d.tokens += rate * now.Sub(d.tokAt).Seconds()
			if d.tokens > burst {
				d.tokens = burst
			}
		}
		d.tokAt = now
		if d.tokens < float64(n) {
			d.c.Policed.Add(1)
			return time.Time{}, false
		}
		d.tokens -= float64(n)
	}
	depart := now
	// shaper: serialisation at RateMbps with a tail-drop queue (RTT grows with queue)
	if p.RateMbps > 0 {
		rate := p.RateMbps * 1e6 / 8
		if d.nextDepart.Before(now) {
			d.nextDepart = now
		}
		backlog := d.nextDepart.Sub(now).Seconds() * rate
		buf := p.BufBytes
		if buf == 0 {
			buf = 5 << 20
		}
		if backlog+float64(n) > float64(buf) {
			d.c.Dropped.Add(1)
			return time.Time{}, false
		}
		d.nextDepart = d.nextDepart.Add(time.Duration(float64(n) / rate * 1e9))
		depart = d.nextDepart
	}
	due := depart.Add(p.Delay)
	if p.Jitter > 0 {
		due = due.Add(time.Duration((rand.Float64()*2 - 1) * float64(p.Jitter)))
	}
	if due.Before(d.lastDue) { // keep order
		due = d.lastDue
	}
	d.lastDue = due
	return due, true
}

func (d *dir) reader() {
	for {
		bp := d.pool.Get().(*[]byte)
		b := *bp
		n, err := unix.Read(d.in, b[:cap(b)])
		if err != nil {
			if err == unix.EINTR || err == unix.EAGAIN {
				d.pool.Put(bp)
				continue
			}
			log.Fatalf("%s read: %v", d.name, err)
		}
		d.c.Pkts.Add(1)
		d.c.Bytes.Add(uint64(n))
		due, ok := d.admit(b[:n], time.Now())
		if !ok {
			d.pool.Put(bp)
			continue
		}
		d.q <- pkt{b: b[:n], due: due}
	}
}

func (d *dir) writer() {
	for p := range d.q {
		if w := time.Until(p.due); w > 0 {
			sleepPrecise(w)
		}
		unix.Write(d.out, p.b)
		b := p.b[:cap(p.b)]
		d.pool.Put(&b)
	}
}

// sleepPrecise sleeps with sub-millisecond accuracy for short waits.
func sleepPrecise(d time.Duration) {
	end := time.Now().Add(d)
	if d > 2*time.Millisecond {
		time.Sleep(d - time.Millisecond)
	}
	for time.Now().Before(end) {
		runtime.Gosched()
	}
}

func main() {
	a := flag.String("a", "cli:tun0", "netns:dev of side A (client)")
	b := flag.String("b", "srv:tun0", "netns:dev of side B (server)")
	delay := flag.Duration("delay", 66500*time.Microsecond, "one-way delay each direction")
	ctl := flag.String("ctl", "127.0.0.1:7070", "HTTP control address")
	flag.Parse()
	fa, err := openSide(*a)
	if err != nil {
		log.Fatal(err)
	}
	fb, err := openSide(*b)
	if err != nil {
		log.Fatal(err)
	}
	mk := func(name string, in, out int) *dir {
		d := &dir{name: name, in: in, out: out, p: Params{Delay: *delay}, q: make(chan pkt, 1<<16)}
		d.pool.New = func() any { b := make([]byte, 65536); return &b }
		return d
	}
	up := mk("up", fa, fb)     // client -> server
	down := mk("down", fb, fa) // server -> client
	dirs := map[string]*dir{"up": up, "down": down}
	for _, d := range dirs {
		go d.reader()
		go d.writer()
	}
	http.HandleFunc("/set", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		which := q.Get("dir")
		var targets []*dir
		switch which {
		case "up":
			targets = []*dir{up}
		case "down":
			targets = []*dir{down}
		default:
			targets = []*dir{up, down}
		}
		for _, d := range targets {
			d.mu.Lock()
			if err := apply(&d.p, q); err != nil {
				d.mu.Unlock()
				http.Error(w, err.Error(), 400)
				return
			}
			d.tokAt = time.Time{}
			d.mu.Unlock()
		}
		fmt.Fprintln(w, "ok")
	})
	http.HandleFunc("/reset", func(w http.ResponseWriter, r *http.Request) {
		for _, d := range dirs {
			d.mu.Lock()
			d.p = Params{Delay: *delay}
			d.mu.Unlock()
		}
		fmt.Fprintln(w, "ok")
	})
	http.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{}
		for k, d := range dirs {
			d.mu.Lock()
			p := d.p
			d.mu.Unlock()
			out[k] = map[string]any{"params": p, "pkts": d.c.Pkts.Load(), "bytes": d.c.Bytes.Load(),
				"lost": d.c.Lost.Load(), "dropped": d.c.Dropped.Load(), "policed": d.c.Policed.Load()}
		}
		json.NewEncoder(w).Encode(out)
	})
	log.Printf("netsim %s <-> %s delay %v, control on %s", *a, *b, *delay, *ctl)
	log.Fatal(http.ListenAndServe(*ctl, nil))
}

func openSide(s string) (int, error) {
	ns, dev, ok := strings.Cut(s, ":")
	if !ok {
		return -1, fmt.Errorf("bad side %q", s)
	}
	fd, err := openTun(ns, dev)
	if err != nil {
		return -1, fmt.Errorf("open %s: %w", s, err)
	}
	return fd, nil
}

func apply(p *Params, q map[string][]string) error {
	get := func(k string) (string, bool) {
		v, ok := q[k]
		if !ok || len(v) == 0 {
			return "", false
		}
		return v[0], true
	}
	f := func(k string, dst *float64) error {
		if v, ok := get(k); ok {
			x, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
			*dst = x
		}
		return nil
	}
	d := func(k string, dst *time.Duration) error {
		if v, ok := get(k); ok {
			x, err := time.ParseDuration(v)
			if err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
			*dst = x
		}
		return nil
	}
	bl := func(k string, dst *bool) {
		if v, ok := get(k); ok {
			*dst = v == "1" || v == "true"
		}
	}
	for _, e := range []error{d("delay", &p.Delay), d("jitter", &p.Jitter), f("loss", &p.Loss), f("ge_p_gb", &p.GEpGB),
		f("ge_p_bg", &p.GEpBG), f("ge_loss_bad", &p.GELossBad), f("rate", &p.RateMbps), f("police", &p.PoliceMbps)} {
		if e != nil {
			return e
		}
	}
	if v, ok := get("buf"); ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return err
		}
		p.BufBytes = n
	}
	if v, ok := get("burst"); ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return err
		}
		p.Burst = n
	}
	bl("police_udp", &p.PoliceUDP)
	bl("blackhole_udp", &p.BlackUDP)
	return nil
}

var _ = os.Getpid
