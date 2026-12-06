// Command snowlink-socks is a minimal SOCKS5 client used for testing and
// benchmarks. Real clients (routing, TUN, UI) live in client/.
//
//	snowlink-socks -uri 'snowlink://...' -listen 127.0.0.1:1080
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"time"

	snowlink "snowlink.local/api"
)

func main() {
	uri := flag.String("uri", "", "snowlink:// URI")
	listen := flag.String("listen", "127.0.0.1:1080", "SOCKS5 listen address")
	udpmode := flag.String("udpmode", "", "override udp mode: off|auto|force")
	verbose := flag.Bool("v", false, "log")
	nowarm := flag.Bool("nowarm", false, "disable connection warm-up")
	warm := flag.Bool("warm", false, "enable connection warm-up (2 MiB per new connection)")
	split := flag.Bool("split", false, "keep a rate-limited UDP path for UDP associations (UDPSplit)")
	flag.Parse()
	cfg, err := snowlink.ParseURI(*uri)
	if err != nil {
		log.Fatal(err)
	}
	switch *udpmode {
	case "off":
		cfg.UDPMode = snowlink.UDPOff
	case "force":
		cfg.UDPMode = snowlink.UDPForce
	case "auto":
		cfg.UDPMode = snowlink.UDPAuto
	}
	if *verbose {
		cfg.Logf = log.Printf
	}
	if *nowarm {
		cfg.WarmupBytes = -1
	}
	if *warm {
		cfg.WarmupBytes = 2 << 20
	}
	if *split {
		cfg.UDPSplit = true
	}
	c, err := snowlink.NewClient(cfg)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := c.Start(ctx); err != nil {
		log.Printf("start: %v (will retry on demand)", err)
	}
	cancel()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("socks5 on %s", ln.Addr())
	for {
		conn, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go handle(c, conn)
	}
}

func handle(c *snowlink.Client, conn net.Conn) {
	defer conn.Close()
	target, err := socksHandshake(conn)
	if err != nil {
		return
	}
	up, err := c.DialTCP(context.Background(), target)
	if err != nil {
		conn.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer up.Close()
	// optimistic: reply success immediately, errors show up as a closed connection
	conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	done := make(chan struct{})
	go func() {
		io.Copy(up, conn)
		if cw, ok := up.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
		close(done)
	}()
	io.Copy(conn, up)
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.CloseWrite()
	}
	<-done
}

func socksHandshake(c net.Conn) (string, error) {
	c.SetDeadline(time.Now().Add(15 * time.Second))
	defer c.SetDeadline(time.Time{})
	b := make([]byte, 262)
	if _, err := io.ReadFull(c, b[:2]); err != nil || b[0] != 5 {
		return "", errors.New("not socks5")
	}
	if _, err := io.ReadFull(c, b[:b[1]]); err != nil {
		return "", err
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return "", err
	}
	if _, err := io.ReadFull(c, b[:4]); err != nil || b[0] != 5 || b[1] != 1 {
		return "", errors.New("only CONNECT")
	}
	var host string
	switch b[3] {
	case 1:
		if _, err := io.ReadFull(c, b[:4]); err != nil {
			return "", err
		}
		host = net.IP(b[:4]).String()
	case 4:
		if _, err := io.ReadFull(c, b[:16]); err != nil {
			return "", err
		}
		host = net.IP(b[:16]).String()
	case 3:
		if _, err := io.ReadFull(c, b[:1]); err != nil {
			return "", err
		}
		l := int(b[0])
		if l == 0 {
			return "", errors.New("empty domain")
		}
		if _, err := io.ReadFull(c, b[:l]); err != nil {
			return "", err
		}
		host = string(b[:l])
	default:
		return "", fmt.Errorf("atyp %d", b[3])
	}
	if _, err := io.ReadFull(c, b[:2]); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(b[:2])))), nil
}
