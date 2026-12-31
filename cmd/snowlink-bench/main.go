// Command snowlink-bench drives the benchmark matrix (protocol-spec v0.3 §11.4).
//
//	snowlink-bench source -l 10.77.1.1:9000          # target: "N bytes" or echo (N=0)
//	snowlink-bench cover  -l 127.0.0.1:8080          # TLS cover site
//	snowlink-bench raw    -t 10.77.1.1:9000 -n 200M  # direct TCP baseline
//	snowlink-bench client -uri ... -t 10.77.1.1:9000 -w down,loadlat,start,page
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	snowlink "snowlink.local/api"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: snowlink-bench source|cover|raw|client ...")
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	listen := fs.String("l", "", "listen")
	target := fs.String("t", "", "target host:port (source)")
	size := fs.String("n", "200M", "bytes")
	uri := fs.String("uri", "", "snowlink uri")
	work := fs.String("w", "down", "workloads")
	udpmode := fs.String("udpmode", "off", "off|auto|force")
	cc := fs.String("cc", "stable", "stable|aggressive")
	up := fs.Int("up", 0, "aggressive up Mbps")
	down := fs.Int("down", 0, "aggressive down Mbps")
	idle := fs.Duration("idle", 30*time.Second, "idle before warm start test")
	dur := fs.Duration("dur", 0, "run 'down' for this long instead of -n bytes")
	nowarm := fs.Bool("nowarm", false, "disable connection warm-up")
	warm := fs.Bool("warm", false, "enable connection warm-up (2 MiB per new connection)")
	nohedge := fs.Bool("nohedge", false, "disable hedged open")
	socks := fs.String("s", "127.0.0.1:1080", "socks mode: SOCKS5 proxy address")
	label := fs.String("label", "", "socks mode: name of the proxy under test")
	fs.Parse(os.Args[2:])
	switch os.Args[1] {
	case "source":
		source(*listen)
	case "cover":
		cover(*listen)
	case "raw":
		n := parseSize(*size)
		start := time.Now()
		c, err := net.Dial("tcp", *target)
		if err != nil {
			log.Fatal(err)
		}
		ttfb, d := fetch(c, n)
		out(map[string]any{"test": "raw_down", "bytes": n, "mbps": mbps(n, d), "ttfb_ms": ms(ttfb), "total_ms": ms(time.Since(start))})
	case "socks":
		d := *dur
		if d == 0 {
			d = 12 * time.Second
		}
		for _, w := range strings.Split(*work, ",") {
			runSocks(*socks, w, *target, *idle, d, *label)
		}
	case "client":
		cfg, err := snowlink.ParseURI(*uri)
		if err != nil {
			log.Fatal(err)
		}
		switch *udpmode {
		case "auto":
			cfg.UDPMode = snowlink.UDPAuto
		case "force":
			cfg.UDPMode = snowlink.UDPForce
		default:
			cfg.UDPMode = snowlink.UDPOff
		}
		_ = cc
		cfg.UpMbps, cfg.DownMbps = *up, *down
		if *nowarm {
			cfg.WarmupBytes = -1
		}
		if *warm {
			cfg.WarmupBytes = 2 << 20
		}
		cfg.Hedge = !*nohedge
		if os.Getenv("BENCH_LOG") != "" {
			cfg.Logf = log.Printf
		}
		for _, w := range strings.Split(*work, ",") {
			runWork(cfg, w, *target, parseSize(*size), *idle, *dur)
		}
	}
}

func parseSize(s string) int64 {
	mul := int64(1)
	switch {
	case strings.HasSuffix(s, "G"):
		mul, s = 1<<30, s[:len(s)-1]
	case strings.HasSuffix(s, "M"):
		mul, s = 1<<20, s[:len(s)-1]
	case strings.HasSuffix(s, "K"):
		mul, s = 1<<10, s[:len(s)-1]
	}
	n, _ := strconv.ParseInt(s, 10, 64)
	return n * mul
}

