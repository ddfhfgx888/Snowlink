package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	snowlink "snowlink.local/api"
)

func acmeCfg(a *ACMEConfig) *Config {
	return &Config{ListenTCP: []string{"127.0.0.1:0"},
		Users: []UserConfig{{Name: "me", Key: snowlink.GenerateKey()}}, TLS: TLSConfig{ACME: a}}
}

func TestACMEConfigValidate(t *testing.T) {
	dir := t.TempDir()
	c := acmeCfg(&ACMEConfig{Domains: []string{"Example.COM."}, Storage: dir})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	a := c.TLS.ACME
	if a.Domains[0] != "example.com" || strings.Join(a.CA, ",") != "letsencrypt,zerossl" ||
		strings.Join(a.Challenges, ",") != "tls-alpn,http" {
		t.Fatalf("defaults: %+v", a)
	}
	if c.TLS.ServerName != "example.com" || c.Certs.SelfSigned() || !c.Certs.ACMEALPN() {
		t.Fatalf("server name %q selfsigned %v", c.TLS.ServerName, c.Certs.SelfSigned())
	}
	// before start the temporary certificate answers handshakes, and nothing is pinned
	if crt, err := c.Certs.GetCertificate(nil); err != nil || crt == nil {
		t.Fatalf("fallback: %v", err)
	}
	if c.acme.started.Load() || c.acme.cache != nil {
		t.Fatal("config load must not start ACME")
	}
	s, _ := New(c)
	if u, _ := s.URI("me", "203.0.113.7"); strings.Contains(u, "pin=") || !strings.Contains(u, "sni=example.com") {
		t.Fatalf("uri %s", u)
	}

	d := acmeCfg(&ACMEConfig{Domains: []string{"example.com"}, DNS: &ACMEDNS{Provider: "cloudflare", APITokenFile: "tok"}, Storage: dir})
	d.cfgDir = dir
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(d.TLS.ACME.Challenges, ",") != "dns" || d.Certs.ACMEALPN() {
		t.Fatalf("dns default: %v", d.TLS.ACME.Challenges)
	}
	if _, err := d.TLS.ACME.DNS.token(); err == nil {
		t.Fatal("missing token file accepted")
	}
	os.WriteFile(filepath.Join(dir, "tok"), []byte("abc\n"), 0o600)
	if tok, err := d.TLS.ACME.DNS.token(); err != nil || tok != "abc" {
		t.Fatalf("token %q %v", tok, err)
	}
	t.Setenv("MY_CF", "xyz")
	if tok, _ := (&ACMEDNS{Provider: "cloudflare", APITokenEnv: "MY_CF"}).token(); tok != "xyz" {
		t.Fatal("token from env")
	}

	for _, bad := range []*ACMEConfig{
		{},
		{Domains: []string{"1.2.3.4"}},
		{Domains: []string{"*.example.com"}},
		{Domains: []string{"example.com"}, Challenges: []string{"dns"}},
		{Domains: []string{"example.com"}, CA: []string{"http://insecure/dir"}},
		{Domains: []string{"example.com"}, Challenges: []string{"dns-01"}},
		{Domains: []string{"example.com"}, DNS: &ACMEDNS{Provider: "route53"}},
	} {
		bad.Storage = dir
		if err := acmeCfg(bad).Validate(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
