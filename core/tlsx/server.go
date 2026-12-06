package tlsx

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"snowlink.local/core/auth"
)

// User is one key holder.
type User struct {
	Name string
	Keys auth.Keys
}

// ServerConfig configures the TLS front.
type ServerConfig struct {
	Users []User
	Cert  *CertStore
	// Fallback is a plain-HTTP host:port (for example a local nginx) that
	// receives the decrypted stream of every connection that does not
	// authenticate. Empty = a built-in minimal web server answers.
	Fallback         string
	HandshakeTimeout time.Duration
	FallbackDial     func(ctx context.Context, network, addr string) (net.Conn, error)
	FallbackIdle     time.Duration // idle timeout of fallback relays, default 2 min
	MaxFallbacks     int           // max concurrent fallback relays, default 256
	// AllowHTTP2Fallback advertises ALPN "h2" alongside "http/1.1" so web
	// probers can negotiate HTTP/2 (served via built-in 404 or reverse proxy).
	AllowHTTP2Fallback bool
}

// ACMETLSALPN is the ALPN protocol of TLS-ALPN-01 challenge handshakes.
const ACMETLSALPN = "acme-tls/1"

// ErrFallback is returned when the connection was handed to the web site.
var ErrFallback = errors.New("tlsx: connection served as web site")

// Server authenticates incoming connections.
type Server struct {
	cfg     ServerConfig
	mu      sync.RWMutex
	users   []User
	tls     *tls.Config
	web     *http.Server
	fbSem   chan struct{}
	webDone sync.Map // *tls.Conn -> chan struct{}
}

// NewServer creates a server front.
func NewServer(cfg ServerConfig) *Server {
	if cfg.HandshakeTimeout == 0 {
		cfg.HandshakeTimeout = 10 * time.Second
	}
	if cfg.FallbackIdle == 0 {
		cfg.FallbackIdle = 2 * time.Minute
	}
	if cfg.MaxFallbacks <= 0 {
		cfg.MaxFallbacks = 256
	}
	if cfg.FallbackDial == nil {
		d := &net.Dialer{Timeout: 5 * time.Second}
		cfg.FallbackDial = d.DialContext
	}
	s := &Server{
		cfg:   cfg,
		users: append([]User(nil), cfg.Users...),
		fbSem: make(chan struct{}, cfg.MaxFallbacks),
	}
	nextProtos := []string{"http/1.1"}
	if cfg.AllowHTTP2Fallback {
		nextProtos = []string{"h2", "http/1.1"}
	}
	s.tls = &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: cfg.Cert.GetCertificate,
		NextProtos:     nextProtos,
	}
	if cfg.Cert.ACMEALPN() {
		// TLS-ALPN-01 (RFC 8737): the CA offers only "acme-tls/1"; the
		// certificate manager answers with the challenge certificate.
		acme := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: cfg.Cert.GetCertificate,
			NextProtos: []string{ACMETLSALPN}}
		s.tls.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			if len(h.SupportedProtos) == 1 && h.SupportedProtos[0] == ACMETLSALPN {
				return acme, nil
			}
			return nil, nil
		}
	}
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "404 page not found", http.StatusNotFound)
	})
	if cfg.Fallback != "" && cfg.AllowHTTP2Fallback {
		if target, err := url.Parse("http://" + cfg.Fallback); err == nil {
			rp := httputil.NewSingleHostReverseProxy(target)
			rp.Transport = &http.Transport{
				DialContext:         cfg.FallbackDial,
				IdleConnTimeout:     cfg.FallbackIdle,
				ResponseHeaderTimeout: 30 * time.Second,
			}
			handler = rp
		}
	}
	var protos http.Protocols
	protos.SetHTTP1(true)
	if cfg.AllowHTTP2Fallback {
		protos.SetHTTP2(true)
	}
	s.web = &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       cfg.FallbackIdle,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       cfg.FallbackIdle,
		MaxHeaderBytes:    64 << 10,
		Protocols:         &protos,
		TLSConfig:         s.tls,
		Handler:           handler,
		ConnState: func(c net.Conn, st http.ConnState) {
			if st == http.StateClosed || st == http.StateHijacked {
				if ch, ok := s.webDone.LoadAndDelete(c); ok {
					close(ch.(chan struct{}))
				}
			}
		},
	}
	return s
}

// SetUsers atomically replaces the authorized user list (for hot reload).
func (s *Server) SetUsers(users []User) {
	cp := append([]User(nil), users...)
	s.mu.Lock()
	s.users = cp
	s.mu.Unlock()
}

// FallbackConn completes TLS and serves conn purely as the cover web site
// without checking authentication (used when the server is over session capacity).
func (s *Server) FallbackConn(conn net.Conn) {
	conn.SetDeadline(time.Now().Add(s.cfg.HandshakeTimeout))
	tc := tls.Server(conn, s.tls)
	if err := tc.Handshake(); err != nil {
		conn.Close()
		return
	}
	if tc.ConnectionState().NegotiatedProtocol == ACMETLSALPN {
		tc.Close()
		return
	}
	s.startFallback(tc, nil)
}

