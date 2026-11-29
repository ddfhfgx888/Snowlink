package route

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// Action is what to do with a connection.
type Action string

const (
	Proxy  Action = "proxy"
	Direct Action = "direct"
	Block  Action = "block"
)

func (a Action) valid() bool { return a == Proxy || a == Direct || a == Block }

// Rule is one entry of the ordered rule list.
type Rule struct {
	Type   string `json:"type"`
	Value  string `json:"value"`
	Action Action `json:"action"`
	Invert bool   `json:"invert,omitempty"`
}

// Target describes the connection being routed.
type Target struct {
	Host    string     // domain name, lower-case, no trailing dot; empty when only an IP is known
	IP      netip.Addr // may be invalid when only a domain is known
	Port    int
	Network string // "tcp" or "udp"
}

// Decision is the routing result.
type Decision struct {
	Action Action `json:"action"`
	Rule   string `json:"rule"` // human readable, e.g. "#3 geosite:cn", "bypass_private", "final", "mode:global"
}

type compiled struct {
	rule  Rule
	index int
	match func(t Target, m *Matcher) bool
}

// Matcher evaluates rules in order.
type Matcher struct {
	rules         []compiled
	final         Action
	bypassPrivate bool
	geoip         *GeoIP
	geosite       *Geosite
	Warnings      []string
}

// Options for New.
type Options struct {
	Rules         []Rule
	Final         Action // default Proxy
	BypassPrivate bool
	GeoIP         *GeoIP
	Geosite       *Geosite
}

var privateNets = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.168.0.0/16", "224.0.0.0/4", "255.255.255.255/32", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// IsPrivate reports loopback/private/link-local/multicast addresses.
func IsPrivate(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range privateNets {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// New compiles the rule list. Unknown rule types or bad values are errors.
// Missing geo data is not an error: the rule never matches and a warning is recorded.
func New(o Options) (*Matcher, error) {
	m := &Matcher{final: o.Final, bypassPrivate: o.BypassPrivate, geoip: o.GeoIP, geosite: o.Geosite}
	if m.final == "" {
		m.final = Proxy
	}
	if !m.final.valid() {
		return nil, fmt.Errorf("route: bad final action %q", o.Final)
	}
	for i, r := range o.Rules {
		if !r.Action.valid() {
			return nil, fmt.Errorf("route: rule #%d: bad action %q", i+1, r.Action)
		}
		fn, warn, err := compileRule(r, o)
		if err != nil {
			return nil, fmt.Errorf("route: rule #%d (%s:%s): %w", i+1, r.Type, r.Value, err)
		}
		if warn != "" {
			m.Warnings = append(m.Warnings, fmt.Sprintf("rule #%d: %s", i+1, warn))
		}
		if r.Invert {
			inner := fn
			fn = func(t Target, m *Matcher) bool { return !inner(t, m) }
		}
		m.rules = append(m.rules, compiled{rule: r, index: i + 1, match: fn})
	}
	return m, nil
}

func compileRule(r Rule, o Options) (func(Target, *Matcher) bool, string, error) {
	v := strings.TrimSpace(r.Value)
	switch r.Type {
	case "domain":
		v = normHost(v)
		return func(t Target, _ *Matcher) bool { return t.Host != "" && t.Host == v }, "", nil
	case "domain_suffix":
		v = strings.TrimPrefix(normHost(v), ".")
		return func(t Target, _ *Matcher) bool {
			return t.Host != "" && (t.Host == v || strings.HasSuffix(t.Host, "."+v))
		}, "", nil
	case "domain_keyword":
		v = strings.ToLower(v)
		return func(t Target, _ *Matcher) bool { return t.Host != "" && strings.Contains(t.Host, v) }, "", nil
	case "domain_regex":
		re, err := regexp.Compile(v)
		if err != nil {
			return nil, "", err
		}
		return func(t Target, _ *Matcher) bool { return t.Host != "" && re.MatchString(t.Host) }, "", nil
	case "ip_cidr":
		p, err := parsePrefixOrAddr(v)
		if err != nil {
			return nil, "", err
		}
		return func(t Target, _ *Matcher) bool { return t.IP.IsValid() && p.Contains(t.IP.Unmap()) }, "", nil
	case "geoip":
		warn := ""
		if !o.GeoIP.Has(v) {
			warn = fmt.Sprintf("geoip group %q not loaded; rule will not match", v)
		}
		return func(t Target, m *Matcher) bool { return t.IP.IsValid() && m.geoip.Contains(v, t.IP) }, warn, nil
	case "geosite":
		warn := ""
		if !o.Geosite.Has(v) {
			warn = fmt.Sprintf("geosite group %q not loaded; rule will not match", v)
		}
		return func(t Target, m *Matcher) bool { return t.Host != "" && m.geosite.Match(v, t.Host) }, warn, nil
	case "port":
		lo, hi, err := parsePortRange(v)
		if err != nil {
			return nil, "", err
		}
		return func(t Target, _ *Matcher) bool { return t.Port >= lo && t.Port <= hi }, "", nil
	case "network":
		v = strings.ToLower(v)
		if v != "tcp" && v != "udp" {
			return nil, "", fmt.Errorf("network must be tcp or udp")
		}
		return func(t Target, _ *Matcher) bool { return t.Network == v }, "", nil
	}
	return nil, "", fmt.Errorf("unknown rule type %q", r.Type)
}

func parsePortRange(s string) (int, int, error) {
	a, b, isRange := strings.Cut(s, "-")
	lo, err := strconv.Atoi(strings.TrimSpace(a))
	if err != nil {
		return 0, 0, fmt.Errorf("bad port %q", s)
	}
	hi := lo
	if isRange {
		if hi, err = strconv.Atoi(strings.TrimSpace(b)); err != nil {
			return 0, 0, fmt.Errorf("bad port %q", s)
		}
	}
	if lo < 0 || hi > 65535 || lo > hi {
		return 0, 0, fmt.Errorf("bad port range %q", s)
	}
	return lo, hi, nil
}

func normHost(s string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".") }

// Match returns the first matching rule's action.
func (m *Matcher) Match(t Target) Decision {
	t.Host = normHost(t.Host)
	if t.Network == "" {
		t.Network = "tcp"
	}
	if m.bypassPrivate && t.IP.IsValid() && IsPrivate(t.IP) && t.Host == "" {
		return Decision{Direct, "bypass_private"}
	}
	for _, c := range m.rules {
		if c.match(t, m) {
			return Decision{c.rule.Action, fmt.Sprintf("#%d %s:%s", c.index, c.rule.Type, c.rule.Value)}
		}
	}
	return Decision{m.final, "final"}
}

// SplitHostPort parses "host:port" into a Target (IP literal or domain).
func ParseTarget(hostport, network string) (Target, error) {
	h, p, err := splitHostPort(hostport)
	if err != nil {
		return Target{}, err
	}
	t := Target{Port: p, Network: network}
	if a, err := netip.ParseAddr(h); err == nil {
		t.IP = a.Unmap()
	} else {
		t.Host = normHost(h)
	}
	return t, nil
}

func splitHostPort(s string) (string, int, error) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return "", 0, fmt.Errorf("missing port in %q", s)
	}
	h := strings.Trim(s[:i], "[]")
	p, err := strconv.Atoi(s[i+1:])
	if err != nil || p < 0 || p > 65535 {
		return "", 0, fmt.Errorf("bad port in %q", s)
	}
	return h, p, nil
}

// IsValid reports whether a is a known action.
func (a Action) IsValid() bool { return a.valid() }
