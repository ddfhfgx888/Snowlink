package snowlink

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ParseURI parses a snowlink:// share URI. Unknown query parameters are ignored.
func ParseURI(s string) (ClientConfig, error) {
	var c ClientConfig
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return c, fmt.Errorf("snowlink: bad uri: %w", err)
	}
	if u.Scheme != "snowlink" {
		return c, fmt.Errorf("snowlink: scheme must be snowlink://, got %q", u.Scheme)
	}
	if u.User == nil {
		return c, fmt.Errorf("snowlink: uri has no key")
	}
	c.Key = u.User.Username()
	c.Server = u.Hostname()
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return c, fmt.Errorf("snowlink: bad port %q", p)
		}
		c.Ports = []int{n}
	}
	q := u.Query()
	if v := q.Get("ports"); v != "" {
		ps, err := parsePortsLimit(v, MaxTCPPorts)
		if err != nil {
			return c, err
		}
		c.Ports = mergePorts(c.Ports, ps)
	}
	if v := q.Get("udp"); v != "" {
		ps, err := parsePortsLimit(v, 65535)
		if err != nil {
			return c, err
		}
		c.UDPPorts = ps
		if strings.Contains(v, "-") && len(ps) > 1 {
			// a port range means a DNAT'd hopping range, as in Hysteria 2
			c.UDPHopInterval = DefaultHopInterval
		}
	}
	if v := q.Get("hop"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			n, err2 := strconv.Atoi(v) // plain seconds
			if err2 != nil || n < 0 {
				return c, fmt.Errorf("snowlink: bad hop %q", v)
			}
			d = time.Duration(n) * time.Second
		}
		if d < 0 {
			return c, fmt.Errorf("snowlink: bad hop %q", v)
		}
		c.UDPHopInterval = d
	}
	if v := q.Get("alt"); v != "" {
		for _, a := range strings.Split(v, ",") {
			a = strings.TrimSpace(strings.Trim(strings.TrimSpace(a), "[]"))
			if a != "" {
				c.AltServers = append(c.AltServers, a)
			}
		}
	}
	c.SNI = q.Get("sni")
	c.QUICSNI = q.Get("qsni")
	c.CertPin = q.Get("pin")
	c.UDPSplit = q.Get("split") == "1"
	c.Fingerprint = q.Get("fp")
	switch q.Get("udpmode") {
	case "", "auto":
		c.UDPMode = UDPAuto
	case "off", "tcp": // "tcp" / "udp": the single-mode names shown in menus; FormatURI keeps writing off/force so older clients still parse the link
		c.UDPMode = UDPOff
	case "force", "udp":
		c.UDPMode = UDPForce
	default:
		return c, fmt.Errorf("snowlink: bad udpmode %q", q.Get("udpmode"))
	}
	switch q.Get("cc") {
	case "", "stable":
		c.Congestion = Stable
	case "aggressive":
		c.Congestion = Aggressive
	default:
		return c, fmt.Errorf("snowlink: bad cc %q", q.Get("cc"))
	}
	if v := q.Get("up"); v != "" {
		if c.UpMbps, err = strconv.Atoi(v); err != nil {
			return c, fmt.Errorf("snowlink: bad up %q", v)
		}
	}
	if v := q.Get("down"); v != "" {
		if c.DownMbps, err = strconv.Atoi(v); err != nil {
			return c, fmt.Errorf("snowlink: bad down %q", v)
		}
	}
	c.Name = u.Fragment
	return c, c.Validate()
}

