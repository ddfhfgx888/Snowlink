// Package profile stores server profiles and subscriptions on disk.
package profile

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	api "snowlink.local/api"
)

type Profile struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	URI    string    `json:"uri"`
	Source string    `json:"source"` // "manual" or "sub:<id>"
	Added  time.Time `json:"added"`
}

type Subscription struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	URL        string    `json:"url"`
	IntervalH  int       `json:"interval_h"`
	Via        string    `json:"via"` // direct | proxy | auto
	LastUpdate time.Time `json:"last_update"`
	LastError  string    `json:"last_error"`
}

type fileData struct {
	Active        string         `json:"active"`
	Profiles      []Profile      `json:"profiles"`
	Subscriptions []Subscription `json:"subscriptions"`
}

// Store is safe for concurrent use.
type Store struct {
	path string
	mu   sync.Mutex
	d    fileData
}

// Open loads (or creates) <dir>/profiles.json. The file is written with mode 0600 because URIs contain keys.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "profiles.json")}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.d); err != nil {
		return nil, fmt.Errorf("profiles.json is corrupt: %w", err)
	}
	return s, nil
}

func (s *Store) save() error {
	b, err := json.MarshalIndent(s.d, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func newID(prefix string) string {
	var b [5]byte
	rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

// Mask hides the key of a snowlink URI.
func Mask(uri string) string {
	i := strings.Index(uri, "://")
	if i < 0 {
		return uri
	}
	rest := uri[i+3:]
	at := strings.IndexByte(rest, '@')
	if at < 0 || strings.ContainsAny(rest[:at], "/?#") {
		return uri
	}
	return uri[:i+3] + "****" + rest[at:]
}

// View is a profile as shown to a UI: key masked unless reveal is requested.
type View struct {
	Profile
	Active bool `json:"active"`
}

func (s *Store) List(reveal bool) []View {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]View, 0, len(s.d.Profiles))
	for _, p := range s.d.Profiles {
		if !reveal {
			p.URI = Mask(p.URI)
		}
		out = append(out, View{p, p.ID == s.d.Active})
	}
	return out
}

func (s *Store) Get(id string, reveal bool) (Profile, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.d.Profiles {
		if p.ID == id {
			if !reveal {
				p.URI = Mask(p.URI)
			}
			return p, true
		}
	}
	return Profile{}, false
}

// ActiveURI returns the full URI of the active profile.
func (s *Store) ActiveURI() (Profile, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.d.Profiles {
		if p.ID == s.d.Active {
			return p, true
		}
	}
	return Profile{}, false
}

func (s *Store) Add(uri, name string) (Profile, error) {
	cfg, err := api.ParseURI(strings.TrimSpace(uri))
	if err != nil {
		return Profile{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	uri = api.FormatURI(cfg)
	for _, p := range s.d.Profiles {
		if p.URI == uri {
			return p, nil // already there
		}
	}
	if name == "" {
		name = cfg.Name
	}
	if name == "" {
		name = cfg.Server
	}
	p := Profile{ID: newID("p"), Name: name, URI: uri, Source: "manual", Added: time.Now().UTC()}
	s.d.Profiles = append(s.d.Profiles, p)
	if s.d.Active == "" {
		s.d.Active = p.ID
	}
	return p, s.save()
}

func (s *Store) Rename(id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.d.Profiles {
		if s.d.Profiles[i].ID == id {
			s.d.Profiles[i].Name = name
			return s.save()
		}
	}
	return os.ErrNotExist
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.d.Profiles {
		if s.d.Profiles[i].ID == id {
			s.d.Profiles = append(s.d.Profiles[:i], s.d.Profiles[i+1:]...)
			if s.d.Active == id {
				s.d.Active = ""
				if len(s.d.Profiles) > 0 {
					s.d.Active = s.d.Profiles[0].ID
				}
			}
			return s.save()
		}
	}
	return os.ErrNotExist
}

func (s *Store) SetActive(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.d.Profiles {
		if p.ID == id {
			s.d.Active = id
			return s.save()
		}
	}
	return os.ErrNotExist
}

// ImportResult describes a text import.
type ImportResult struct {
	Added   int      `json:"added"`
	Skipped int      `json:"skipped"`
	Errors  []string `json:"errors,omitempty"` // never contains keys
}

// ParseLinks extracts snowlink:// links from plain text or a base64 blob.
func ParseLinks(text string) (links []string, skipped int) {
	lines := func(t string) []string {
		var out []string
		sc := bufio.NewScanner(strings.NewReader(t))
		sc.Buffer(make([]byte, 64*1024), 4<<20)
		for sc.Scan() {
			l := strings.TrimSpace(sc.Text())
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			out = append(out, l)
		}
		return out
	}
	ls := lines(text)
	has := false
	for _, l := range ls {
		if strings.HasPrefix(l, "snowlink://") {
			has = true
		}
	}
	if !has {
		compact := strings.Join(strings.Fields(text), "")
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if b, err := enc.DecodeString(compact); err == nil && len(b) > 0 {
				ls = lines(string(b))
				break
			}
		}
	}
	for _, l := range ls {
		if strings.HasPrefix(l, "snowlink://") {
			links = append(links, l)
		} else {
			skipped++
		}
	}
	return
}

func (s *Store) ImportText(text string) (ImportResult, error) {
	links, skipped := ParseLinks(text)
	res := ImportResult{Skipped: skipped}
	if len(links) == 0 {
		return res, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	existing := make(map[string]struct{}, len(s.d.Profiles))
	for _, p := range s.d.Profiles {
		existing[p.URI] = struct{}{}
	}
	changed := false
	for _, l := range links {
		cfg, err := api.ParseURI(strings.TrimSpace(l))
		if err != nil {
			res.Skipped++
			res.Errors = append(res.Errors, sanitizeErr(err))
			continue
		}
		uri := api.FormatURI(cfg)
		if _, ok := existing[uri]; ok {
			continue
		}
		existing[uri] = struct{}{}
		name := cfg.Name
		if name == "" {
			name = cfg.Server
		}
		p := Profile{ID: newID("p"), Name: name, URI: uri, Source: "manual", Added: time.Now().UTC()}
		s.d.Profiles = append(s.d.Profiles, p)
		if s.d.Active == "" {
			s.d.Active = p.ID
		}
		res.Added++
		changed = true
	}
	if changed {
		if err := s.save(); err != nil {
			return res, err
		}
	}
	return res, nil
}

// sanitizeErr makes sure an error string cannot carry the key.
func sanitizeErr(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "snowlink://"); i >= 0 {
		return msg[:i] + "snowlink://****"
	}
	return msg
}

// ---- subscriptions ----

func (s *Store) Subscriptions() []Subscription {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Subscription(nil), s.d.Subscriptions...)
}

func (s *Store) AddSubscription(name, rawURL string, intervalH int, via string) (Subscription, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return Subscription{}, errors.New("subscription url must be http(s)")
	}
	if via == "" {
		via = "auto"
	}
	if via != "auto" && via != "direct" && via != "proxy" {
		return Subscription{}, fmt.Errorf("bad via %q", via)
	}
	if intervalH <= 0 {
		intervalH = 24
	}
	if name == "" {
		name = u.Host
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := Subscription{ID: newID("s"), Name: name, URL: rawURL, IntervalH: intervalH, Via: via}
	s.d.Subscriptions = append(s.d.Subscriptions, sub)
	return sub, s.save()
}

func (s *Store) DeleteSubscription(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.d.Subscriptions {
		if s.d.Subscriptions[i].ID == id {
			s.d.Subscriptions = append(s.d.Subscriptions[:i], s.d.Subscriptions[i+1:]...)
			src := "sub:" + id
			keep := s.d.Profiles[:0]
			for _, p := range s.d.Profiles {
				if p.Source != src {
					keep = append(keep, p)
				}
			}
			s.d.Profiles = keep
			if _, ok := s.find(s.d.Active); !ok {
				s.d.Active = ""
				if len(s.d.Profiles) > 0 {
					s.d.Active = s.d.Profiles[0].ID
				}
			}
			return s.save()
		}
	}
	return os.ErrNotExist
}

func (s *Store) find(id string) (int, bool) {
	for i, p := range s.d.Profiles {
		if p.ID == id {
			return i, true
		}
	}
	return -1, false
}

// Fetcher downloads a subscription body. via is "direct" or "proxy".
type Fetcher func(ctx context.Context, rawURL, via string) ([]byte, error)

// UpdateResult describes a subscription refresh.
type UpdateResult struct {
	Added, Removed, Kept int
	Skipped              int
	Warnings             []string
}

func key(p Profile) string {
	cfg, err := api.ParseURI(p.URI)
	if err != nil {
		return p.Name
	}
	return p.Name + "|" + cfg.Server
}

// UpdateSubscription refreshes one subscription. For via=auto it tries direct, then proxy.
// A failed fetch leaves existing profiles untouched and records the error.
func (s *Store) UpdateSubscription(ctx context.Context, id string, fetch Fetcher) (UpdateResult, error) {
	s.mu.Lock()
	var sub *Subscription
	for i := range s.d.Subscriptions {
		if s.d.Subscriptions[i].ID == id {
			sub = &s.d.Subscriptions[i]
		}
	}
	if sub == nil {
		s.mu.Unlock()
		return UpdateResult{}, os.ErrNotExist
	}
	rawURL, via := sub.URL, sub.Via
	s.mu.Unlock()

	var body []byte
	var err error
	tries := []string{via}
	if via == "auto" {
		tries = []string{"direct", "proxy"}
	}
	for _, v := range tries {
		if body, err = fetch(ctx, rawURL, v); err == nil {
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sub = nil
	for i := range s.d.Subscriptions {
		if s.d.Subscriptions[i].ID == id {
			sub = &s.d.Subscriptions[i]
			break
		}
	}
	if sub == nil {
		return UpdateResult{}, os.ErrNotExist
	}
	if err != nil {
		sub.LastError = sanitizeErr(err)
		s.save()
		return UpdateResult{}, err
	}
	links, skipped := ParseLinks(string(body))
	res := UpdateResult{Skipped: skipped}
	src := "sub:" + id
	var fresh []Profile
	seen := map[string]bool{}
	for _, l := range links {
		cfg, perr := api.ParseURI(l)
		if perr != nil {
			res.Skipped++
			continue
		}
		u := api.FormatURI(cfg)
		if seen[u] {
			continue
		}
		seen[u] = true
		name := cfg.Name
		if name == "" {
			name = cfg.Server
		}
		fresh = append(fresh, Profile{Name: name, URI: u, Source: src, Added: time.Now().UTC()})
	}
	if len(fresh) == 0 {
		sub.LastError = "subscription contained no usable links; kept previous profiles"
		s.save()
		return res, errors.New(sub.LastError)
	}
	oldByKey := map[string]Profile{}
	var rest []Profile
	for _, p := range s.d.Profiles {
		if p.Source == src {
			oldByKey[key(p)] = p
		} else {
			rest = append(rest, p)
		}
	}
	activeOld, _ := s.find(s.d.Active)
	var activeProfile *Profile
	if activeOld >= 0 && s.d.Profiles[activeOld].Source == src {
		ap := s.d.Profiles[activeOld]
		activeProfile = &ap
	}
	newActive := s.d.Active
	for i := range fresh {
		if o, ok := oldByKey[key(fresh[i])]; ok {
			fresh[i].ID = o.ID // stable id for unchanged entries
			delete(oldByKey, key(fresh[i]))
			res.Kept++
		} else {
			fresh[i].ID = newID("p")
			res.Added++
		}
	}
	res.Removed = len(oldByKey)
	if activeProfile != nil {
		if _, still := func() (Profile, bool) {
			for _, p := range fresh {
				if p.ID == activeProfile.ID {
					return p, true
				}
			}
			return Profile{}, false
		}(); !still {
			// the active profile vanished from the subscription: keep it so the running connection survives
			fresh = append(fresh, *activeProfile)
			res.Removed--
			res.Warnings = append(res.Warnings, fmt.Sprintf("active profile %q is no longer in the subscription; kept it", activeProfile.Name))
		}
	}
	s.d.Profiles = append(rest, fresh...)
	s.d.Active = newActive
	if _, ok := s.find(s.d.Active); !ok && len(s.d.Profiles) > 0 {
		s.d.Active = s.d.Profiles[0].ID
	}
	sub.LastUpdate = time.Now().UTC()
	sub.LastError = ""
	return res, s.save()
}

// HTTPFetcher builds a Fetcher. proxyURL (e.g. "socks5://127.0.0.1:7890" or "http://...") is used for via=proxy;
// when empty, via=proxy fails.
func HTTPFetcher(proxyURL string) Fetcher {
	return func(ctx context.Context, rawURL, via string) ([]byte, error) {
		tr := &http.Transport{Proxy: nil, TLSHandshakeTimeout: 10 * time.Second}
		defer tr.CloseIdleConnections()
		if via == "proxy" {
			if proxyURL == "" {
				return nil, errors.New("local proxy is not running")
			}
			pu, err := url.Parse(proxyURL)
			if err != nil {
				return nil, err
			}
			tr.Proxy = http.ProxyURL(pu)
		}
		cl := &http.Client{
			Transport: tr,
			Timeout:   30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				if len(via) > 0 && via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
					return errors.New("refusing HTTPS to HTTP redirect")
				}
				return nil
			},
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, sanitizeURLErr(err, rawURL)
		}
		req.Header.Set("User-Agent", "snowlink-client")
		resp, err := cl.Do(req)
		if err != nil {
			return nil, sanitizeURLErr(err, rawURL)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("subscription server returned %d", resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	}
}

// subscription URLs often carry a token in the query string or path (and may redirect
// to another tokenized URL); strip all URLs before exposing errors to logs or UI.
func sanitizeURLErr(err error, rawURL string) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		cleaned := &url.Error{Op: ue.Op, URL: "<subscription url>", Err: ue.Err}
		return errors.New(strings.ReplaceAll(cleaned.Error(), rawURL, "<subscription url>"))
	}
	return errors.New(strings.ReplaceAll(err.Error(), rawURL, "<subscription url>"))
}
