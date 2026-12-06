package server

// Adaptive subscription endpoint: one secret URL that hands every client the
// format it understands, picked from the User-Agent (or ?target=):
//
//	clash   — a complete mihomo/Clash YAML profile (Clash Verge, OpenClash,
//	          Mihomo Party, FlClash …) with `type: snowlink` proxies
//	singbox — a complete sing-box/snowbox JSON config with `type: snowlink` outbounds
//	v2ray   — base64 of the snowlink:// links, one per line (v2rayN, v2rayNG; the default)
//	plain   — the same links without base64
//
// It is served over HTTPS with the node's own certificate on a separate TCP
// port; every other path gets the same 404 as the built-in cover site.

import (
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	snowlink "snowlink.local/api"
)

// SubscriptionConfig turns on the subscription endpoint.
type SubscriptionConfig struct {
	// TCP addresses to serve HTTPS on, e.g. ["0.0.0.0:2096", "[::]:2096"]. Empty = off.
	Listen []string `json:"listen,omitempty"`
	// Secret path: the URL is https://host:port/<token>. At least 16 characters of [A-Za-z0-9_-].
	Token string `json:"token,omitempty"`
	// Public address put into the links (domain or IP), as for `snowlink-server uri -host`.
	Host string `json:"host,omitempty"`
	// Extra share-link query applied to every generated link, e.g. "udpmode=off&up=30&down=200".
	Params string `json:"params,omitempty"`
	// Node name; with several users it becomes "<name>-<user>". Default "snowlink".
	Name string `json:"name,omitempty"`
	// More snowlink:// links included as they are (other servers).
	Links []string `json:"links,omitempty"`
	// Profile-Update-Interval header in hours (default 12).
	UpdateHours int `json:"update_hours,omitempty"`
}

var subTokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

func (sc *SubscriptionConfig) enabled() bool { return sc != nil && len(sc.Listen) > 0 }

func (sc *SubscriptionConfig) validate() error {
	if !sc.enabled() {
		return nil
	}
	if !subTokenRE.MatchString(sc.Token) {
		return errors.New("config: subscription.token must be 16-128 characters of A-Z a-z 0-9 _ -")
	}
	if strings.Trim(sc.Host, "[]") == "" {
		return errors.New("config: subscription.host (the public address put into the links) is required")
	}
	for _, a := range sc.Listen {
		if _, _, err := net.SplitHostPort(a); err != nil {
			return fmt.Errorf("config: subscription.listen %q: %w", a, err)
		}
	}
	if _, err := url.ParseQuery(sc.Params); err != nil {
		return fmt.Errorf("config: subscription.params: %w", err)
	}
	for _, l := range sc.Links {
		if _, err := snowlink.ParseURI(l); err != nil {
			return fmt.Errorf("config: subscription.links: %w", err)
		}
	}
	if sc.UpdateHours < 0 {
		return errors.New("config: subscription.update_hours must be >= 0")
	}
	return nil
}

// SubNode is one entry of the subscription.
type SubNode struct {
	Name   string
	URI    string // canonical snowlink:// link (with the name as fragment)
	Config snowlink.ClientConfig
}

// SubscriptionNodes returns every node of the subscription: one per user of
// this server (with subscription.params applied), then subscription.links.
func (s *Server) SubscriptionNodes() ([]SubNode, error) {
	cfg := s.config()
	sc := cfg.Subscription
	if sc == nil {
		return nil, errors.New("server: no subscription configured")
	}
	params, err := url.ParseQuery(sc.Params)
	if err != nil {
		return nil, err
	}
	base := sc.Name
	if base == "" {
		base = "snowlink"
	}
	var out []SubNode
	// Reserve built-in Clash/sing-box group/outbound names (case-insensitive) to avoid tag collisions.
	used := map[string]bool{
		"proxy":  true,
		"auto":   true,
		"direct": true,
		"reject": true,
	}
	add := func(name, raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		if name == "" {
			name = u.Fragment
		}
		if name == "" {
			name = base
		}
		uniq := name
		for i := 2; used[strings.ToLower(uniq)]; i++ {
			uniq = name + "-" + strconv.Itoa(i)
		}
		used[strings.ToLower(uniq)] = true
		u.Fragment = ""
		c, err := snowlink.ParseURI(u.String())
		if err != nil {
			return err
		}
		c.Name = uniq
		out = append(out, SubNode{Name: uniq, URI: snowlink.FormatURI(c), Config: c})
		return nil
	}
	host := strings.Trim(sc.Host, "[]")
	for _, usr := range cfg.Users {
		raw, err := s.URI(usr.Name, host)
		if err != nil {
			return nil, err
		}
		u, _ := url.Parse(raw)
		q := u.Query()
		for k, v := range params {
			q[k] = v
		}
		u.RawQuery = q.Encode()
		name := base
		if len(cfg.Users) > 1 {
			name = base + "-" + usr.Name
		}
		if err := add(name, u.String()); err != nil {
			return nil, fmt.Errorf("subscription: user %s: %w", usr.Name, err)
		}
	}
	for _, l := range sc.Links {
		if err := add("", strings.TrimSpace(l)); err != nil {
			return nil, fmt.Errorf("subscription: %w", err)
		}
	}
	return out, nil
}