func mbps(n int64, d time.Duration) float64 { return float64(n) * 8 / d.Seconds() / 1e6 }
func ms(d time.Duration) float64            { return float64(d.Microseconds()) / 1000 }
func out(m map[string]any) {
	b, _ := json.Marshal(m)
	fmt.Println(string(b))
}

// ---- target ----

func source(addr string) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	go udpEcho(addr)
	buf := make([]byte, 256<<10)
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go func() {
			defer c.Close()
			var h [8]byte
			for {
				if _, err := io.ReadFull(c, h[:]); err != nil {
					return
				}
				n := int64(binary.BigEndian.Uint64(h[:]))
				if n == 0 { // echo mode for the rest of the connection
					io.Copy(c, c)
					return
				}
				for n > 0 {
					k := int64(len(buf))
					if k > n {
						k = n
					}
					if _, err := c.Write(buf[:k]); err != nil {
						return
					}
					n -= k
				}
			}
		}()
	}
}

func udpEcho(addr string) {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return
	}
	b := make([]byte, 65535)
	for {
		n, a, err := pc.ReadFrom(b)
		if err != nil {
			return
		}
		pc.WriteTo(b[:n], a)
	}
}

func cover(addr string) {
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "www.example.com"}, DNSNames: []string{"www.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	srv := &http.Server{Addr: addr, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>cover</html>") }),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}}}
	log.Fatal(srv.ListenAndServeTLS("", ""))
}

// fetch requests n bytes on c and drains them; returns TTFB and total time.
func fetch(c net.Conn, n int64) (time.Duration, time.Duration) {
	var h [8]byte
	binary.BigEndian.PutUint64(h[:], uint64(n))
	start := time.Now()
	c.Write(h[:])
	buf := make([]byte, 256<<10)
	var got int64
	var ttfb time.Duration
	for got < n {
		k, err := c.Read(buf)
		if k > 0 && ttfb == 0 {
			ttfb = time.Since(start)
		}
		got += int64(k)
		if err != nil {
			break
		}
	}
	if got < n {
		log.Printf("short read %d/%d", got, n)
	}
	return ttfb, time.Since(start)
}

// ---- client workloads ----

