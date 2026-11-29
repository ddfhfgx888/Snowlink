// Package auth derives the per-user keys and the in-tunnel authentication
// token.
//
// The outer connection is ordinary TLS with the server's own certificate
// (the AnyTLS approach). Nothing in the handshake depends on the key; the
// client proves knowledge of it inside the encrypted tunnel with a token
// bound to this TLS session through the TLS exporter, so a token captured
// by a man in the middle is useless on any other connection.
package auth

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"time"
)

// Keys derived from one pre-shared key.
type Keys struct {
	Auth [32]byte
	QUIC [32]byte
}

// Derive expands a 32-byte PSK into independent sub-keys.
func Derive(psk []byte) Keys {
	var k Keys
	for _, x := range []struct {
		dst  *[32]byte
		info string
	}{{&k.Auth, "snowlink v2 auth"}, {&k.QUIC, "snowlink v1 quic"}} {
		b, err := hkdf.Key(sha256.New, psk, nil, x.info, 32)
		if err != nil {
			panic(err)
		}
		copy(x.dst[:], b)
	}
	return k
}

// MaxSkew is the accepted clock difference (QUIC control-stream auth).
const MaxSkew = 120 * time.Second

// ExporterLabel is the TLS exporter label of the TCP carrier.
const ExporterLabel = "EXPORTER-snowlink-tcp-auth"

// TokenLen is the length of the token that opens an authenticated tunnel.
const TokenLen = 32

// Token is the proof sent as the first bytes inside the TLS tunnel.
// ekm is the 32-byte exported keying material of this TLS session.
func Token(k *Keys, ekm []byte) []byte {
	m := hmac.New(sha256.New, k.Auth[:])
	m.Write([]byte("snowlink v2 tcp"))
	m.Write(ekm)
	return m.Sum(nil)
}
