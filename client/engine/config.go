// Package engine ties routing, DNS, local proxies, TUN and the upstream together.
package engine

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"

	"snowlink.local/client/route"
)

type Mode string

const (
	ModeRule   Mode = "rule"
	ModeGlobal Mode = "global"
	ModeDirect Mode = "direct"
)

type Config struct {
	Mode          Mode         `json:"mode,omitempty"`
	Profile       string       `json:"profile,omitempty"` // snowlink:// URI; ignored when Options.Upstream is set
	Inbound       InboundCfg   `json:"inbound"`
	DNS           DNSCfg       `json:"dns"`
	TUN           TUNCfg       `json:"tun"`
	Rules         []route.Rule `json:"rules,omitempty"`
	Final         route.Action `json:"final,omitempty"`
	BypassPrivate *bool        `json:"bypass_private,omitempty"`
	Geo           GeoCfg       `json:"geo"`
	DataDir       string       `json:"data_dir,omitempty"`
	LogLevel      string       `json:"log_level,omitempty"`
}

type InboundCfg struct {
	Socks    string `json:"socks,omitempty"`
	HTTP     string `json:"http,omitempty"`
	AllowLAN bool   `json:"allow_lan,omitempty"`
	Auth     struct {
		User string `json:"user,omitempty"`
		Pass string `json:"pass,omitempty"`
	} `json:"auth"`
}

type DNSCfg struct {
	Mode      string   `json:"mode,omitempty"` // fakeip | remote
	FakeIPv4  string   `json:"fakeip_v4,omitempty"`
	FakeIPv6  *string  `json:"fakeip_v6,omitempty"` // "" disables; nil = default
	ProxyDNS  string   `json:"proxy_dns,omitempty"`
	DirectDNS []string `json:"direct_dns,omitempty"`
	BlockAAAA bool     `json:"block_aaaa,omitempty"`
	TTL       uint32   `json:"fakeip_ttl,omitempty"`
	Hijack    *bool    `json:"hijack,omitempty"`
}

type TUNCfg struct {
	Enabled       bool     `json:"enabled,omitempty"`
	Name          string   `json:"name,omitempty"`
	Address       string   `json:"address,omitempty"`
	AddressV6     string   `json:"address_v6,omitempty"`
	MTU           int      `json:"mtu,omitempty"`
	FD            int      `json:"fd"` // -1 = create device by name; Android passes the VpnService fd
	AutoRoute     *bool    `json:"auto_route,omitempty"`
	StrictRoute   *bool    `json:"strict_route,omitempty"`
	ExcludeRoutes []string `json:"exclude_routes,omitempty"`
}

type GeoCfg struct {
	GeoIPFile   string `json:"geoip_file,omitempty"`
	GeositeFile string `json:"geosite_file,omitempty"`
}

func ptr[T any](v T) *T { return &v }

// WithDefaults returns a copy with every unset field filled in.
func (c Config) WithDefaults() Config {
	if c.Mode == "" {
		c.Mode = ModeRule
	}
	if c.Final == "" {
		c.Final = route.Proxy
	}
	if c.BypassPrivate == nil {
		c.BypassPrivate = ptr(true)
	}
	if c.DNS.Mode == "" {
		c.DNS.Mode = "fakeip"
	}
	if c.DNS.FakeIPv4 == "" {
		c.DNS.FakeIPv4 = "198.18.0.0/15"
	}
	if c.DNS.FakeIPv6 == nil {
		c.DNS.FakeIPv6 = ptr("fd7a:7a6e:6f77::/64")
	}
	if c.DNS.ProxyDNS == "" {
		c.DNS.ProxyDNS = "https://1.1.1.1/dns-query"
	}
	if len(c.DNS.DirectDNS) == 0 {
		c.DNS.DirectDNS = []string{"system"}
	}
	if c.DNS.TTL == 0 {
		c.DNS.TTL = 1
	}
	if c.DNS.Hijack == nil {
		c.DNS.Hijack = ptr(true)
	}
	if c.TUN.Name == "" {
		c.TUN.Name = "snowlink0"
	}
	if c.TUN.Address == "" {
		c.TUN.Address = "198.18.0.1/15"
	}
	if c.TUN.AddressV6 == "" {
		c.TUN.AddressV6 = "fd7a:7a6e:6f77::1/64"
	}
	if c.TUN.MTU == 0 {
		c.TUN.MTU = 1400
	}
	if c.TUN.AutoRoute == nil {
		c.TUN.AutoRoute = ptr(true)
	}
	if c.TUN.StrictRoute == nil {
		c.TUN.StrictRoute = ptr(true)
	}
	if c.LogLevel == "" {
		c.LogLevel = "info"
	}
	return c
}

