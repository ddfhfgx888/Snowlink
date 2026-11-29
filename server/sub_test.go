package server

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	snowlink "snowlink.local/api"
	"snowlink.local/core/tlsx"
)

func subFreeAddr(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func subCfg(t *testing.T, users ...string) *Config {
	cs, err := tlsx.SelfSignedStore("snow.example.com")
	if err != nil {
		t.Fatal(err)
	}
	c := &Config{Listen: []string{"127.0.0.1:" + strings.Split(subFreeAddr(t), ":")[1]},
		ListenTCP: []string{"0.0.0.0:8443"}, UDPHopPorts: "20000-20003", Certs: cs,
		Subscription: &SubscriptionConfig{Listen: []string{subFreeAddr(t)}, Token: "test_token_111111111", Host: "203.0.113.7",
			Params: "udpmode=off&up=30&down=200&split=1", Name: "edge"}}
	for _, u := range users {
		c.Users = append(c.Users, UserConfig{Name: u, Key: snowlink.GenerateKey()})
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSubscriptionValidate(t *testing.T) {
	for _, sc := range []*SubscriptionConfig{
		{Listen: []string{":2096"}, Token: "short", Host: "h.example"},
		{Listen: []string{":2096"}, Token: "test_token_111111/x", Host: "h.example"},
		{Listen: []string{":2096"}, Token: "test_token_111111", Host: ""},
		{Listen: []string{"2096"}, Token: "test_token_111111", Host: "h.example"},
		{Listen: []string{":2096"}, Token: "test_token_111111", Host: "h.example", Links: []string{"vless://x"}},
	} {
		if err := sc.validate(); err == nil {
			t.Fatalf("accepted %+v", sc)
		}
	}
	if err := (&SubscriptionConfig{Token: "x"}).validate(); err != nil { // no listen = off
		t.Fatal(err)
	}
}

func TestSubTarget(t *testing.T) {
	for ua, want := range map[string]string{
		"clash-verge/v2.4.2": SubClash, "mihomo.party/v1.8": SubClash, "ClashMetaForAndroid/2.11": SubClash,
		"clash.meta": SubClash, "FlClash/v0.8": SubClash, "Stash/2.4": SubClash,
		"v2rayN/7.10.5": SubV2ray, "v2rayNG/1.10.2": SubV2ray, "curl/8.0": SubV2ray, "": SubV2ray,
		"SFA/1.12.0 (Android 14)": SubSingbox, "sing-box 1.12.0": SubSingbox, "snowbox/1.0": SubSingbox,
	} {
		if got, _ := SubTarget("", ua); got != want {
			t.Errorf("%q -> %s, want %s", ua, got, want)
		}
	}
	if got, _ := SubTarget("sing-box", "clash-verge/v2"); got != SubSingbox {
		t.Fatal("target must override the UA")
	}
	if _, ok := SubTarget("bogus", ""); ok {
		t.Fatal("unknown target accepted")
	}
}

func TestSubscriptionNodes(t *testing.T) {
	c := subCfg(t, "me", "bob")
	c.Subscription.Links = []string{"snowlink://" + snowlink.GenerateKey() + "@other.example.com:443#edge-me"}
	s, _ := New(c)
	nodes, err := s.SubscriptionNodes()
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 || nodes[0].Name != "edge-me" || nodes[1].Name != "edge-bob" || nodes[2].Name != "edge-me-2" {
		t.Fatalf("names: %+v", nodes)
	}
	n := nodes[0].Config
	if n.UDPMode != snowlink.UDPOff || n.UpMbps != 30 || n.DownMbps != 200 || !n.UDPSplit || n.CertPin == "" ||
		n.SNI != "snow.example.com" || len(n.UDPPorts) != 5 || n.UDPHopInterval != snowlink.DefaultHopInterval {
		t.Fatalf("params not applied: %+v", n)
	}
	// the link round-trips
	back, err := snowlink.ParseURI(nodes[0].URI)
	if err != nil || back.Name != "edge-me" || back.UDPMode != snowlink.UDPOff || !strings.Contains(nodes[0].URI, "udp=") {
		t.Fatalf("%s: %v", nodes[0].URI, err)
	}
	u, _ := s.SubscriptionURL()
	if u != "https://203.0.113.7:"+strings.Split(c.Subscription.Listen[0], ":")[1]+"/test_token_111111111" {
		t.Fatalf("url %s", u)
	}

	y, _, _, _ := RenderSubscription(nodes, SubClash, false)
	for _, w := range []string{"type: snowlink", `name: "edge-bob"`, "proxies: [\"AUTO\", \"edge-me\", \"edge-bob\", \"edge-me-2\", DIRECT]", "MATCH,PROXY", "udpmode=off"} {
		if !strings.Contains(string(y), w) {
			t.Fatalf("clash yaml lacks %q:\n%s", w, y)
		}
	}
	j, _, _, err := RenderSubscription(nodes, SubSingbox, true)
	var m map[string]any
	if err != nil || json.Unmarshal(j, &m) != nil {
		t.Fatalf("singbox json: %v\n%s", err, j)
	}
	if !strings.Contains(string(j), `"type": "tun"`) || !strings.Contains(string(j), `"type": "snowlink"`) {
		t.Fatalf("singbox json:\n%s", j)
	}
	b, _, _, _ := RenderSubscription(nodes, SubV2ray, false)
	raw, err := base64.StdEncoding.DecodeString(string(b))
	if err != nil || strings.Count(string(raw), "snowlink://") != 3 {
		t.Fatalf("base64: %v %q", err, raw)
	}
}

// TestSubscriptionHTTPS runs the real server and fetches the subscription
// over TLS with the node certificate, as a client would.
func TestSubscriptionHTTPS(t *testing.T) {
	c := subCfg(t, "me")
	s, _ := New(c)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pin := c.Certs.Pin()
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: "snow.example.com",
		VerifyPeerCertificate: tlsx.VerifyPin(pin)}}}
	base := "https://" + c.Subscription.Listen[0]
	get := func(path, ua string) (int, http.Header, string) {
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Header.Set("User-Agent", ua)
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
	tok := "/" + c.Subscription.Token
	if code, _, _ := get("/", "clash-verge/v2"); code != 404 {
		t.Fatalf("/ -> %d", code)
	}
	if code, _, _ := get(tok+"x", "clash-verge/v2"); code != 404 {
		t.Fatalf("wrong token -> %d", code)
	}
	code, h, body := get(tok, "clash-verge/v2.4")
	if code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/yaml") || !strings.Contains(body, "type: snowlink") ||
		h.Get("Profile-Update-Interval") != "12" || !strings.Contains(h.Get("Content-Disposition"), "edge.yaml") {
		t.Fatalf("clash: %d %v\n%s", code, h, body)
	}
	code, h, body = get(tok+"?target=singbox", "v2rayN/7")
	if code != 200 || !strings.HasPrefix(h.Get("Content-Type"), "application/json") || strings.Contains(body, `"tun"`) {
		t.Fatalf("singbox: %d\n%s", code, body)
	}
	code, _, body = get(tok, "SFA/1.12")
	if code != 200 || !strings.Contains(body, `"tun"`) {
		t.Fatalf("SFA should get tun: %d\n%s", code, body)
	}
	code, _, body = get(tok, "v2rayNG/1.10")
	raw, err := base64.StdEncoding.DecodeString(body)
	if code != 200 || err != nil || !strings.HasPrefix(string(raw), "snowlink://") {
		t.Fatalf("v2ray: %d %v %q", code, err, body)
	}
	if _, err := snowlink.ParseURI(strings.TrimSpace(string(raw))); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := get(tok+"?target=nope", ""); code != 400 {
		t.Fatalf("bad target -> %d", code)
	}
}

func TestListenNetwork(t *testing.T) {
	both := []string{"0.0.0.0:443", "[::]:443", "[::]:8443"}
	for addr, want := range map[string]string{"0.0.0.0:443": "tcp4", "[::]:443": "tcp6", "0.0.0.0:9": "tcp", "[::]:8443": "tcp", "example.com:443": "tcp"} {
		if got := listenNetwork("tcp", addr, both); got != want {
			t.Errorf("%s -> %s, want %s", addr, got, want)
		}
	}
}
