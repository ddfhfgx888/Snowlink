package main

import (
	"encoding/binary"
	"errors"
	"io"
	"log"
	mrand "math/rand/v2"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"
)

// socksDial opens target through a SOCKS5 proxy (no auth, CONNECT).
// Used to drive any proxy client (ours or another protocol's) with the
// same workloads.
func socksDial(proxy, target string) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", proxy, 5*time.Second)
	if err != nil {
		return nil, err
	}
	host, ps, _ := net.SplitHostPort(target)
	port, _ := strconv.Atoi(ps)
	req := []byte{5, 1, 0, 5, 1, 0}
	if ip := net.ParseIP(host).To4(); ip != nil {
		req = append(append(req, 1), ip...)
	} else {
		req = append(append(req, 3, byte(len(host))), host...)
	}
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	if _, err := c.Write(req); err != nil {
		c.Close()
		return nil, err
	}
	rep := make([]byte, 2+10)
	if _, err := io.ReadFull(c, rep); err != nil {
		c.Close()
		return nil, err
	}
	if rep[3] != 0 {
		c.Close()
		return nil, errors.New("socks: connect refused")
	}
	return c, nil
}

func pct(l []time.Duration, p int) time.Duration { return l[len(l)*p/100] }

func socksEcho(proxy, target string, n int) []time.Duration {
	conn, err := socksDial(proxy, target)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	var h [8]byte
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

// runSocks runs one workload through a SOCKS5 proxy.
func runSocks(proxy, w, target string, idle, dur time.Duration, label string) {
	switch w {
	case "down", "multi":
		streams := 1
		if w == "multi" {
			streams = 8
		}
		var wg sync.WaitGroup
		var total int64
		var mu sync.Mutex
		// per-second goodput of the first seconds, to see the ramp
		var secs [64]int64
		start := time.Now()
		for i := 0; i < streams; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				conn, err := socksDial(proxy, target)
				if err != nil {
					log.Print(err)
					return
				}
				defer conn.Close()
				conn.SetReadDeadline(time.Now().Add(dur))
				var h [8]byte
				binary.BigEndian.PutUint64(h[:], 1<<40)
				conn.Write(h[:])
				buf := make([]byte, 256<<10)
				for {
					k, err := conn.Read(buf)
					if k > 0 {
						mu.Lock()
						total += int64(k)
						if s := int(time.Since(start) / time.Second); s < len(secs) {
							secs[s] += int64(k)
						}
						mu.Unlock()
					}
					if err != nil {
						return
					}
				}
			}()
		}
		wg.Wait()
		d := time.Since(start)
		ramp := []float64{}
		for i := 0; i < 5 && i < int(dur/time.Second); i++ {
			ramp = append(ramp, float64(int(float64(secs[i])*8/1e5))/10)
		}
		out(map[string]any{"proxy": label, "test": w, "streams": streams, "mbps": mbps(total, d), "first_secs_mbps": ramp})
	case "loadlat":
		idleLat := socksEcho(proxy, target, 30)
		stop := make(chan struct{})
		var bulk int64
		var bulkStart time.Time
		go func() {
			conn, err := socksDial(proxy, target)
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
		l := socksEcho(proxy, target, 200)
		close(stop)
		bd := time.Since(bulkStart)
		out(map[string]any{"proxy": label, "test": "loadlat", "idle_p50_ms": ms(pct(idleLat, 50)), "load_p50_ms": ms(pct(l, 50)),
			"load_p90_ms": ms(pct(l, 90)), "load_p99_ms": ms(pct(l, 99)), "load_max_ms": ms(l[len(l)-1]),
			"added_p99_ms": ms(pct(l, 99) - pct(idleLat, 50)), "bulk_mbps": mbps(bulk, bd)})
	case "start":
		get := func() (time.Duration, time.Duration) {
			conn, err := socksDial(proxy, target)
			if err != nil {
				log.Fatal(err)
			}
			defer conn.Close()
			return fetch(conn, 2<<20)
		}
		t0, d0 := get() // first request after the proxy client started
		time.Sleep(idle)
		t1, d1 := get()
		t2, d2 := get()
		out(map[string]any{"proxy": label, "test": "start_2MB", "first_ms": ms(d0), "first_ttfb_ms": ms(t0),
			"after_idle_ms": ms(d1), "after_idle_ttfb_ms": ms(t1), "again_ms": ms(d2), "again_ttfb_ms": ms(t2), "idle_s": idle.Seconds()})
	case "burst", "mixed":
		// Short transfers separated by idle gaps (a token-bucket policer refills
		// its burst allowance in between). "mixed" runs one long download in the
		// background at the same time: the case "TCP carries the long flow, UDP
		// the short bursts" is meant for.
		stop := make(chan struct{})
		var bulk int64
		var bulkStart time.Time
		var bwg sync.WaitGroup
		if w == "mixed" {
			bwg.Add(1)
			go func() {
				defer bwg.Done()
				conn, err := socksDial(proxy, target)
				if err != nil {
					return
				}
				defer conn.Close()
				var h [8]byte
				binary.BigEndian.PutUint64(h[:], 1<<40)
				conn.Write(h[:])
				buf := make([]byte, 256<<10)
				bulkStart = time.Now()
				go func() { <-stop; conn.Close() }()
				for {
					k, err := conn.Read(buf)
					bulk += int64(k)
					if err != nil {
						return
					}
				}
			}()
			time.Sleep(3 * time.Second)
		}
		res := map[string]any{"proxy": label, "test": w}
		for _, size := range []int64{256 << 10, 1 << 20, 4 << 20} {
			var l []float64
			for i := 0; i < 5; i++ {
				time.Sleep(2 * time.Second)
				conn, err := socksDial(proxy, target)
				if err != nil {
					log.Print(err)
					continue
				}
				_, d := fetch(conn, size)
				conn.Close()
				l = append(l, ms(d))
			}
			sort.Float64s(l)
			if len(l) > 0 {
				res[strconv.Itoa(int(size>>10))+"K_median_ms"] = l[len(l)/2]
				res[strconv.Itoa(int(size>>10))+"K_max_ms"] = l[len(l)-1]
			}
		}
		if w == "mixed" {
			close(stop)
			bwg.Wait()
			res["bulk_mbps"] = mbps(bulk, time.Since(bulkStart))
		}
		out(res)
	case "page":
		var times []float64
		for round := 0; round < 9; round++ {
			time.Sleep(300 * time.Millisecond)
			start := time.Now()
			var wg sync.WaitGroup
			for i := 0; i < 30; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					conn, err := socksDial(proxy, target)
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
		first := times[0]
		sort.Float64s(times)
		out(map[string]any{"proxy": label, "test": "page_30obj", "median_ms": times[len(times)/2], "first_ms": first, "max_ms": times[len(times)-1]})
	}
}
