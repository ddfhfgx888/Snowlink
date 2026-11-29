package mobile

import (
	"strings"
	"sync"
	"testing"
	"time"

	api "snowlink.local/api"
)

type sink struct {
	mu sync.Mutex
	n  []string
}

func (s *sink) OnEvent(j string) { s.mu.Lock(); s.n = append(s.n, j); s.mu.Unlock() }

func TestMobileFlow(t *testing.T) {
	sk := &sink{}
	c := NewCore(t.TempDir(), nil, sk)
	if c == nil {
		t.Fatal("nil core")
	}
	uri := api.FormatURI(api.ClientConfig{Name: "n", Server: "203.0.113.9", Ports: []int{443}, Key: api.GenerateKey(), SNI: "www.example.com"})
	if r := c.ImportLinks(uri + "\njunk"); !strings.Contains(r, `"Added":1`) && !strings.Contains(r, `"added":1`) {
		t.Fatal(r)
	}
	if strings.Contains(c.Profiles(), uri[len("snowlink://"):strings.Index(uri, "@")]) {
		t.Fatal("profiles list leaks key")
	}
	if e := c.Start(`{"mode":"direct","inbound":{"socks":"127.0.0.1:0"},"bogus":1}`, -1); e == "" {
		t.Fatal("unknown field accepted")
	}
	if e := c.Start(`{"mode":"direct","inbound":{"socks":"127.0.0.1:0"}}`, -1); e != "" {
		t.Fatal(e)
	}
	if !strings.Contains(c.Status(), `"running":true`) {
		t.Fatal(c.Status())
	}
	time.Sleep(1300 * time.Millisecond)
	sk.mu.Lock()
	got := len(sk.n)
	sk.mu.Unlock()
	if got == 0 {
		t.Fatal("no events delivered")
	}
	if e := c.Stop(); e != "" {
		t.Fatal(e)
	}
}
