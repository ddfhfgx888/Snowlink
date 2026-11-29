// Package route implements ordered rule matching for the client core.
package route

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"sort"
	"strings"
)

// GeoIP holds CIDR sets keyed by lower-case country/group code.
type GeoIP struct {
	sets map[string]*cidrSet
}

type cidrSet struct {
	// by prefix length -> masked address set (separate tables for v4/v6 via Addr key).
	lens  []int
	table map[int]map[netip.Addr]struct{}
}

func newCIDRSet() *cidrSet { return &cidrSet{table: map[int]map[netip.Addr]struct{}{}} }

func (s *cidrSet) add(p netip.Prefix) {
	p = p.Masked()
	bits := p.Bits()
	if p.Addr().Is6() {
		bits += 1000 // keep v4 and v6 length spaces apart
	}
	m := s.table[bits]
	if m == nil {
		m = map[netip.Addr]struct{}{}
		s.table[bits] = m
		s.lens = append(s.lens, bits)
		sort.Sort(sort.Reverse(sort.IntSlice(s.lens)))
	}
	m[p.Addr()] = struct{}{}
}

func (s *cidrSet) contains(a netip.Addr) bool {
	a = a.Unmap()
	for _, l := range s.lens {
		if a.Is6() != (l >= 1000) {
			continue
		}
		bits := l
		if bits >= 1000 {
			bits -= 1000
		}
		p, err := a.Prefix(bits)
		if err != nil {
			continue
		}
		if _, ok := s.table[l][p.Addr()]; ok {
			return true
		}
	}
	return false
}

// Contains reports whether ip is in the set named code.
func (g *GeoIP) Contains(code string, ip netip.Addr) bool {
	if g == nil {
		return false
	}
	s := g.sets[strings.ToLower(code)]
	return s != nil && s.contains(ip)
}

// Has reports whether the code exists.
func (g *GeoIP) Has(code string) bool {
	if g == nil {
		return false
	}
	_, ok := g.sets[strings.ToLower(code)]
	return ok
}

func openMaybeGzip(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".gz") {
		zr, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		return struct {
			io.Reader
			io.Closer
		}{zr, closerFunc(func() error { zr.Close(); return f.Close() })}, nil
	}
	return f, nil
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// LoadGeoIP reads the text format: "[CN]" sections followed by one CIDR or IP per line.
func LoadGeoIP(path string) (*GeoIP, error) {
	r, err := openMaybeGzip(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return ParseGeoIP(r)
}

func ParseGeoIP(r io.Reader) (*GeoIP, error) {
	g := &GeoIP{sets: map[string]*cidrSet{}}
	var cur *cidrSet
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	ln := 0
	for sc.Scan() {
		ln++
		line := stripComment(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			name := strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			cur = g.sets[name]
			if cur == nil {
				cur = newCIDRSet()
				g.sets[name] = cur
			}
			continue
		}
		if cur == nil {
			return nil, fmt.Errorf("geoip line %d: entry before any [section]", ln)
		}
		p, err := parsePrefixOrAddr(line)
		if err != nil {
			return nil, fmt.Errorf("geoip line %d: %w", ln, err)
		}
		cur.add(p)
	}
	return g, sc.Err()
}

func parsePrefixOrAddr(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		return netip.ParsePrefix(s)
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func stripComment(s string) string {
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// Geosite holds domain groups keyed by lower-case name.
type Geosite struct {
	groups map[string]*siteGroup
}

type siteGroup struct {
	suffix   map[string]struct{}
	full     map[string]struct{}
	keywords []string
	regexps  []*regexp.Regexp
	includes []string
}

// Has reports whether the group exists.
func (g *Geosite) Has(name string) bool {
	if g == nil {
		return false
	}
	_, ok := g.groups[strings.ToLower(name)]
	return ok
}

// Match reports whether host (lower-case, no trailing dot) is in the group.
func (g *Geosite) Match(name, host string) bool {
	if g == nil {
		return false
	}
	return g.match(strings.ToLower(name), host, 0)
}

func (g *Geosite) match(name, host string, depth int) bool {
	grp := g.groups[name]
	if grp == nil || depth > 8 {
		return false
	}
	if _, ok := grp.full[host]; ok {
		return true
	}
	for h := host; ; {
		if _, ok := grp.suffix[h]; ok {
			return true
		}
		i := strings.IndexByte(h, '.')
		if i < 0 {
			break
		}
		h = h[i+1:]
	}
	for _, k := range grp.keywords {
		if strings.Contains(host, k) {
			return true
		}
	}
	for _, re := range grp.regexps {
		if re.MatchString(host) {
			return true
		}
	}
	for _, inc := range grp.includes {
		if g.match(inc, host, depth+1) {
			return true
		}
	}
	return false
}

// LoadGeosite reads the text format described in CLIENTCORE-API.md.
func LoadGeosite(path string) (*Geosite, error) {
	r, err := openMaybeGzip(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return ParseGeosite(r)
}

func ParseGeosite(r io.Reader) (*Geosite, error) {
	g := &Geosite{groups: map[string]*siteGroup{}}
	var cur *siteGroup
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	ln := 0
	for sc.Scan() {
		ln++
		line := sc.Text()
		// '#' starts a comment except inside regexp: entries (they may legitimately hold '#', rare; we do not support it).
		line = stripComment(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			name := strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			cur = g.groups[name]
			if cur == nil {
				cur = &siteGroup{suffix: map[string]struct{}{}, full: map[string]struct{}{}}
				g.groups[name] = cur
			}
			continue
		}
		if cur == nil {
			return nil, fmt.Errorf("geosite line %d: entry before any [section]", ln)
		}
		kind, val, ok := strings.Cut(line, ":")
		if !ok {
			kind, val = "domain", line
		}
		val = strings.TrimSpace(val)
		// strip optional attribute suffix such as "@cn"
		if i := strings.IndexByte(val, ' '); i >= 0 {
			val = val[:i]
		}
		switch strings.ToLower(kind) {
		case "domain":
			cur.suffix[strings.ToLower(val)] = struct{}{}
		case "full":
			cur.full[strings.ToLower(val)] = struct{}{}
		case "keyword":
			cur.keywords = append(cur.keywords, strings.ToLower(val))
		case "regexp":
			re, err := regexp.Compile(val)
			if err != nil {
				return nil, fmt.Errorf("geosite line %d: %w", ln, err)
			}
			cur.regexps = append(cur.regexps, re)
		case "include":
			cur.includes = append(cur.includes, strings.ToLower(val))
		default:
			return nil, fmt.Errorf("geosite line %d: unknown entry kind %q", ln, kind)
		}
	}
	return g, sc.Err()
}
