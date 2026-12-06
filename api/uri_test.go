package snowlink

import (
	"strings"
	"testing"
	"time"
)

func TestURIRoundTrip(t *testing.T) {
	c := ClientConfig{Name: "家 home", Server: "2001:db8::7", Ports: []int{443, 8443}, UDPPorts: []int{8443},
		AltServers: []string{"203.0.113.7"}, Key: GenerateKey(), SNI: "www.example.com", QUICSNI: "cdn.example.com", CertPin: "47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU",
		Fingerprint: "firefox", UDPMode: UDPForce, Congestion: Aggressive, UpMbps: 30, DownMbps: 200}
	s := FormatURI(c)
	got, err := ParseURI(s)
	if err != nil {
		t.Fatalf("parse %s: %v", s, err)
	}
	if got.Server != c.Server || got.Key != c.Key || got.Name != c.Name || len(got.Ports) != 2 || got.Ports[1] != 8443 ||
		got.UDPPorts[0] != 8443 || got.AltServers[0] != "203.0.113.7" || got.SNI != c.SNI || got.CertPin != c.CertPin || got.QUICSNI != c.QUICSNI ||
		got.Fingerprint != "firefox" || got.UDPMode != UDPForce || got.Congestion != Aggressive || got.UpMbps != 30 || got.DownMbps != 200 {
		t.Fatalf("mismatch:\n%+v\n%+v\n%s", c, got, s)
	}
}

func TestURIRejects(t *testing.T) {
	for _, s := range []string{"http://x@a:1?sni=a", "snowlink://a:1?sni=x", "snowlink://short@h:443?sni=x", "snowlink://" + GenerateKey() + "@192.0.2.1:443", "snowlink://" + GenerateKey() + "@h.example:443?pin=abc"} {
		if _, err := ParseURI(s); err == nil {
			t.Errorf("expected error for %s", s)
		}
	}
}

func TestURIPortRangeHop(t *testing.T) {
	k := GenerateKey()
	c, err := ParseURI("snowlink://" + k + "@example.com:443?udp=443,20000-20100")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.UDPPorts) != 102 || c.UDPPorts[0] != 443 || c.UDPPorts[101] != 20100 || c.UDPHopInterval != DefaultHopInterval {
		t.Fatalf("range: %d ports, hop %v", len(c.UDPPorts), c.UDPHopInterval)
	}
	s := FormatURI(c)
	if !strings.Contains(s, "udp=443%2C20000-20100") || strings.Contains(s, "hop=") {
		t.Fatalf("format: %s", s)
	}
	for _, tc := range []struct {
		uri string
		hop time.Duration
	}{
		{"udp=20000-20100&hop=10s", 10 * time.Second},
		{"udp=20000-20100&hop=45", 45 * time.Second},
		{"udp=20000-20100&hop=0", 0},
		{"udp=8443,9443", 0},
		{"udp=8443,9443&hop=1m", time.Minute},
	} {
		c, err := ParseURI("snowlink://" + k + "@example.com:443?" + tc.uri)
		if err != nil || c.UDPHopInterval != tc.hop {
			t.Fatalf("%s: hop %v err %v", tc.uri, c.UDPHopInterval, err)
		}
		back, err := ParseURI(FormatURI(c))
		if err != nil || back.UDPHopInterval != tc.hop || len(back.UDPPorts) != len(c.UDPPorts) {
			t.Fatalf("%s: round trip %s -> hop %v err %v", tc.uri, FormatURI(c), back.UDPHopInterval, err)
		}
	}
	for _, bad := range []string{"udp=20100-20000", "udp=0-5", "udp=1-70000", "udp=20000-20100&hop=x"} {
		if _, err := ParseURI("snowlink://" + k + "@example.com:443?" + bad); err == nil {
			t.Errorf("expected error for %s", bad)
		}
	}
}

func TestURICapsTCPPortsAndAlts(t *testing.T) {
	k := GenerateKey()
	if _, err := ParseURI("snowlink://" + k + "@example.com:443?ports=1-65535"); err == nil {
		t.Fatal("massive TCP port range must be rejected")
	}
	if _, err := ParseURI("snowlink://" + k + "@example.com:443?ports=1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17"); err == nil {
		t.Fatal(">16 TCP ports must be rejected")
	}
	alts := strings.Repeat("203.0.113.1,", 17) + "203.0.113.2"
	if _, err := ParseURI("snowlink://" + k + "@example.com:443?alt=" + alts); err == nil {
		t.Fatal(">16 alt servers must be rejected")
	}
}

func FuzzParseURI(f *testing.F) {
	k := GenerateKey()
	f.Add("snowlink://" + k + "@example.com:443?udp=443,20000-20010&fp=chrome#edge")
	f.Add("snowlink://" + k + "@[2001:db8::7]:443?sni=a.test&ports=443,8443")
	f.Add("snowlink://bad")
	f.Fuzz(func(t *testing.T, s string) {
		_, _ = ParseURI(s)
	})
}
