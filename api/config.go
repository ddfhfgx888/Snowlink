// Package snowlink is the stable public client API of the snowlink protocol core.
// See API.md at the repository root. Everything under core/ is internal.
package snowlink

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

// UDPMode selects whether the QUIC/UDP carrier may be used.
type UDPMode int

const (
	UDPAuto UDPMode = iota
	UDPOff
	UDPForce
)

func (m UDPMode) String() string {
	switch m {
	case UDPOff:
		return "off"
	case UDPForce:
		return "force"
	default:
		return "auto"
	}
}

// CongestionMode selects the sending-rate policy of the UDP carrier.
type CongestionMode int

const (
	// Deprecated: the mode no longer selects anything. The UDP carrier follows
	// Hysteria 2: Brutal for a direction whose bandwidth (UpMbps/DownMbps) is
	// set, BBR otherwise.
	Stable CongestionMode = iota
	Aggressive
)

func (m CongestionMode) String() string {
	if m == Aggressive {
		return "aggressive"
	}
	return "stable"
}

// ClientConfig describes one server profile. Zero values get defaults in NewClient.
type ClientConfig struct {
	Name       string
	Server     string
	Ports      []int
	UDPPorts   []int
	AltServers []string
	Key        string

	SNI         string // TLS server name; default: Server when it is a host name
	QUICSNI     string // default: SNI
	CertPin     string // base64url SHA-256 of the server certificate's SPKI; empty = verify against system roots
	Fingerprint string

	UDPMode    UDPMode
	Congestion CongestionMode
	UpMbps     int
	DownMbps   int

	PoolMinIdle    int
	PoolMax        int
	StreamsPerConn int
	RotateMin      time.Duration
	RotateMax      time.Duration
	DialTimeout    time.Duration
	UDPSplit       bool          // when the UDP path is rate-limited below TCP, keep it for UDP associations only instead of dropping it (state "limited")
	UDPHopInterval time.Duration // rotate the QUIC destination port among UDPPorts (server must DNAT them to one socket); 0 = off
	Hedge          bool          // enable hedged open (off by default: measured no gain on lossy links, see BENCHMARK.md)
	NoHedge        bool          // deprecated: hedging is off unless Hedge is set
	WarmupBytes    int           // bytes pulled over each new pooled connection to open its congestion window; 0 or negative = off (default). 2<<20 speeds up page loads on clean links but can slow downloads on lossy ones, see BENCHMARK.md
	NoPadding      bool          // disable handshake-phase and inner-TLS padding (slightly faster, less cover)

	Protect  func(fd uintptr) bool
	Resolver func(ctx context.Context, host string) ([]netip.Addr, error)
	// Optional custom dialers for proxy chaining (e.g. mihomo dialer-proxy / sing-box detour).
	// When set, Protect is the caller's responsibility inside these hooks.
	DialContext  func(ctx context.Context, network, addr string) (net.Conn, error)
	ListenPacket func(ctx context.Context, network, addr string) (net.PacketConn, error)
	Logf         func(format string, args ...any)
}

// GenerateKey returns a fresh random 32-byte key, base64url without padding.
func GenerateKey() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// DecodeKey parses a key produced by GenerateKey.
func DecodeKey(s string) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		if b2, err2 := base64.StdEncoding.DecodeString(s); err2 == nil {
			b, err = b2, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("snowlink: key is not base64url: %w", err)
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("snowlink: key must be 32 bytes, got %d", len(b))
	}
	return b, nil
}

var fingerprints = map[string]bool{"": true, "chrome": true, "firefox": true, "safari": true, "edge": true, "ios": true, "random": true}

// Bounds on multi-endpoint configs to prevent DoS via untrusted share URIs.
const (
	MaxTCPPorts   = 16
	MaxAltServers = 16
)

// Validate checks the fields that have no sensible default.
func (c ClientConfig) Validate() error {
	if c.Server == "" {
		return errors.New("snowlink: Server is empty")
	}
	if len(c.Ports) == 0 {
		return errors.New("snowlink: at least one TCP port is required")
	}
	if len(c.Ports) > MaxTCPPorts {
		return fmt.Errorf("snowlink: too many TCP ports (%d > %d)", len(c.Ports), MaxTCPPorts)
	}
	if len(c.AltServers) > MaxAltServers {
		return fmt.Errorf("snowlink: too many alt servers (%d > %d)", len(c.AltServers), MaxAltServers)
	}
	for _, p := range append(append([]int{}, c.Ports...), c.UDPPorts...) {
		if p <= 0 || p > 65535 {
			return fmt.Errorf("snowlink: bad port %d", p)
		}
	}
	if _, err := DecodeKey(c.Key); err != nil {
		return err
	}
	if c.SNI == "" && (c.Server == "" || net.ParseIP(c.Server) != nil) {
		return errors.New("snowlink: SNI is empty and Server is not a host name")
	}
	if c.CertPin != "" {
		if _, err := c.pin(); err != nil {
			return err
		}
	}
	if !fingerprints[c.Fingerprint] {
		return fmt.Errorf("snowlink: unknown fingerprint %q", c.Fingerprint)
	}
	if c.PoolMax > 16 {
		return errors.New("snowlink: PoolMax must be <= 16")
	}
	if c.UpMbps < 0 || c.DownMbps < 0 {
		return errors.New("snowlink: negative bandwidth")
	}
	return nil
}

// pin decodes CertPin (nil when unset).
func (c *ClientConfig) pin() ([]byte, error) {
	if c.CertPin == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(c.CertPin, "="))
	if err != nil || len(b) != 32 {
		return nil, errors.New("snowlink: CertPin must be the base64url SHA-256 of the certificate's public key")
	}
	return b, nil
}

func (c *ClientConfig) applyDefaults() {
	if c.SNI == "" {
		c.SNI = c.Server
	}
	if c.QUICSNI == "" {
		c.QUICSNI = c.SNI
	}
	if c.Fingerprint == "" {
		c.Fingerprint = "chrome"
	}
	if c.PoolMinIdle <= 0 {
		c.PoolMinIdle = 4
	}
	if c.PoolMax <= 0 {
		c.PoolMax = 12
	}
	if c.PoolMinIdle > c.PoolMax {
		c.PoolMinIdle = c.PoolMax
	}
	if c.StreamsPerConn <= 0 {
		c.StreamsPerConn = 64
	}
	if c.RotateMin <= 0 {
		c.RotateMin = 15 * time.Minute
	}
	if c.RotateMax < c.RotateMin {
		c.RotateMax = c.RotateMin + 25*time.Minute
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = 8 * time.Second
	}
}