func newClient(cfg snowlink.ClientConfig) (*snowlink.Client, time.Duration) {
	c, err := snowlink.NewClient(cfg)
	if err != nil {
		log.Fatal(err)
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := c.Start(ctx); err != nil {
		log.Fatal(err)
	}
	return c, time.Since(start)
}

func waitUDP(c *snowlink.Client, cfg snowlink.ClientConfig) string {
	if cfg.UDPMode == snowlink.UDPOff {
		return "off"
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		h := c.Health()
		for _, x := range h {
			if x.UDPState == "active" || (cfg.UDPMode == snowlink.UDPAuto && x.UDPState == "tcp_only" && !x.NextProbe.IsZero() && x.NextProbe.After(time.Now().Add(30*time.Second))) {
				return x.UDPState
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return c.Health()[0].UDPState
}

func runWork(cfg snowlink.ClientConfig, w, target string, n int64, idle, dur time.Duration) {
	switch w {
	case "down", "multi":
		c, _ := newClient(cfg)
		defer c.Close()
		us := waitUDP(c, cfg)
		streams := 1
		if w == "multi" {
			streams = 8
		}
		var wg sync.WaitGroup
		start := time.Now()
		var ticked atomic.Int64
		tickDone := make(chan struct{})
		var sampler sync.WaitGroup
		var series []float64
		if os.Getenv("BENCH_TICK") != "" {
			sampler.Add(1)
			go func() {
				defer sampler.Done()
				t := time.NewTicker(time.Second)
				defer t.Stop()
				var last int64
				at := start
				for {
					select {
					case <-tickDone:
						return
					case <-t.C:
						n := ticked.Load()
						now := time.Now()
						series = append(series, mbps(n-last, now.Sub(at)))
						last, at = n, now
					}
				}
			}()
		}
		var total int64
		var mu sync.Mutex
		for i := 0; i < streams; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				conn, err := c.DialTCP(context.Background(), target)
				if err != nil {
					log.Print(err)
					return
				}
				defer conn.Close()
				per := n / int64(streams)
				if dur > 0 {
					per = 1 << 40
					conn.SetReadDeadline(time.Now().Add(dur))
				}
				var h [8]byte
				binary.BigEndian.PutUint64(h[:], uint64(per))
				conn.Write(h[:])
				k, _ := io.Copy(tickWriter{&ticked}, io.LimitReader(conn, per))
				mu.Lock()
				total += k
				mu.Unlock()
			}()
		}
		wg.Wait()
		d := time.Since(start)
		close(tickDone)
		sampler.Wait()
		st := c.Stats()
		result := map[string]any{"test": w, "streams": streams, "bytes": total, "mbps": mbps(total, d), "udp": us, "mode": st.Mode, "cc": st.Congestion}
		if len(series) > 0 {
			var peak, tail float64
			for _, rate := range series {
				peak = max(peak, rate)
			}
			result["peak_mbps"] = peak
			if len(series) >= 5 {
				for _, rate := range series[len(series)-5:] {
					tail += rate
				}
				result["last_5s_mbps"] = tail / 5
			}
			fmt.Fprintln(os.Stderr, "per-second Mbit/s:", series)
		}
		out(result)
	case "udpping":
		// one UDP association, a 200-byte echo every 20 ms (a game/voice-like
		// flow); reports delivery and round-trip percentiles
		c, _ := newClient(cfg)
		defer c.Close()
		us := waitUDP(c, cfg)
		u, err := c.ListenUDP(context.Background())
		if err != nil {
			log.Fatal(err)
		}
		defer u.Close()
		d := dur
		if d == 0 {
			d = 15 * time.Second
		}
		n := int(d / (20 * time.Millisecond))
		sent := make([]time.Time, n)
		rtts := make([]time.Duration, 0, n)
		var rmu sync.Mutex
		go func() {
			b := make([]byte, 2048)
			for {
				k, _, err := u.ReadFrom(b)
				if err != nil {
					return
				}
				if k < 4 {
					continue
				}
				i := int(binary.BigEndian.Uint32(b))
				rmu.Lock()
				if i < n && !sent[i].IsZero() {
					rtts = append(rtts, time.Since(sent[i]))
					sent[i] = time.Time{}
				}
				rmu.Unlock()
			}
		}()
		msg := make([]byte, 200)
		for i := 0; i < n; i++ {
			binary.BigEndian.PutUint32(msg, uint32(i))
			rmu.Lock()
			sent[i] = time.Now()
			rmu.Unlock()
			u.WriteTo(msg, target)
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(3 * time.Second)
		rmu.Lock()
		got := append([]time.Duration(nil), rtts...)
		rmu.Unlock()
		sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
		pct := func(q float64) float64 {
			if len(got) == 0 {
				return -1
			}
			return ms(got[min(len(got)-1, int(q*float64(len(got))))])
		}
		late := 0
		for _, r := range got {
			if r > 2*got[0]+100*time.Millisecond {
				late++
			}
		}
		out(map[string]any{"test": "udpping", "udp": us, "sent": n, "delivered_pct": 100 * float64(len(got)) / float64(n),
			"p50_ms": pct(0.5), "p90_ms": pct(0.9), "p99_ms": pct(0.99), "max_ms": pct(1), "late_pct": 100 * float64(late) / float64(n)})
	case "loadlat", "loadlat_pool":
		if w == "loadlat" { // worst case: everything shares one TLS connection
			cfg.PoolMax = 1
			cfg.PoolMinIdle = 1
		}
		c, _ := newClient(cfg)
		defer c.Close()
		us := waitUDP(c, cfg)
		idleLat := echoLat(c, target, 30, nil)
		stop := make(chan struct{})
		var bulk int64
		var bulkStart time.Time
		go func() {
			conn, err := c.DialTCP(context.Background(), target)
			if err != nil {
				return
			}
			defer conn.Close()
			var h [8]byte
			binary.BigEndian.PutUint64(h[:], 1<<40)
			conn.Write(h[:])
			buf := make([]byte, 256<<10)
			bulkStart = time.Now()
			for {
				select {
				case <-stop:
					return
				default:
				}
				k, err := conn.Read(buf)
				bulk += int64(k)
				if err != nil {
					return
				}
			}
		}()
		time.Sleep(3 * time.Second)
		loadLat := echoLat(c, target, 100, nil)
		close(stop)
		bd := time.Since(bulkStart)
		out(map[string]any{"test": w, "udp": us, "idle_p50_ms": ms(idleLat[len(idleLat)/2]), "load_p50_ms": ms(loadLat[len(loadLat)/2]),
			"load_p99_ms": ms(loadLat[len(loadLat)*99/100]), "added_p99_ms": ms(loadLat[len(loadLat)*99/100] - idleLat[len(idleLat)/2]), "bulk_mbps": mbps(bulk, bd)})
	case "start":
		// cold: brand-new client, first 2 MB (includes TCP+TLS handshake)
		coldStart := time.Now()
		c, hs := newClient(cfg)
		conn, err := c.DialTCP(context.Background(), target)
		if err != nil {
			log.Fatal(err)
		}
		ttfbC, dC := fetch(conn, 2<<20)
		cold := time.Since(coldStart)
		conn.Close()
		us := waitUDP(c, cfg)
		// warm: pool already connected, but idle for `idle`
		time.Sleep(idle)
		conn, _ = c.DialTCP(context.Background(), target)
		ttfbW, dW := fetch(conn, 2<<20)
		conn.Close()
		// continuous: immediately again on a warm, recently used pool
		conn, _ = c.DialTCP(context.Background(), target)
		ttfbH, dH := fetch(conn, 2<<20)
		conn.Close()
		c.Close()
		out(map[string]any{"test": "start_2MB", "udp": us, "cold_handshake_ms": ms(hs), "cold_total_ms": ms(cold), "cold_fetch_ms": ms(dC), "cold_ttfb_ms": ms(ttfbC),
			"warm_after_idle_ms": ms(dW), "warm_ttfb_ms": ms(ttfbW), "idle_s": idle.Seconds(), "hot_ms": ms(dH), "hot_ttfb_ms": ms(ttfbH)})
	case "page":
		c, _ := newClient(cfg)
		defer c.Close()
		us := waitUDP(c, cfg)
		time.Sleep(time.Second)
		var times []float64
		for round := 0; round < 9; round++ {
			time.Sleep(300 * time.Millisecond)
			start := time.Now()
			var wg sync.WaitGroup
			for i := 0; i < 30; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					conn, err := c.DialTCP(context.Background(), target)
					if err != nil {
						return
					}
					defer conn.Close()
					fetch(conn, int64(10<<10+mrand.IntN(190<<10)))
				}()
			}
			wg.Wait()
			times = append(times, ms(time.Since(start)))
		}
		sort.Float64s(times)
		st := c.Stats()
		out(map[string]any{"test": "page_30obj", "udp": us, "median_ms": times[len(times)/2], "all_ms": times, "hedges": st.Hedges, "hedge_wins": st.HedgeWins})
	}
}

func echoLat(c *snowlink.Client, target string, n int, _ any) []time.Duration {
	conn, err := c.DialTCP(context.Background(), target)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	var h [8]byte // N=0: echo mode
	conn.Write(h[:])
	buf := make([]byte, 64)
	var lat []time.Duration
	for i := 0; i < n; i++ {
		s := time.Now()
		conn.Write(buf)
		if _, err := io.ReadFull(conn, buf); err != nil {
			log.Fatal(err)
		}
		lat = append(lat, time.Since(s))
		time.Sleep(time.Duration(10+mrand.IntN(20)) * time.Millisecond)
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	return lat
}

type tickWriter struct{ n *atomic.Int64 }

func (t tickWriter) Write(p []byte) (int, error) { t.n.Add(int64(len(p))); return len(p), nil }