// Handshake runs TLS and authenticates conn. On success it returns the TLS
// connection and the user name. A client that completes TLS but does not
// present a valid token is served as a web visitor in the background and
// ErrFallback is returned; the caller must not touch conn afterwards.
func (s *Server) Handshake(conn net.Conn) (net.Conn, string, error) {
	conn.SetDeadline(time.Now().Add(s.cfg.HandshakeTimeout))
	tc := tls.Server(conn, s.tls)
	if err := tc.Handshake(); err != nil {
		conn.Close()
		return nil, "", err
	}
	st := tc.ConnectionState()
	if st.NegotiatedProtocol == ACMETLSALPN {
		tc.Close() // challenge validated by the handshake itself
		return nil, "", ErrFallback
	}
	if st.NegotiatedProtocol == "h2" {
		// Snowlink TCP clients only offer http/1.1; h2 is always a cover visitor.
		// Hand off before reading so net/http receives the raw *tls.Conn intact.
		s.startFallback(tc, nil)
		return nil, "", ErrFallback
	}
	ekm, err := st.ExportKeyingMaterial(auth.ExporterLabel, nil, 32)
	if err != nil {
		// TLS 1.2 without extended master secret: cannot be one of ours
		s.startFallback(tc, nil)
		return nil, "", ErrFallback
	}
	hdr := make([]byte, auth.TokenLen+2)
	// One Read only: a real client's first TLS record always holds the whole
	// header, while a short HTTP request must be answered at once, not after
	// a timeout spent waiting for more bytes.
	n, err := tc.Read(hdr)
	user := ""
	if n == len(hdr) {
		s.mu.RLock()
		users := s.users
		s.mu.RUnlock()
		for i := range users {
			if subtle.ConstantTimeCompare(hdr[:auth.TokenLen], auth.Token(&users[i].Keys, ekm)) == 1 {
				user = users[i].Name
			}
		}
	}
	if user == "" {
		if n == 0 {
			_ = err
			tc.Close() // connected and said nothing
			return nil, "", ErrFallback
		}
		s.startFallback(tc, hdr[:n])
		return nil, "", ErrFallback
	}
	pad := int(binary.BigEndian.Uint16(hdr[auth.TokenLen:]))
	if pad > 4096 {
		tc.Close()
		return nil, "", errors.New("tlsx: auth pad too large")
	}
	if _, err := io.CopyN(io.Discard, tc, int64(pad)); err != nil {
		tc.Close()
		return nil, "", err
	}
	conn.SetDeadline(time.Time{})
	return tc, user, nil
}

func (s *Server) startFallback(tc *tls.Conn, consumed []byte) {
	select {
	case s.fbSem <- struct{}{}:
		go func() {
			defer func() { <-s.fbSem }()
			s.fallback(tc, consumed)
		}()
	default:
		tc.Close()
	}
}

type prefixConn struct {
	net.Conn
	r io.Reader
}

func (p *prefixConn) Read(b []byte) (int, error) { return p.r.Read(b) }

// oneConn is a listener that yields a single connection.
type oneConn struct {
	c    net.Conn
	once sync.Once
	done chan struct{}
}

func (l *oneConn) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.c })
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, net.ErrClosed
}
func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return l.c.LocalAddr() }

type closeNotify struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *closeNotify) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// fallback serves conn (an established TLS connection) as a web visitor:
// the decrypted stream goes to the configured site, replaying what was
// already read, or to the built-in server.
func (s *Server) fallback(conn *tls.Conn, consumed []byte) {
	conn.SetDeadline(time.Time{})
	if conn.ConnectionState().NegotiatedProtocol == "h2" && len(consumed) == 0 {
		done := make(chan struct{})
		s.webDone.Store(conn, done)
		// Pass raw *tls.Conn so net/http detects TLS + ALPN h2 and serves HTTP/2.
		_ = s.web.Serve(&oneConn{c: conn, done: done})
		<-done
		return
	}
	pc := &prefixConn{Conn: conn, r: io.MultiReader(bytes.NewReader(consumed), conn)}
	if s.cfg.Fallback == "" {
		done := make(chan struct{})
		s.web.Serve(&oneConn{c: &closeNotify{Conn: pc, done: done}, done: done})
		conn.Close()
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	up, err := s.cfg.FallbackDial(ctx, "tcp", s.cfg.Fallback)
	cancel()
	if err != nil {
		return
	}
	defer up.Close()
	idle := s.cfg.FallbackIdle
	done := make(chan struct{}, 2)
	cp := func(dst net.Conn, src net.Conn, r io.Reader) {
		buf := make([]byte, 16<<10)
		for {
			src.SetReadDeadline(time.Now().Add(idle))
			n, err := r.Read(buf)
			if n > 0 {
				dst.SetWriteDeadline(time.Now().Add(idle))
				if _, werr := dst.Write(buf[:n]); werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		if tc, ok := dst.(interface{ CloseWrite() error }); ok {
			tc.CloseWrite()
		}
		done <- struct{}{}
	}
	go cp(up, conn, pc)
	go cp(conn, up, up)
	<-done
	<-done
}
