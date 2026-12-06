// Package tlsx implements the TCP carrier handshake: ordinary TLS with the
// server's own certificate, then authentication inside the tunnel (the
// AnyTLS approach). An observer sees a normal TLS connection to the server's
// domain; a client without the key gets the server's web site.
package tlsx

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"net"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"

	"snowlink.local/core/auth"
)

var browserPresets = []utls.ClientHelloID{
	utls.HelloChrome_Auto,
	utls.HelloFirefox_Auto,
	utls.HelloSafari_Auto,
	utls.HelloEdge_Auto,
	utls.HelloIOS_Auto,
}

func helloID(fp string) utls.ClientHelloID {
	switch fp {
	case "firefox":
		return utls.HelloFirefox_Auto
	case "safari":
		return utls.HelloSafari_Auto
	case "edge":
		return utls.HelloEdge_Auto
	case "ios":
		return utls.HelloIOS_Auto
	case "random":
		return browserPresets[mrand.IntN(len(browserPresets))]
	default:
		return utls.HelloChrome_Auto
	}
}

// newUClient builds the fingerprinted client. Browser presets enable TLS
// renegotiation, and Go refuses to export keying material on such
// connections, so renegotiation is switched off locally. The
// renegotiation_info extension stays in the ClientHello, which is all an
// observer can see of it.
func newUClient(conn net.Conn, cfg *utls.Config, id utls.ClientHelloID) (*utls.UConn, error) {
	cfg.Renegotiation = utls.RenegotiateNever
	spec, err := utls.UTLSIdToSpec(id)
	if err != nil {
		// randomized fingerprints have no fixed spec; fall back to a vetted browser preset
		spec, err = utls.UTLSIdToSpec(browserPresets[mrand.IntN(len(browserPresets))])
		if err != nil {
			return nil, fmt.Errorf("tlsx: fingerprint: %w", err)
		}
	}
	for _, e := range spec.Extensions {
		if r, ok := e.(*utls.RenegotiationInfoExtension); ok {
			r.Renegotiation = utls.RenegotiateNever
		}
	}
	uc := utls.UClient(conn, cfg, utls.HelloCustom)
	if err := uc.ApplyPreset(&spec); err != nil {
		return nil, fmt.Errorf("tlsx: fingerprint: %w", err)
	}
	return uc, nil
}

// maxAuthPad bounds the random padding that follows the token.
const maxAuthPad = 900

// Client performs the TLS handshake over conn and returns a connection whose
// first write carries the authentication token.
//
// pin == nil: the certificate must be valid for sni under the system roots.
// pin != nil: the leaf's SPKI SHA-256 must equal pin (self-signed servers).
func Client(ctx context.Context, conn net.Conn, keys *auth.Keys, sni, fingerprint string, pin []byte) (net.Conn, error) {
	cfg := &utls.Config{ServerName: sni, MinVersion: utls.VersionTLS13}
	if pin != nil {
		cfg.InsecureSkipVerify = true // replaced by the pin check
		cfg.VerifyPeerCertificate = VerifyPin(pin)
	}
	uc, err := newUClient(conn, cfg, helloID(fingerprint))
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
		defer conn.SetDeadline(time.Time{})
	}
	if err := uc.HandshakeContext(ctx); err != nil {
		var ce *utls.CertificateVerificationError
		if errors.Is(err, ErrCertMismatch) || errors.As(err, &ce) {
			return nil, fmt.Errorf("%w: %v", ErrCertMismatch, err)
		}
		return nil, err
	}
	st := uc.ConnectionState()
	ekm, err := st.ExportKeyingMaterial(auth.ExporterLabel, nil, 32)
	if err != nil {
		uc.Close()
		return nil, fmt.Errorf("tlsx: exporter: %w", err)
	}
	pad := 16 + mrand.IntN(maxAuthPad-16)
	hdr := make([]byte, auth.TokenLen+2+pad)
	copy(hdr, auth.Token(keys, ekm))
	binary.BigEndian.PutUint16(hdr[auth.TokenLen:], uint16(pad))
	rand.Read(hdr[auth.TokenLen+2:])
	return &authConn{Conn: uc, hdr: hdr}, nil
}

// authConn prepends the auth header to the first write so that it shares a
// TLS record with the first frames instead of forming a fixed-size record.
type authConn struct {
	net.Conn
	mu  sync.Mutex
	hdr []byte
}

func (c *authConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	h := c.hdr
	c.hdr = nil
	if h == nil {
		c.mu.Unlock()
		return c.Conn.Write(p)
	}
	// keep the lock so no other write can overtake the header
	defer c.mu.Unlock()
	buf := append(h, p...)
	n, err := c.Conn.Write(buf)
	if n -= len(h); n < 0 {
		n = 0
	}
	return n, err
}
