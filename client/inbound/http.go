package inbound

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"strings"
	"time"
)

type httpServer struct {
	ln  net.Listener
	srv *http.Server
	tr  *http.Transport
}

func (s *httpServer) Addr() net.Addr { return s.ln.Addr() }
func (s *httpServer) Close() error {
	s.tr.CloseIdleConnections()
	return s.srv.Close()
}

// ListenHTTP starts an HTTP proxy supporting CONNECT and plain http:// forwarding.
func ListenHTTP(addr string, h Handler, user, pass string) (Server, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, a string) (net.Conn, error) {
			return h.DialTCP(ctx, a, "http")
		},
		MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second, DisableCompression: true,
		Proxy: nil,
	}
	p := &proxyHandler{h: h, tr: tr, user: user, pass: pass}
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 15 * time.Second}
	go srv.Serve(ln)
	return &httpServer{ln: ln, srv: srv, tr: tr}, nil
}

type proxyHandler struct {
	h          Handler
	tr         *http.Transport
	user, pass string
}

func (p *proxyHandler) authed(r *http.Request) bool {
	if p.user == "" && p.pass == "" {
		return true
	}
	a := r.Header.Get("Proxy-Authorization")
	const pre = "Basic "
	if !strings.HasPrefix(a, pre) {
		return false
	}
	b, err := base64.StdEncoding.DecodeString(a[len(pre):])
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(b, []byte(p.user+":"+p.pass)) == 1
}

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func (p *proxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.authed(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="snowlink"`)
		http.Error(w, "proxy auth required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	if !r.URL.IsAbs() {
		http.Error(w, "this is a proxy; use an absolute URL", http.StatusBadRequest)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	resp, err := p.tr.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, h := range hopHeaders {
		resp.Header.Del(h)
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	buf := make([]byte, 32*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *proxyHandler) connect(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, "443")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	remote, err := p.h.DialTCP(ctx, host, r.RemoteAddr)
	cancel()
	if err != nil {
		code := http.StatusBadGateway
		if strings.Contains(err.Error(), "blocked") {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		remote.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	c, rw, err := hj.Hijack()
	if err != nil {
		remote.Close()
		return
	}
	if _, err := rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		c.Close()
		remote.Close()
		return
	}
	if err := rw.Flush(); err != nil {
		c.Close()
		remote.Close()
		return
	}
	// bytes the client sent before we replied are still in rw's reader
	if n := rw.Reader.Buffered(); n > 0 {
		b, err := rw.Reader.Peek(n)
		if err != nil {
			c.Close()
			remote.Close()
			return
		}
		if _, err := remote.Write(b); err != nil {
			c.Close()
			remote.Close()
			return
		}
	}
	Relay(c, remote)
}