// Validate checks a defaulted config.
func (c Config) Validate() error {
	switch c.Mode {
	case ModeRule, ModeGlobal, ModeDirect:
	default:
		return fmt.Errorf("bad mode %q", c.Mode)
	}
	if c.DNS.Mode != "fakeip" && c.DNS.Mode != "remote" {
		return fmt.Errorf("bad dns.mode %q", c.DNS.Mode)
	}
	if p4, err := netip.ParsePrefix(c.DNS.FakeIPv4); err != nil {
		return fmt.Errorf("dns.fakeip_v4: %w", err)
	} else if !p4.Addr().Is4() || p4.Bits() > 29 {
		return fmt.Errorf("dns.fakeip_v4 %q must be an IPv4 prefix <= /29", c.DNS.FakeIPv4)
	}
	if c.DNS.FakeIPv6 != nil && *c.DNS.FakeIPv6 != "" {
		if p6, err := netip.ParsePrefix(*c.DNS.FakeIPv6); err != nil {
			return fmt.Errorf("dns.fakeip_v6: %w", err)
		} else if !p6.Addr().Is6() || p6.Bits() > 125 {
			return fmt.Errorf("dns.fakeip_v6 %q must be an IPv6 prefix <= /125", *c.DNS.FakeIPv6)
		}
	}
	for _, a := range []string{c.Inbound.Socks, c.Inbound.HTTP} {
		if a == "" {
			continue
		}
		ap, err := netip.ParseAddrPort(a)
		if err != nil {
			return fmt.Errorf("inbound address %q: %w", a, err)
		}
		if !c.Inbound.AllowLAN && !ap.Addr().IsLoopback() {
			return fmt.Errorf("inbound address %q is not loopback; set inbound.allow_lan to expose it", a)
		}
	}
	if c.TUN.Enabled {
		if c.TUN.FD < 0 && !isSafeTUNName(c.TUN.Name) {
			return fmt.Errorf("tun.name %q: must be 1..31 ASCII letters, digits, '_', '.', or '-'", c.TUN.Name)
		}
		if p4, err := netip.ParsePrefix(c.TUN.Address); err != nil {
			return fmt.Errorf("tun.address: %w", err)
		} else if !p4.Addr().Is4() {
			return fmt.Errorf("tun.address %q must be IPv4", c.TUN.Address)
		}
		if c.TUN.AddressV6 != "" {
			if p6, err := netip.ParsePrefix(c.TUN.AddressV6); err != nil {
				return fmt.Errorf("tun.address_v6: %w", err)
			} else if !p6.Addr().Is6() {
				return fmt.Errorf("tun.address_v6 %q must be IPv6", c.TUN.AddressV6)
			}
		}
		for _, r := range c.TUN.ExcludeRoutes {
			if _, err := netip.ParsePrefix(r); err != nil {
				return fmt.Errorf("tun.exclude_routes %q: %w", r, err)
			}
		}
	}
	if !c.Final.IsValid() {
		return fmt.Errorf("bad final action %q", c.Final)
	}
	return nil
}

func isSafeTUNName(name string) bool {
	if len(name) == 0 || len(name) > 31 {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' || ch == '.' {
			continue
		}
		return false
	}
	return true
}

// ParseConfig decodes JSON, rejecting unknown fields (typos in a UI-written file should be loud).
func ParseConfig(b []byte) (Config, error) {
	var c Config
	c.TUN.FD = -1
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	c = c.WithDefaults()
	return c, c.Validate()
}
