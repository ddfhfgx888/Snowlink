package qcarrier

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"testing"
	"time"

	"github.com/apernet/quic-go"

	"snowlink.local/core/auth"
	"snowlink.local/core/frame"
	"snowlink.local/core/tlsx"
)

func TestWithinSkewNoOverflow(t *testing.T) {
	now := int64(1700000000)
	if !withinSkew(uint64(now), now, 120) {
		t.Fatal("exact match rejected")
	}
	if !withinSkew(uint64(now+120), now, 120) || !withinSkew(uint64(now-120), now, 120) {
		t.Fatal("boundary skew rejected")
	}
	if withinSkew(uint64(now+121), now, 120) || withinSkew(uint64(now-121), now, 120) {
		t.Fatal("out-of-window skew accepted")
	}
	// Overflow edge cases: MaxUint64, MinInt64 bit pattern, 0.
	if withinSkew(math.MaxUint64, now, 120) {
		t.Fatal("MaxUint64 accepted")
	}
	if withinSkew(1<<63, now, 120) {
		t.Fatal("MinInt64 bit pattern accepted")
	}
	if withinSkew(0, now, 120) {
		t.Fatal("zero timestamp accepted")
	}
}

func TestWaitSynAckTransientTimeoutDoesNotBrickStream(t *testing.T) {
	psk := make([]byte, 32)
	rand.Read(psk)
	keys := auth.Derive(psk)
	cs, err := tlsx.SelfSignedStore("q.test")
	if err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	ln, err := quic.Listen(pc, ServerTLS(cs.GetCertificate), ServerConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		conn, err := ln.Accept(context.Background())
		if err != nil {
			return
		}
		_, _, _, _, err = ServerAuth(context.Background(), conn, []User{{Name: "u", Keys: keys}})
		if err != nil {
			return
		}
		qs, err := conn.AcceptStream(context.Background())
		if err != nil {
			return
		}
		ss, err := ReadHeader(conn, qs)
		if err != nil {
			return
		}
		// Delay status byte so client's first WaitSynAck hits a transient timeout.
		time.Sleep(150 * time.Millisecond)
		ss.SynAck()
		ss.Write([]byte("pong"))
		ss.CloseWrite()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	qc, err := quic.DialAddr(ctx, pc.LocalAddr().String(), &tls.Config{
		ServerName:         "q.test",
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
		NextProtos:         []string{ALPN},
	}, Config())
	if err != nil {
		t.Fatal(err)
	}
	defer qc.CloseWithError(0, "")
	if _, err := ClientAuth(ctx, qc, &keys, ModeStable, 0); err != nil {
		t.Fatal(err)
	}
	st, err := Open(ctx, qc, frame.KindTCP, "echo.test:80", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Short deadline -> transient timeout.
	if err := st.WaitSynAck(time.Now().Add(30 * time.Millisecond)); !errors.Is(err, os.ErrDeadlineExceeded) && !isTimeoutErr(err) {
		t.Fatalf("expected timeout error, got %v", err)
	}
	// Subsequent WaitSynAck and Read must still succeed!
	if err := st.WaitSynAck(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("retry WaitSynAck failed: %v", err)
	}
	got, err := io.ReadAll(st)
	if err != nil || string(got) != "pong" {
		t.Fatalf("got %q err %v", got, err)
	}
}
