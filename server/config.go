// Package server implements the snowlink Linux server.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	snowlink "snowlink.local/api"
	"snowlink.local/core/tlsx"
)

// Config is the server configuration file (JSON).
type Config struct {
	// Listen is the unified form: each address is served on TCP and on UDP
	// (QUIC) with the same port number. ListenTCP/ListenUDP add carrier-specific ones.
	Listen    []string     `json:"listen,omitempty"`
	ListenTCP []string     `json:"listen_tcp,omitempty"`
	ListenUDP []string     `json:"listen_udp,omitempty"`
	Users     []UserConfig `json:"users"`
	TLS       TLSConfig    `json:"tls"`
	Cover     CoverConfig  `json:"cover,omitempty"`
	// Deprecated and ignored: QUIC presents the same certificate as TCP.
	QUICSNI string `json:"quic_sni,omitempty"`
	// Certs, when set by an embedding program, replaces TLS.Cert/TLS.Key/TLS.ACME.
	Certs    *tlsx.CertStore `json:"-"`
	acme     *acmeManager
	DNS      DNSConfig `json:"dns,omitempty"`
	Outbound Outbound  `json:"outbound,omitempty"`
	Limits   Limits    `json:"limits,omitempty"`
	// UDPHopPorts ("20000-20100") turns on Hysteria-2-style UDP port
	// hopping: the range is redirected to the first listen_udp port (the
	// server adds/removes the iptables rules itself unless UDPHopManual),
	// UDP GSO is turned off, and share links carry the range. See hop.go.
	UDPHopPorts  string `json:"udp_hop_ports,omitempty"`
	UDPHopManual bool   `json:"udp_hop_manual,omitempty"` // manage the REDIRECT rules yourself
	// Padding of the first writes of each connection (default on).
	Padding *bool `json:"padding,omitempty"`
	// Optional custom handshake padding targets [min, max] bytes (up to 16 entries, max 1400).
	PadTargets [][2]int `json:"pad_targets,omitempty"`
	// Padding of inner TLS handshake records (default on).
	InnerTLSPad *bool `json:"inner_tls_pad,omitempty"`
	// TCP congestion control for client-facing sockets (default "bbr").
	Congestion string `json:"congestion,omitempty"`
	// TCP_NOTSENT_LOWAT in bytes for client-facing sockets (default 131072, -1 off).
	NotsentLowat int `json:"notsent_lowat,omitempty"`
	// Optional "127.0.0.1:9090" JSON stats & Prometheus /metrics endpoint. Never expose publicly.
	StatsListen string `json:"stats_listen,omitempty"`
	// Optional adaptive subscription endpoint (HTTPS, node certificate). See sub.go.
	Subscription *SubscriptionConfig `json:"subscription,omitempty"`
	LogLevel     string              `json:"log_level,omitempty"` // debug, info, warn, error

	cfgDir  string // directory of the config file, for relative paths
	cfgPath string // path of the loaded config file, for SIGHUP reload
}

type UserConfig struct {
	Name        string `json:"name"`
	Key         string `json:"key"`
	MaxSessions int    `json:"max_sessions,omitempty"` // per-user session cap override; 0 = use Limits.MaxSessionsPerUser
	MaxUDPMbps  int    `json:"max_udp_mbps,omitempty"` // per-user Brutal cap override; 0 = use Limits.MaxUDPMbps
}

// TLSConfig is the server's own certificate, exactly as for a web server.
// A CA-issued certificate for a domain that points at this server is the
// recommended setup; `snowlink-server selfsign` makes a self-signed one for
// servers without a domain (clients then pin it).
type TLSConfig struct {
	Cert string `json:"cert"` // PEM certificate chain (fullchain.pem)
	Key  string `json:"key"`  // PEM private key
	// Name clients put in SNI; default: first DNS name of the certificate
	// (with acme: the first domain).
	ServerName string `json:"server_name,omitempty"`
	// ACME issues and renews a free certificate automatically (Let's
	// Encrypt / ZeroSSL). Cert/Key may be left empty; when given they are
	// served until the first ACME certificate exists.
	ACME *ACMEConfig `json:"acme,omitempty"`
}