// SubscriptionURL is the address clients subscribe to. With a CA-issued
// certificate the host is the certificate's name, so the client can verify it.
func (s *Server) SubscriptionURL() (string, error) {
	sc := s.cfg.Subscription
	if !sc.enabled() {
		return "", errors.New("server: subscription is not enabled")
	}
	host := strings.Trim(sc.Host, "[]")
	if !s.cfg.Certs.SelfSigned() && s.cfg.TLS.ServerName != "" && net.ParseIP(host) != nil {
		host = s.cfg.TLS.ServerName
	}
	return "https://" + net.JoinHostPort(host, strconv.Itoa(portOf(sc.Listen[0]))) + "/" + sc.Token, nil
}

// Subscription targets.
const (
	SubClash   = "clash"
	SubSingbox = "singbox"
	SubV2ray   = "v2ray"
	SubPlain   = "plain"
)

// SubTarget picks the format: an explicit ?target= wins, else the User-Agent.
// ok is false for an unknown target value.
func SubTarget(target, userAgent string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(target)) {
	case "":
	case "clash", "mihomo", "meta", "clash-meta", "clashmeta", "yaml", "openclash", "stash":
		return SubClash, true
	case "singbox", "sing-box", "snowbox", "json", "sfa", "sfi", "sfm":
		return SubSingbox, true
	case "v2ray", "v2rayn", "v2rayng", "xray", "base64", "b64":
		return SubV2ray, true
	case "plain", "raw", "links", "text", "txt":
		return SubPlain, true
	default:
		return "", false
	}
	ua := strings.ToLower(userAgent)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(ua, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("v2rayn", "v2rayng", "v2ray", "xray"): // v2rayN runs sing-box too, but imports links
		return SubV2ray, true
	case has("sing-box", "singbox", "snowbox", "sfa/", "sfi/", "sfm/", "sft/"):
		return SubSingbox, true
	case has("clash", "mihomo", "meta", "stash"):
		return SubClash, true
	}
	return SubV2ray, true
}

// singboxGUI reports a sing-box graphical client (SFA/SFI/SFM/SFT), which
// needs a tun inbound to do anything.
func singboxGUI(userAgent string) bool {
	ua := strings.ToLower(userAgent)
	for _, w := range []string{"sfa/", "sfi/", "sfm/", "sft/"} {
		if strings.Contains(ua, w) {
			return true
		}
	}
	return false
}

// RenderSubscription renders the nodes in one target format; it returns the
// body, its Content-Type and a file name suggestion.
func RenderSubscription(nodes []SubNode, target string, tun bool) ([]byte, string, string, error) {
	switch target {
	case SubClash:
		return renderClash(nodes), "text/yaml; charset=utf-8", "snowlink.yaml", nil
	case SubSingbox:
		b, err := renderSingbox(nodes, tun)
		return b, "application/json; charset=utf-8", "snowlink.json", err
	case SubV2ray, SubPlain:
		var b strings.Builder
		for _, n := range nodes {
			b.WriteString(n.URI)
			b.WriteByte('\n')
		}
		if target == SubPlain {
			return []byte(b.String()), "text/plain; charset=utf-8", "snowlink.txt", nil
		}
		return []byte(base64.StdEncoding.EncodeToString([]byte(b.String()))), "text/plain; charset=utf-8", "snowlink.txt", nil
	}
	return nil, "", "", fmt.Errorf("unknown subscription target %q", target)
}

