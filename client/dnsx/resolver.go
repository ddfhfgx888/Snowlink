package dnsx

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// DialFunc dials the transport used for a resolver. For direct resolvers it must bypass the TUN
// (Protect / interface binding); for proxy resolvers it must go through the upstream.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// Resolver turns names into addresses. network is "ip4" or "ip6".
type Resolver interface {
	LookupIP(ctx context.Context, host, network string) ([]netip.Addr, error)
}

// Exchanger forwards raw DNS messages.
type Exchanger interface {
	Exchange(ctx context.Context, q []byte) ([]byte, error)
}

// ExchangeResolver builds a Resolver out of an Exchanger.
type ExchangeResolver struct{ Ex Exchanger }

func (r ExchangeResolver) LookupIP(ctx context.Context, host, network string) ([]netip.Addr, error) {
	t := dnsmessage.TypeA
	if network == "ip6" {
		t = dnsmessage.TypeAAAA
	}
	name, err := dnsmessage.NewName(strings.TrimSuffix(host, ".") + ".")
	if err != nil {
		return nil, err
	}
	var idBuf [2]byte
	_, _ = cryptorand.Read(idBuf[:])
	m := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: binary.BigEndian.Uint16(idBuf[:]), RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: name, Type: t, Class: dnsmessage.ClassINET}},
	}
	q, err := m.Pack()
	if err != nil {
		return nil, err
	}
	resp, err := r.Ex.Exchange(ctx, q)
	if err != nil {
		return nil, err
	}
	var rm dnsmessage.Message
	if err := rm.Unpack(resp); err != nil {
		return nil, err
	}
	if rm.Header.RCode == dnsmessage.RCodeNameError {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	if rm.Header.RCode != dnsmessage.RCodeSuccess {
		return nil, fmt.Errorf("dns: rcode %v for %s", rm.Header.RCode, host)
	}
	var out []netip.Addr
	for _, a := range rm.Answers {
		switch b := a.Body.(type) {
		case *dnsmessage.AResource:
			out = append(out, netip.AddrFrom4(b.A))
		case *dnsmessage.AAAAResource:
			out = append(out, netip.AddrFrom16(b.AAAA))
		}
	}
	return out, nil
}

// NewExchanger parses "udp://ip[:53]", "tcp://ip[:53]", "https://host/path" or a bare "ip[:53]" (udp).
func NewExchanger(spec string, dial DialFunc) (Exchanger, error) {
	if !strings.Contains(spec, "://") {
		spec = "udp://" + spec
	}
	u, err := url.Parse(spec)
	if err != nil {
		return nil, err
	}
	addr := u.Host
	withPort := func(def string) string {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			return net.JoinHostPort(strings.Trim(addr, "[]"), def)
		}
		return addr
	}
	switch u.Scheme {
	case "udp":
		return &udpEx{addr: withPort("53"), dial: dial}, nil
	case "tcp":
		return &tcpEx{addr: withPort("53"), dial: dial}, nil
	case "https":
		tr := &http.Transport{
			DialContext:         dial,
			ForceAttemptHTTP2:   true,
			IdleConnTimeout:     60 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			MaxIdleConnsPerHost: 2,
		}
		return &dohEx{url: spec, c: &http.Client{Transport: tr, Timeout: 12 * time.Second}}, nil
	}
	return nil, fmt.Errorf("dns: unsupported scheme %q", u.Scheme)
}

type udpEx struct {
	addr string
	dial DialFunc
}

func (e *udpEx) Exchange(ctx context.Context, q []byte) ([]byte, error) {
	if len(q) < 2 {
		return nil, errors.New("dns: short query")
	}
	c, err := e.dial(ctx, "udp", e.addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	dl := time.Now().Add(5 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	c.SetDeadline(dl)
	if _, err := c.Write(q); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, err
		}
		if n >= 2 && bytes.Equal(buf[:2], q[:2]) { // ignore stray answers
			return append([]byte(nil), buf[:n]...), nil
		}
	}
}

type tcpEx struct {
	addr string
	dial DialFunc
}

func (e *tcpEx) Exchange(ctx context.Context, q []byte) ([]byte, error) {
	c, err := e.dial(ctx, "tcp", e.addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	dl := time.Now().Add(8 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	c.SetDeadline(dl)
	msg := make([]byte, 2+len(q))
	binary.BigEndian.PutUint16(msg, uint16(len(q)))
	copy(msg[2:], q)
	if _, err := c.Write(msg); err != nil {
		return nil, err
	}
	var l [2]byte
	if _, err := io.ReadFull(c, l[:]); err != nil {
		return nil, err
	}
	resp := make([]byte, binary.BigEndian.Uint16(l[:]))
	if _, err := io.ReadFull(c, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

type dohEx struct {
	url string
	c   *http.Client
}

func (e *dohEx) Exchange(ctx context.Context, q []byte) ([]byte, error) {
	if len(q) < 2 {
		return nil, errors.New("dns: short query")
	}
	// RFC 8484: use ID 0 for cache friendliness, restore afterwards.
	id := [2]byte{q[0], q[1]}
	body := append([]byte{0, 0}, q[2:]...)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")
	resp, err := e.c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("doh: status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 65535))
	if err != nil {
		return nil, err
	}
	if len(b) < 12 {
		return nil, errors.New("doh: short response")
	}
	b[0], b[1] = id[0], id[1]
	return b, nil
}

// SystemResolver uses Go's resolver but forces every socket through dial (so it can bypass a TUN).
func SystemResolver(dial DialFunc) Resolver {
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return dial(ctx, network, addr)
	}}
	return sysRes{r}
}

type sysRes struct{ r *net.Resolver }

func (s sysRes) LookupIP(ctx context.Context, host, network string) ([]netip.Addr, error) {
	ips, err := s.r.LookupNetIP(ctx, network, host)
	for i := range ips {
		ips[i] = ips[i].Unmap()
	}
	return ips, err
}

// MultiResolver tries each resolver in order until one succeeds.
type MultiResolver []Resolver

func (m MultiResolver) LookupIP(ctx context.Context, host, network string) ([]netip.Addr, error) {
	var last error = errors.New("dns: no resolvers")
	for _, r := range m {
		ips, err := r.LookupIP(ctx, host, network)
		if err == nil && len(ips) > 0 {
			return ips, nil
		}
		var de *net.DNSError
		if errors.As(err, &de) && de.IsNotFound {
			return nil, err
		}
		if err != nil {
			last = err
		}
	}
	return nil, last
}

// Exchange forwards raw DNS queries to the first member that implements Exchanger.
func (m MultiResolver) Exchange(ctx context.Context, q []byte) ([]byte, error) {
	var last error = errors.New("dns: no exchanger configured")
	for _, r := range m {
		ex, ok := r.(Exchanger)
		if !ok {
			continue
		}
		resp, err := ex.Exchange(ctx, q)
		if err == nil {
			return resp, nil
		}
		last = err
	}
	return nil, last
}

// Exchange lets an ExchangeResolver also serve raw passthrough queries.
func (r ExchangeResolver) Exchange(ctx context.Context, q []byte) ([]byte, error) {
	return r.Ex.Exchange(ctx, q)
}