type CoverConfig struct {
	// Deprecated and ignored (was the SNI list of the removed handshake).
	SNI []string `json:"sni,omitempty"`
	// Plain-HTTP host:port (e.g. a local nginx on 127.0.0.1:8080) that serves
	// every TLS/QUIC client that does not authenticate. Empty = built-in 404 site.
	Upstream string `json:"upstream,omitempty"`
	// HTTP2 advertises ALPN "h2" on the TCP TLS front (reverse-proxied to Upstream or 404).
	HTTP2 bool `json:"http2,omitempty"`
}

type DNSConfig struct {
	Servers   []string `json:"servers,omitempty"` // "1.1.1.1:53"; empty = system resolver
	Prefer    string   `json:"prefer,omitempty"`  // "ipv4" | "ipv6" | ""
	CacheSize int      `json:"cache_size,omitempty"`
}

type Outbound struct {
	AllowPrivate bool     `json:"allow_private,omitempty"` // allow loopback/private/link-local targets
	BlockPorts   []int    `json:"block_ports,omitempty"`   // destination ports to forbid (e.g. [25])
	BlockDomains []string `json:"block_domains,omitempty"` // destination domain suffixes to forbid
	BlockCIDRs   []string `json:"block_cidrs,omitempty"`   // destination CIDRs to forbid

	blockPrefixes []netip.Prefix
	blockPortSet  map[int]struct{}
	blockDoms     []string
}

type Limits struct {
	MaxSessions          int `json:"max_sessions,omitempty"`            // default 512
	MaxSessionsPerUser   int `json:"max_sessions_per_user,omitempty"`   // default 0 (unlimited, bounded by MaxSessions)
	MaxStreamsPerSession int `json:"max_streams_per_session,omitempty"` // default 256
	MaxFallbacks         int `json:"max_fallbacks,omitempty"`           // concurrent fallback relays, default 256
	MemoryMB             int `json:"memory_mb,omitempty"`               // receive buffer budget; windows stop growing when it is in use, default 256
	MaxUDPMbps           int `json:"max_udp_mbps,omitempty"`            // cap on the Brutal send rate a client may request; 0 = no cap
}

// Load reads and validates a config file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := json.NewDecoder(bytesReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	// relative certificate paths are relative to the config file
	if c.TLS.Cert != "" && !filepath.IsAbs(c.TLS.Cert) {
		c.TLS.Cert = filepath.Join(filepath.Dir(path), c.TLS.Cert)
	}
	if c.TLS.Key != "" && !filepath.IsAbs(c.TLS.Key) {
		c.TLS.Key = filepath.Join(filepath.Dir(path), c.TLS.Key)
	}
	c.cfgDir = filepath.Dir(path)
	c.cfgPath = path
	return &c, c.Validate()
}

// SourcePath returns the file path passed to Load ("" for programmatic configs).
func (c *Config) SourcePath() string { return c.cfgPath }