// FormatURI renders c as a share URI. Platform hooks are not included.
func FormatURI(c ClientConfig) string {
	host := c.Server
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := 443
	if len(c.Ports) > 0 {
		port = c.Ports[0]
	}
	q := url.Values{}
	if len(c.Ports) > 1 {
		q.Set("ports", joinPorts(c.Ports))
	}
	if len(c.UDPPorts) > 0 {
		udp := joinPorts(c.UDPPorts)
		q.Set("udp", udp)
		hasRange := strings.Contains(udp, "-")
		implied := time.Duration(0)
		if hasRange {
			implied = DefaultHopInterval
		}
		if len(c.UDPPorts) > 1 && c.UDPHopInterval != implied {
			q.Set("hop", c.UDPHopInterval.String())
		}
	}
	if len(c.AltServers) > 0 {
		alts := make([]string, len(c.AltServers))
		for i, a := range c.AltServers {
			if strings.Contains(a, ":") {
				a = "[" + a + "]"
			}
			alts[i] = a
		}
		q.Set("alt", strings.Join(alts, ","))
	}
	if c.SNI != "" && c.SNI != c.Server {
		q.Set("sni", c.SNI)
	}
	if c.CertPin != "" {
		q.Set("pin", c.CertPin)
	}
	if c.UDPSplit {
		q.Set("split", "1")
	}
	if c.QUICSNI != "" && c.QUICSNI != c.SNI {
		q.Set("qsni", c.QUICSNI)
	}
	if c.Fingerprint != "" && c.Fingerprint != "chrome" {
		q.Set("fp", c.Fingerprint)
	}
	if c.UDPMode != UDPAuto {
		q.Set("udpmode", c.UDPMode.String())
	}
	if c.Congestion != Stable {
		q.Set("cc", c.Congestion.String())
	}
	if c.UpMbps > 0 {
		q.Set("up", strconv.Itoa(c.UpMbps))
	}
	if c.DownMbps > 0 {
		q.Set("down", strconv.Itoa(c.DownMbps))
	}
	u := url.URL{Scheme: "snowlink", User: url.User(c.Key), Host: net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port)), RawQuery: q.Encode(), Fragment: c.Name}
	return u.String()
}

// parsePortsLimit parses "443,8443,20000-20100" up to maxPorts distinct ports.
func parsePortsLimit(v string, maxPorts int) ([]int, error) {
	var out []int
	one := func(s string) (int, error) {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n <= 0 || n > 65535 {
			return 0, fmt.Errorf("snowlink: bad port %q", s)
		}
		return n, nil
	}
	seen := map[int]bool{}
	add := func(n int) error {
		if !seen[n] {
			if len(out) >= maxPorts {
				return fmt.Errorf("snowlink: too many ports (max %d)", maxPorts)
			}
			seen[n] = true
			out = append(out, n)
		}
		return nil
	}
	for _, s := range strings.Split(v, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if a, b, ok := strings.Cut(s, "-"); ok {
			lo, err := one(a)
			if err != nil {
				return nil, err
			}
			hi, err := one(b)
			if err != nil || hi < lo {
				return nil, fmt.Errorf("snowlink: bad port range %q", s)
			}
			if hi-lo+1 > maxPorts {
				return nil, fmt.Errorf("snowlink: port range %q exceeds limit %d", s, maxPorts)
			}
			for n := lo; n <= hi; n++ {
				if err := add(n); err != nil {
					return nil, err
				}
			}
			continue
		}
		n, err := one(s)
		if err != nil {
			return nil, err
		}
		if err := add(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func mergePorts(a, b []int) []int {
	seen := map[int]bool{}
	var out []int
	for _, p := range append(append([]int{}, a...), b...) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// joinPorts writes runs of three or more consecutive ports as a range.
func joinPorts(ps []int) string {
	var s []string
	for i := 0; i < len(ps); {
		j := i
		for j+1 < len(ps) && ps[j+1] == ps[j]+1 {
			j++
		}
		if j-i >= 2 {
			s = append(s, strconv.Itoa(ps[i])+"-"+strconv.Itoa(ps[j]))
		} else {
			for k := i; k <= j; k++ {
				s = append(s, strconv.Itoa(ps[k]))
			}
		}
		i = j + 1
	}
	return strings.Join(s, ",")
}
