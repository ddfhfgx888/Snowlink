package profile

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	api "snowlink.local/api"
)

func uri(t *testing.T, name, host string) string {
	t.Helper()
	return api.FormatURI(api.ClientConfig{Name: name, Server: host, Ports: []int{443}, Key: api.GenerateKey(), SNI: "www.example.com"})
}

func TestStoreBasicsAndMasking(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	u := uri(t, "home", "203.0.113.7")
	p, err := s.Add(u, "")
	if err != nil {
		t.Fatal(err)
	}
	if p2, _ := s.Add(u, ""); p2.ID != p.ID {
		t.Fatal("duplicate add should return existing")
	}
	list := s.List(false)
	if len(list) != 1 || !list[0].Active || strings.Contains(list[0].URI, u[len("snowlink://"):strings.Index(u, "@")]) {
		t.Fatalf("%+v", list)
	}
	if got, _ := s.Get(p.ID, true); got.URI != u {
		t.Fatal("reveal should return full uri")
	}
	// file is private and survives reopen
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(filepath.Join(dir, "profiles.json"))
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode())
		}
	}
	s2, _ := Open(dir)
	if len(s2.List(false)) != 1 {
		t.Fatal("not persisted")
	}
	if _, err := s.Add("snowlink://short@h:443?sni=x", ""); err == nil {
		t.Fatal("bad uri accepted")
	}
	if err := s.Delete(p.ID); err != nil || len(s.List(false)) != 0 {
		t.Fatal(err)
	}
}

func TestImportPlainAndBase64(t *testing.T) {
	a, b := uri(t, "a", "203.0.113.1"), uri(t, "b", "203.0.113.2")
	text := "# my servers\n" + a + "\n\ngarbage line\n" + b + "\nsnowlink://nokey\n"
	s, _ := Open(t.TempDir())
	res, _ := s.ImportText(text)
	if res.Added != 2 || res.Skipped != 2 {
		t.Fatalf("%+v", res)
	}
	for _, e := range res.Errors {
		if strings.Contains(e, "nokey") && strings.Contains(e, "@") {
			t.Fatalf("error leaks uri: %s", e)
		}
	}
	s2, _ := Open(t.TempDir())
	enc := base64.StdEncoding.EncodeToString([]byte(a + "\n" + b + "\n"))
	if res, _ = s2.ImportText(enc); res.Added != 2 {
		t.Fatalf("%+v", res)
	}
}

func TestSubscriptionUpdateKeepsActiveAndFailsSafely(t *testing.T) {
	s, _ := Open(t.TempDir())
	manual, _ := s.Add(uri(t, "manual", "198.51.100.9"), "")
	sub, err := s.AddSubscription("sub", "https://example.invalid/sub?token=SECRET", 12, "auto")
	if err != nil {
		t.Fatal(err)
	}
	a, b := uri(t, "jp", "203.0.113.1"), uri(t, "us", "203.0.113.2")
	body := a + "\n" + b + "\n"
	var via []string
	fetch := func(ctx context.Context, u, v string) ([]byte, error) {
		via = append(via, v)
		if v == "direct" {
			return nil, errors.New("blocked: " + u) // auto must fall back to proxy; error must be sanitised elsewhere
		}
		return []byte(body), nil
	}
	res, err := s.UpdateSubscription(context.Background(), sub.ID, fetch)
	if err != nil || res.Added != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if strings.Join(via, ",") != "direct,proxy" {
		t.Fatalf("via order %v", via)
	}
	// activate the "us" profile
	var usID string
	for _, p := range s.List(false) {
		if p.Name == "us" {
			usID = p.ID
		}
	}
	s.SetActive(usID)
	// the server rotates its key (same name/server, new uri) and drops jp, adds de
	body = uri(t, "us", "203.0.113.2") + "\n" + uri(t, "de", "203.0.113.3") + "\n"
	res, err = s.UpdateSubscription(context.Background(), sub.ID, fetch)
	if err != nil || res.Kept != 1 || res.Added != 1 || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	act, _ := s.ActiveURI()
	if act.ID != usID || act.Name != "us" {
		t.Fatalf("active profile changed: %+v", act)
	}
	if _, ok := s.Get(manual.ID, false); !ok {
		t.Fatal("manual profile lost")
	}
	// empty/garbage subscription: nothing is removed, error recorded
	body = "nothing useful here"
	if _, err = s.UpdateSubscription(context.Background(), sub.ID, fetch); err == nil {
		t.Fatal("expected error")
	}
	if n := len(s.List(false)); n != 3 {
		t.Fatalf("profiles after bad update: %d", n)
	}
	// active entry that disappears from the feed is kept with a warning
	body = uri(t, "de", "203.0.113.3")
	res, err = s.UpdateSubscription(context.Background(), sub.ID, fetch)
	if err != nil || len(res.Warnings) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if act, _ = s.ActiveURI(); act.ID != usID {
		t.Fatal("active lost")
	}
	// deleting the subscription removes its profiles
	s.DeleteSubscription(sub.ID)
	if n := len(s.List(false)); n != 1 {
		t.Fatalf("after delete: %d", n)
	}
	if a, ok := s.ActiveURI(); !ok || a.ID != manual.ID {
		t.Fatal("active should fall back to remaining profile")
	}
}

func TestSubscriptionURLValidation(t *testing.T) {
	s, _ := Open(t.TempDir())
	for _, u := range []string{"ftp://x/y", "not a url", "https://"} {
		if _, err := s.AddSubscription("x", u, 0, ""); err == nil {
			t.Errorf("accepted %q", u)
		}
	}
}

func TestSubscriptionDeleteDuringUpdateNoCorruption(t *testing.T) {
	s, _ := Open(t.TempDir())
	sub1, err := s.AddSubscription("sub1", "https://s1.example/sub", 12, "direct")
	if err != nil {
		t.Fatal(err)
	}
	sub2, err := s.AddSubscription("sub2", "https://s2.example/sub", 12, "direct")
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(ctx context.Context, rawURL, via string) ([]byte, error) {
		// Delete sub1 while its fetch is in flight; sub2 shifts into index 0.
		if err := s.DeleteSubscription(sub1.ID); err != nil {
			t.Errorf("delete during fetch: %v", err)
		}
		return nil, errors.New("network failed")
	}
	if _, err := s.UpdateSubscription(context.Background(), sub1.ID, fetch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want ErrNotExist, got %v", err)
	}
	subs := s.Subscriptions()
	if len(subs) != 1 || subs[0].ID != sub2.ID {
		t.Fatalf("unexpected subs: %+v", subs)
	}
	if subs[0].LastError != "" || !subs[0].LastUpdate.IsZero() {
		t.Fatalf("sub2 corrupted by deleted sub1 update: %+v", subs[0])
	}
}