// q quotes s as a YAML double-quoted scalar (JSON string escapes are valid YAML).
func q(s string) string {
	return strings.TrimSuffix(string(marshalNoEscape(s, "")), "\n")
}

// marshalNoEscape is json.Marshal without the HTML escaping of & < > (links are full of &).
func marshalNoEscape(v any, indent string) []byte {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", indent)
	e.Encode(v)
	return []byte(b.String())
}

func renderClash(nodes []SubNode) []byte {
	var b strings.Builder
	b.WriteString("# snowlink subscription (generated by snowlink-server). Needs a mihomo core with snowlink support.\n")
	b.WriteString("mixed-port: 7890\nallow-lan: false\nmode: rule\nlog-level: warning\nipv6: true\nunified-delay: true\n")
	b.WriteString("geox-url:\n")
	b.WriteString("  geoip: \"https://testingcf.jsdelivr.net/gh/MetaCubeX/meta-rules-dat@release/geoip.dat\"\n")
	b.WriteString("  geosite: \"https://testingcf.jsdelivr.net/gh/MetaCubeX/meta-rules-dat@release/geosite.dat\"\n")
	b.WriteString("  mmdb: \"https://testingcf.jsdelivr.net/gh/MetaCubeX/meta-rules-dat@release/country.mmdb\"\n")
	b.WriteString("proxies:\n")
	names := make([]string, len(nodes))
	for i, n := range nodes {
		names[i] = q(n.Name)
		port := 443
		if len(n.Config.Ports) > 0 {
			port = n.Config.Ports[0]
		}
		fmt.Fprintf(&b, "  - name: %s\n    type: snowlink\n    server: %s\n    port: %d\n    uri: %s\n    udp: true\n",
			q(n.Name), q(n.Config.Server), port, q(n.URI))
	}
	b.WriteString("proxy-groups:\n")
	sel := append([]string{}, names...)
	if len(nodes) > 1 {
		sel = append([]string{q("AUTO")}, sel...)
	}
	sel = append(sel, "DIRECT")
	fmt.Fprintf(&b, "  - name: PROXY\n    type: select\n    proxies: [%s]\n", strings.Join(sel, ", "))
	if len(nodes) > 1 {
		fmt.Fprintf(&b, "  - name: AUTO\n    type: url-test\n    url: \"https://www.gstatic.com/generate_204\"\n    interval: 300\n    tolerance: 50\n    proxies: [%s]\n", strings.Join(names, ", "))
	}
	b.WriteString("rules:\n")
	for _, c := range []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16"} {
		fmt.Fprintf(&b, "  - IP-CIDR,%s,DIRECT,no-resolve\n", c)
	}
	for _, c := range []string{"::1/128", "fc00::/7", "fe80::/10"} {
		fmt.Fprintf(&b, "  - IP-CIDR6,%s,DIRECT,no-resolve\n", c)
	}
	b.WriteString("  - GEOIP,CN,DIRECT\n  - MATCH,PROXY\n")
	return []byte(b.String())
}

