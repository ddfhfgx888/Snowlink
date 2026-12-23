package server

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/apernet/quic-go"

	snowlink "snowlink.local/api"
	"snowlink.local/core/auth"
	"snowlink.local/core/frame"
	"snowlink.local/core/qcarrier"
)

func rawQUICClient(t *testing.T, srv *Server, key string) *quic.Conn {
	t.Helper()
	tc := &tls.Config{InsecureSkipVerify: true, ServerName: "cover.test", NextProtos: []string{qcarrier.ALPN}, MinVersion: tls.VersionTLS13}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	qc, err := quic.DialAddr(ctx, srv.UDPAddrs()[0].String(), tc, qcarrier.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { qc.CloseWithError(0, "") })
	psk, _ := snowlink.DecodeKey(key)
	keys := auth.Derive(psk)
	if _, err := qcarrier.ClientAuth(ctx, qc, &keys, qcarrier.ModeStable, 0); err != nil {
		t.Fatal(err)
	}
	return qc
}

// A stream whose header is late (its first packet was lost) must not hold up
// the streams opened after it.
func TestQUICLateHeaderDoesNotBlockOtherStreams(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	srv, key, _ := newTestServer(t, nil)
	qc := rawQUICClient(t, srv, key)
	late, err := qc.OpenStreamSync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	late.Write([]byte{frame.KindTCP}) // the rest of the header never arrives
	time.Sleep(50 * time.Millisecond)
	st, err := qcarrier.Open(context.Background(), qc, frame.KindTCP, ln.Addr().String(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WaitSynAck(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("stream blocked behind another stream's header: %v", err)
	}
}

// Stopping the server must tell QUIC clients, not leave them to find out by timeout.
func TestQUICClientsToldAboutShutdown(t *testing.T) {
	for name, stop := range map[string]func(*Server){
		"close":    func(s *Server) { s.Close() },
		"shutdown": func(s *Server) { s.Shutdown(context.Background()) },
	} {
		srv, key, _ := newTestServer(t, nil)
		qc := rawQUICClient(t, srv, key)
		stop(srv)
		select {
		case <-qc.Context().Done():
			var ae *quic.ApplicationError
			if err := context.Cause(qc.Context()); !errors.As(err, &ae) {
				t.Fatalf("%s: connection ended with %v", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: client was not told", name)
		}
	}
}

type flakyListener struct {
	net.Listener
	failed bool
}

func (l *flakyListener) Accept() (net.Conn, error) {
	if !l.failed {
		l.failed = true
		return nil, &net.OpError{Op: "accept", Err: errAcceptNoMem}
	}
	return l.Listener.Accept()
}

// One transient accept error must not end the listener for good.
func TestAcceptSurvivesTransientErrors(t *testing.T) {
	srv, _, _ := newTestServer(t, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(&flakyListener{Listener: ln})
	time.Sleep(200 * time.Millisecond)
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("listener stopped after a transient error: %v", err)
	}
	c.Close()
}