// Validate checks and fills defaults.
func (c *Config) Validate() error {
	if len(c.Listen) > 0 { // unified addresses come first: their port is the node's main port
		tcp, udp := append([]string{}, c.Listen...), append([]string{}, c.Listen...)
		for _, a := range c.ListenTCP {
			if !containsStr(tcp, a) {
				tcp = append(tcp, a)
			}
		}
		for _, a := range c.ListenUDP {
			if !containsStr(udp, a) {
				udp = append(udp, a)
			}
		}
		c.ListenTCP, c.ListenUDP = tcp, udp
	}
	c.Listen = nil
	if c.UDPHopPorts != "" {
		if _, _, err := parseHopRange(c.UDPHopPorts); err != nil {
			return fmt.Errorf("config: %w", err)
		}
		if len(c.ListenUDP) == 0 {
			return errors.New("config: udp_hop_ports needs a UDP listen address")
		}
	}
	if err := c.Subscription.validate(); err != nil {
		return err
	}
	if len(c.Users) == 0 {
		return errors.New("config: no users")
	}
	seen := map[string]bool{}
	for _, u := range c.Users {
		if u.Name == "" || seen[u.Name] {
			return fmt.Errorf("config: user name %q empty or duplicated", u.Name)
		}
		seen[u.Name] = true
		if _, err := snowlink.DecodeKey(u.Key); err != nil {
			return fmt.Errorf("config: user %s: %w", u.Name, err)
		}
	}
	if c.Certs == nil {
		var manual *tlsx.CertStore
		if c.TLS.Cert != "" || c.TLS.Key != "" || c.TLS.ACME == nil {
			if c.TLS.Cert == "" || c.TLS.Key == "" {
				return errors.New("config: tls.cert and tls.key are required (use a real certificate, tls.acme, or `snowlink-server selfsign`)")
			}
			cs, err := tlsx.LoadCert(c.TLS.Cert, c.TLS.Key)
			if err != nil {
				return fmt.Errorf("config: tls: %w", err)
			}
			manual = cs
		}
		c.Certs = manual
		if c.TLS.ACME != nil {
			dir := c.cfgDir
			if dir == "" {
				dir, _ = os.Getwd()
			}
			if err := c.TLS.ACME.validate(dir); err != nil {
				return err
			}
			m, err := newACMEManager(c.TLS.ACME, c.LogLevel)
			if err != nil {
				return err
			}
			if c.Certs, err = m.store(manual); err != nil {
				return err
			}
			c.acme = m
		}
	}
	if c.TLS.ServerName == "" {
		c.TLS.ServerName = strings.TrimPrefix(c.Certs.Name(), "*.")
	}
	if len(c.PadTargets) > 16 {
		return errors.New("config: pad_targets supports at most 16 entries")
	}
	for _, pt := range c.PadTargets {
		if pt[0] < 0 || pt[1] < pt[0] || pt[1] > 1400 {
			return fmt.Errorf("config: bad pad_targets entry %v (need 0 <= min <= max <= 1400)", pt)
		}
	}
	if c.Limits.MaxUDPMbps < 0 || c.Limits.MaxSessionsPerUser < 0 {
		return errors.New("config: negative limit")
	}
	for _, u := range c.Users {
		if u.MaxSessions < 0 || u.MaxUDPMbps < 0 {
			return fmt.Errorf("config: user %s: negative limit", u.Name)
		}
	}
	if len(c.Outbound.BlockPorts) > 0 {
		c.Outbound.blockPortSet = make(map[int]struct{}, len(c.Outbound.BlockPorts))
		for _, p := range c.Outbound.BlockPorts {
			if p <= 0 || p > 65535 {
				return fmt.Errorf("config: outbound.block_ports: bad port %d", p)
			}
			c.Outbound.blockPortSet[p] = struct{}{}
		}
	}
	if len(c.Outbound.BlockDomains) > 0 {
		c.Outbound.blockDoms = make([]string, 0, len(c.Outbound.BlockDomains))
		for _, d := range c.Outbound.BlockDomains {
			d = strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), "."), ".")
			if d != "" {
				c.Outbound.blockDoms = append(c.Outbound.blockDoms, d)
			}
		}
	}
	if len(c.Outbound.BlockCIDRs) > 0 {
		c.Outbound.blockPrefixes = make([]netip.Prefix, 0, len(c.Outbound.BlockCIDRs))
		for _, s := range c.Outbound.BlockCIDRs {
			p, err := netip.ParsePrefix(strings.TrimSpace(s))
			if err != nil {
				return fmt.Errorf("config: outbound.block_cidrs %q: %w", s, err)
			}
			c.Outbound.blockPrefixes = append(c.Outbound.blockPrefixes, p.Masked())
		}
	}
	if c.Limits.MaxSessions == 0 {
		c.Limits.MaxSessions = 512
	}
	if c.Limits.MaxStreamsPerSession == 0 {
		c.Limits.MaxStreamsPerSession = 256
	}
	if c.Limits.MaxFallbacks == 0 {
		c.Limits.MaxFallbacks = 256
	}
	if c.Limits.MemoryMB == 0 {
		c.Limits.MemoryMB = 256
	}
	if c.Congestion == "" {
		c.Congestion = "bbr"
	}
	if c.NotsentLowat == 0 {
		c.NotsentLowat = 128 << 10
	}
	if c.DNS.CacheSize == 0 {
		c.DNS.CacheSize = 4096
	}
	return nil
}

func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
