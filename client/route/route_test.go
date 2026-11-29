package route

import (
	"net/netip"
	"strings"
	"testing"
)

const siteTxt = `
[cn]
domain:baidu.com
full:www.qq.com
keyword:taobao
regexp:^ad[0-9]+\.example\.net$
include:cn-extra
[cn-extra]
domain:bilibili.com   # comment
[ads]
domain:doubleclick.net
`
const ipTxt = `
[CN]
1.0.1.0/24
223.5.5.5
2400:3200::/32
[US]
8.8.8.0/24
`

func mk(t *testing.T, rules []Rule, final Action) *Matcher {
	t.Helper()
	gs, err := ParseGeosite(strings.NewReader(siteTxt))
	if err != nil {
		t.Fatal(err)
	}
	gi, err := ParseGeoIP(strings.NewReader(ipTxt))
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Options{Rules: rules, Final: final, BypassPrivate: true, GeoIP: gi, Geosite: gs})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func tg(t *testing.T, s, n string) Target {
	t.Helper()
	x, err := ParseTarget(s, n)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestOrderAndTypes(t *testing.T) {
	m := mk(t, []Rule{
		{"domain", "full.example.com", Block, false},
		{"domain_suffix", "example.com", Direct, false},
		{"domain_keyword", "google", Proxy, false},
		{"domain_regex", `^cdn\d+\.foo\.org$`, Direct, false},
		{"geosite", "ads", Block, false},
		{"geosite", "cn", Direct, false},
		{"ip_cidr", "203.0.113.0/24", Direct, false},
		{"geoip", "cn", Direct, false},
		{"port", "25", Block, false},
		{"network", "udp", Proxy, false},
	}, Proxy)
	cases := []struct {
		target, net string
		want        Action
		rule        string
	}{
		{"full.example.com:443", "tcp", Block, "#1"}, // first match wins even though suffix also matches
		{"a.b.example.com:443", "tcp", Direct, "#2"},
		{"notexample.com:443", "tcp", Proxy, "final"}, // suffix must respect label boundary
		{"www.google.co.uk:443", "tcp", Proxy, "#3"},
		{"cdn12.foo.org:80", "tcp", Direct, "#4"},
		{"x.doubleclick.net:443", "tcp", Block, "#5"},
		{"tieba.baidu.com:443", "tcp", Direct, "#6"},
		{"www.qq.com:443", "tcp", Direct, "#6"},
		{"m.taobao.com:443", "tcp", Direct, "#6"},
		{"live.bilibili.com:443", "tcp", Direct, "#6"}, // via include
		{"ad7.example.net:443", "tcp", Direct, "#6"},
		{"203.0.113.9:443", "tcp", Direct, "#7"},
		{"1.0.1.77:443", "tcp", Direct, "#8"},
		{"223.5.5.5:53", "tcp", Direct, "#8"},
		{"[2400:3200::1]:443", "tcp", Direct, "#8"},
		{"8.8.8.8:443", "tcp", Proxy, "final"},
		{"192.168.1.5:25", "tcp", Direct, "bypass_private"}, // private before rules
		{"8.8.4.4:25", "tcp", Block, "#9"},
		{"8.8.4.4:5000", "udp", Proxy, "#10"},
		{"WWW.QQ.COM.:443", "tcp", Direct, "#6"}, // case and trailing dot
	}
	for _, c := range cases {
		d := m.Match(tg(t, c.target, c.net))
		if d.Action != c.want || !strings.HasPrefix(d.Rule, c.rule) {
			t.Errorf("%s/%s: got %+v want %s %s", c.target, c.net, d, c.want, c.rule)
		}
	}
}

func TestDomainBeatsPrivateBypassForFakeIP(t *testing.T) {
	// A connection that has both a domain and an IP (fake-IP case): domain rules must apply,
	// private bypass must not shadow them.
	m := mk(t, []Rule{{"domain_suffix", "corp.test", Block, false}}, Proxy)
	tt := Target{Host: "x.corp.test", IP: netip.MustParseAddr("10.1.2.3"), Port: 443, Network: "tcp"}
	if d := m.Match(tt); d.Action != Block {
		t.Fatalf("%+v", d)
	}
}

func TestInvertAndWarnings(t *testing.T) {
	gi, _ := ParseGeoIP(strings.NewReader(ipTxt))
	m, err := New(Options{Rules: []Rule{
		{"geoip", "cn", Proxy, true}, // everything not CN -> proxy
		{"geoip", "jp", Direct, false},
	}, Final: Direct, GeoIP: gi})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Warnings) != 1 || !strings.Contains(m.Warnings[0], "jp") {
		t.Fatalf("warnings %v", m.Warnings)
	}
	if d := m.Match(tg(t, "8.8.8.8:1", "tcp")); d.Action != Proxy {
		t.Fatal(d)
	}
	if d := m.Match(tg(t, "223.5.5.5:1", "tcp")); d.Action != Direct {
		t.Fatal(d)
	}
}

func TestBadRules(t *testing.T) {
	for _, r := range []Rule{{"nope", "x", Proxy, false}, {"ip_cidr", "zzz", Proxy, false}, {"port", "9-1", Proxy, false}, {"domain", "a", "maybe", false}} {
		if _, err := New(Options{Rules: []Rule{r}}); err == nil {
			t.Errorf("expected error for %+v", r)
		}
	}
	if _, err := ParseGeosite(strings.NewReader("domain:a.com")); err == nil {
		t.Error("entry before section should fail")
	}
}

func TestDefaultFinal(t *testing.T) {
	m, _ := New(Options{})
	if d := m.Match(tg(t, "example.org:443", "tcp")); d.Action != Proxy || d.Rule != "final" {
		t.Fatal(d)
	}
}
