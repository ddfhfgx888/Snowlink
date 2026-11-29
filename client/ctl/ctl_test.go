package ctl

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	api "snowlink.local/api"
	"snowlink.local/client/app"
)

type fixture struct {
	t     *testing.T
	base  string
	token string
	dir   string
}

func newFixture(t *testing.T) *fixture {
	dir := t.TempDir()
	a, err := app.New(app.Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	s, info, err := Listen(a, "127.0.0.1:0", dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close(); s.Close() })
	return &fixture{t: t, base: "http://" + info.API, token: info.Token, dir: dir}
}

func (f *fixture) do(method, path, body string) (int, []byte) {
	f.t.Helper()
	req, _ := http.NewRequest(method, f.base+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestAuthAndHostGuard(t *testing.T) {
	f := newFixture(t)
	resp, _ := http.Get(f.base + "/v1/version")
	if resp.StatusCode != 401 {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("GET", f.base+"/v1/version", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 401 {
		t.Fatalf("wrong token: %d", r.StatusCode)
	}
	req, _ = http.NewRequest("GET", f.base+"/v1/version", nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Host = "evil.example.com"
	if r, _ := http.DefaultClient.Do(req); r.StatusCode != 403 {
		t.Fatalf("rebinding host accepted: %d", r.StatusCode)
	}
	if code, _ := f.do("GET", "/v1/version", ""); code != 200 {
		t.Fatal(code)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(filepath.Join(f.dir, "ctl.json"))
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("ctl.json mode %v", st.Mode())
		}
	}
	if _, _, err := Listen(nil, "0.0.0.0:0", f.dir); err == nil {
		t.Fatal("non-loopback API address accepted")
	}
}

func TestConfigProfilesAndMasking(t *testing.T) {
	f := newFixture(t)
	if code, b := f.do("PUT", "/v1/config", `{"mode":"rule","bogus":1}`); code != 400 || !strings.Contains(string(b), "bad_config") {
		t.Fatalf("%d %s", code, b)
	}
	if code, b := f.do("PUT", "/v1/config", `{"mode":"global","inbound":{"socks":"127.0.0.1:0"}}`); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	_, b := f.do("GET", "/v1/config", "")
	if !bytes.Contains(b, []byte(`"mode": "global"`)) && !bytes.Contains(b, []byte(`"mode":"global"`)) {
		t.Fatalf("%s", b)
	}
	key := api.GenerateKey()
	uri := api.FormatURI(api.ClientConfig{Name: "home", Server: "203.0.113.7", Ports: []int{443}, Key: key, SNI: "www.example.com"})
	code, b := f.do("POST", "/v1/profiles", `{"uri":"`+uri+`"}`)
	if code != 200 || bytes.Contains(b, []byte(key)) {
		t.Fatalf("%d %s", code, b)
	}
	var created struct{ ID string }
	json.Unmarshal(b, &created)
	_, b = f.do("GET", "/v1/profiles", "")
	if bytes.Contains(b, []byte(key)) || !bytes.Contains(b, []byte("****")) {
		t.Fatalf("list must mask key: %s", b)
	}
	_, b = f.do("GET", "/v1/profiles/"+created.ID+"?reveal=1", "")
	if !bytes.Contains(b, []byte(key)) {
		t.Fatalf("reveal must return key: %s", b)
	}
	// bad uri: error must not echo the key
	code, b = f.do("POST", "/v1/profiles", `{"uri":"snowlink://`+key[:10]+`@h:443?sni=x"}`)
	if code != 400 || bytes.Contains(b, []byte(key[:10])) {
		t.Fatalf("%d %s", code, b)
	}
	if code, _ = f.do("POST", "/v1/subscriptions", `{"url":"ftp://x"}`); code != 400 {
		t.Fatal(code)
	}
	if code, _ = f.do("DELETE", "/v1/profiles/"+created.ID, ""); code != 200 {
		t.Fatal(code)
	}
	if code, _ = f.do("DELETE", "/v1/profiles/"+created.ID, ""); code != 404 {
		t.Fatal(code)
	}
}

func TestStartStopEventsDirectMode(t *testing.T) {
	f := newFixture(t)
	f.do("PUT", "/v1/config", `{"mode":"direct","inbound":{"socks":"127.0.0.1:0","http":""},"rules":[{"type":"domain_suffix","value":"cn","action":"direct"}]}`)
	// SSE stream first so we see the start
	req, _ := http.NewRequest("GET", f.base+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	evs := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if l := sc.Text(); strings.HasPrefix(l, "event: ") {
				evs <- strings.TrimPrefix(l, "event: ")
			}
		}
	}()
	// engine without profile and not direct => no_profile
	f.do("PUT", "/v1/mode", `{"mode":"global"}`)
	if code, b := f.do("POST", "/v1/start", ""); code != 409 || !strings.Contains(string(b), "no_profile") {
		t.Fatalf("%d %s", code, b)
	}
	f.do("PUT", "/v1/mode", `{"mode":"direct"}`)
	if code, b := f.do("POST", "/v1/start", ""); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	code, b := f.do("GET", "/v1/status", "")
	var st struct {
		Running bool
		Mode    string
	}
	json.Unmarshal(b, &st)
	if code != 200 || !st.Running || st.Mode != "direct" {
		t.Fatalf("%d %s", code, b)
	}
	deadline := time.After(5 * time.Second)
	got := map[string]bool{}
	for !(got["status"] && got["stats"]) {
		select {
		case e := <-evs:
			got[e] = true
		case <-deadline:
			t.Fatalf("events seen: %v", got)
		}
	}
	// route test: direct mode sends everything direct, rule mode honours the rule
	code, b = f.do("POST", "/v1/route/test", `{"target":"www.example.com:443"}`)
	if code != 200 || !bytes.Contains(b, []byte(`"direct"`)) {
		t.Fatalf("%d %s", code, b)
	}
	if code, b = f.do("POST", "/v1/stop", ""); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	_, b = f.do("GET", "/v1/status", "")
	json.Unmarshal(b, &st)
	if st.Running {
		t.Fatal("still running")
	}
}