func renderSingbox(nodes []SubNode, tun bool) ([]byte, error) {
	type obj = map[string]any
	var tags []string
	var outs []any
	for _, n := range nodes {
		port := 443
		if len(n.Config.Ports) > 0 {
			port = n.Config.Ports[0]
		}
		tags = append(tags, n.Name)
		outs = append(outs, obj{"type": "snowlink", "tag": n.Name, "server": n.Config.Server, "server_port": port, "uri": n.URI})
	}
	sel := append([]string{}, tags...)
	groups := []any{}
	if len(nodes) > 1 {
		sel = append([]string{"auto"}, sel...)
		groups = append(groups, obj{"type": "urltest", "tag": "auto", "outbounds": tags,
			"url": "https://www.gstatic.com/generate_204", "interval": "5m", "tolerance": 50})
	}
	sel = append(sel, "direct")
	outbounds := append([]any{obj{"type": "selector", "tag": "proxy", "outbounds": sel, "default": sel[0]}}, groups...)
	outbounds = append(outbounds, outs...)
	outbounds = append(outbounds, obj{"type": "direct", "tag": "direct"})

	inbounds := []any{obj{"type": "mixed", "tag": "mixed-in", "listen": "127.0.0.1", "listen_port": 2080}}
	if tun {
		inbounds = append([]any{obj{"type": "tun", "tag": "tun-in", "address": []string{"172.19.0.1/30", "fdfe:dcba:9876::1/126"},
			"auto_route": true, "strict_route": true}}, inbounds...)
	}
	cfg := obj{
		"log": obj{"level": "warn"},
		"dns": obj{
			"servers": []any{
				obj{"type": "tls", "tag": "remote", "server": "1.1.1.1", "detour": "proxy"},
				obj{"type": "local", "tag": "local"},
			},
			"final": "remote",
		},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route": obj{
			"rules": []any{
				obj{"action": "sniff"},
				obj{"protocol": "dns", "action": "hijack-dns"},
				obj{"ip_is_private": true, "outbound": "direct"},
			},
			"final":                   "proxy",
			"auto_detect_interface":   true,
			"default_domain_resolver": "local",
		},
	}
	return marshalNoEscape(cfg, "  "), nil
}

// subHandler serves the subscription on /<token>; anything else is a 404.
func (s *Server) subHandler() http.Handler {
	sc := s.cfg.Subscription
	hours := sc.UpdateHours
	if hours == 0 {
		hours = 12
	}
	want := []byte("/" + sc.Token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimSuffix(r.URL.Path, "/")
		if subtle.ConstantTimeCompare([]byte(path), want) != 1 || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			http.Error(w, "404 page not found", http.StatusNotFound)
			return
		}
		qv := r.URL.Query()
		ua := r.UserAgent()
		target, ok := SubTarget(qv.Get("target"), ua)
		if !ok {
			http.Error(w, "unknown target; use clash, singbox, v2ray or plain", http.StatusBadRequest)
			return
		}
		tun := singboxGUI(ua)
		if v := qv.Get("tun"); v != "" {
			tun = v == "1" || v == "true"
		}
		nodes, err := s.SubscriptionNodes()
		if err == nil && len(nodes) == 0 {
			err = errors.New("no nodes")
		}
		var body []byte
		var ctype, fname string
		if err == nil {
			body, ctype, fname, err = RenderSubscription(nodes, target, tun)
		}
		if err != nil {
			s.logf(3, "subscription: %v", err)
			http.Error(w, "500 internal server error", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", ctype)
		h.Set("Cache-Control", "no-store")
		h.Set("Profile-Update-Interval", strconv.Itoa(hours))
		h.Set("Content-Disposition", "attachment; filename=\""+fname+"\"; filename*=UTF-8''"+url.PathEscape(nodes[0].Name+extOf(fname)))
		h.Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method == http.MethodHead {
			return
		}
		w.Write(body)
		s.logf(1, "subscription: %s for %s (%q)", target, r.RemoteAddr, ua)
	})
}

func extOf(f string) string {
	if i := strings.LastIndexByte(f, '.'); i >= 0 {
		return f[i:]
	}
	return ""
}

// startSubscription opens the HTTPS listeners of the subscription endpoint.
func (s *Server) startSubscription() error {
	sc := s.cfg.Subscription
	if !sc.enabled() {
		return nil
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: s.cfg.Certs.GetCertificate, NextProtos: []string{"h2", "http/1.1"}}
	h := s.subHandler()
	for _, addr := range sc.Listen {
		ln, err := net.Listen(listenNetwork("tcp", addr, sc.Listen), addr)
		if err != nil {
			return fmt.Errorf("subscription: %w", err)
		}
		srv := &http.Server{
			Handler:           h,
			TLSConfig:         tc,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      15 * time.Second,
			IdleTimeout:       time.Minute,
			MaxHeaderBytes:    32 << 10,
			ErrorLog:          log.New(io.Discard, "", 0), // scanners' failed handshakes are not worth a log line
		}
		s.mu.Lock()
		s.listeners = append(s.listeners, srv)
		s.mu.Unlock()
		s.logf(1, "subscription: https on %s", ln.Addr())
		go srv.ServeTLS(ln, "", "")
	}
	return nil
}
