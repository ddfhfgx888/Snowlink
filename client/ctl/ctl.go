// Package ctl serves the local control API (HTTP JSON + SSE) described in CLIENTCORE-API.md §4.
package ctl

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"snowlink.local/client/app"
	"snowlink.local/client/engine"
	"snowlink.local/client/route"
)

const Version = "0.1.0"

type Server struct {
	a       *app.App
	token   string
	ln      net.Listener
	srv     *http.Server
	ctlPath string
	// TUNAllowed reports whether this process may create a TUN (e.g. is elevated); nil = assume yes.
	TUNAllowed func() bool
}

type Info struct {
	API   string `json:"api"`
	Token string `json:"token"`
}

// Listen starts the API on addr (must be loopback) and writes ctl.json (0600) into the data dir.
func Listen(a *app.App, addr, dataDir string) (*Server, Info, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, Info{}, err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, Info{}, errors.New("ctl: API address must be a loopback IP")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, Info{}, err
	}
	var tb [32]byte
	rand.Read(tb[:])
	s := &Server{a: a, token: hex.EncodeToString(tb[:]), ln: ln}
	s.srv = &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second}
	go s.srv.Serve(ln)
	info := Info{API: ln.Addr().String(), Token: s.token}
	b, _ := json.Marshal(info)
	ctlPath := filepath.Join(dataDir, "ctl.json")
	tmp := ctlPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		s.srv.Close()
		return nil, Info{}, err
	}
	if err := os.Rename(tmp, ctlPath); err != nil {
		_ = os.Remove(tmp)
		s.srv.Close()
		return nil, Info{}, err
	}
	s.ctlPath = ctlPath
	return s, info, nil
}

func (s *Server) Close() error {
	if s.ctlPath != "" {
		_ = os.Remove(s.ctlPath)
	}
	return s.srv.Close()
}

type apiErr struct {
	Code    string `json:"error"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, c, msg string) { writeJSON(w, code, apiErr{c, msg}) }

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	h := func(pattern string, f func(w http.ResponseWriter, r *http.Request)) { mux.HandleFunc(pattern, f) }

	h("GET /v1/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"version": Version, "platform": runtime.GOOS, "tun": true})
	})
	h("GET /v1/status", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.a.Status()) })
	h("POST /v1/start", func(w http.ResponseWriter, r *http.Request) {
		var override *engine.Config
		if b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20)); len(strings.TrimSpace(string(b))) > 0 {
			c, err := engine.ParseConfig(b)
			if err != nil {
				fail(w, 400, "bad_config", err.Error())
				return
			}
			override = &c
		}
		cfg := s.a.Settings()
		if override != nil {
			cfg = *override
		}
		if cfg.TUN.Enabled && s.TUNAllowed != nil && !s.TUNAllowed() {
			fail(w, 403, "needs_admin", "TUN needs administrator/root privileges")
			return
		}
		if err := s.a.Start(r.Context(), override, -1); err != nil {
			code, status := "start_failed", 500
			switch {
			case errors.Is(err, app.ErrNoProfile):
				code, status = "no_profile", 409
			case strings.HasPrefix(err.Error(), "tun:"):
				code = "tun_failed"
			}
			fail(w, status, code, err.Error())
			return
		}
		writeJSON(w, 200, s.a.Status())
	})
	h("POST /v1/stop", func(w http.ResponseWriter, r *http.Request) {
		if err := s.a.Stop(); err != nil {
			fail(w, 500, "stop_failed", err.Error())
			return
		}
		writeJSON(w, 200, s.a.Status())
	})
	h("PUT /v1/mode", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Mode engine.Mode }
		if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&b) != nil {
			fail(w, 400, "bad_config", "expected {\"mode\":\"rule|global|direct\"}")
			return
		}
		if err := s.a.SetMode(b.Mode); err != nil {
			fail(w, 400, "bad_config", err.Error())
			return
		}
		writeJSON(w, 200, s.a.Status())
	})
	h("GET /v1/config", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.a.Settings()) })
	h("PUT /v1/config", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		c, err := engine.ParseConfig(b)
		if err != nil {
			fail(w, 400, "bad_config", err.Error())
			return
		}
		rr, err := s.a.SetSettings(c)
		if err != nil {
			fail(w, 400, "bad_config", err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"restart_required": rr})
	})
	h("PUT /v1/rules", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Rules []route.Rule
			Final route.Action
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&b); err != nil {
			fail(w, 400, "bad_config", err.Error())
			return
		}
		if err := s.a.SetRules(b.Rules, b.Final); err != nil {
			fail(w, 400, "bad_config", err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	h("POST /v1/geo/reload", func(w http.ResponseWriter, r *http.Request) {
		e := s.a.Engine()
		if e == nil {
			fail(w, 409, "not_running", "engine not running")
			return
		}
		if err := e.ReloadGeo(); err != nil {
			fail(w, 400, "bad_config", err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	h("POST /v1/route/test", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Target, Network string }
		if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&b) != nil || b.Target == "" {
			fail(w, 400, "bad_config", "expected {\"target\":\"host:port\"}")
			return
		}
		if b.Network == "" {
			b.Network = "tcp"
		}
		e := s.a.Engine()
		if e == nil {
			fail(w, 409, "not_running", "start the engine first")
			return
		}
		d, err := e.Route(b.Target, b.Network)
		if err != nil {
			fail(w, 400, "bad_config", err.Error())
			return
		}
		writeJSON(w, 200, d)
	})
	h("POST /v1/network/reset", func(w http.ResponseWriter, r *http.Request) {
		if e := s.a.Engine(); e != nil {
			e.NetworkChanged()
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	h("GET /v1/connections", func(w http.ResponseWriter, r *http.Request) {
		if e := s.a.Engine(); e != nil {
			writeJSON(w, 200, e.Connections())
			return
		}
		writeJSON(w, 200, []any{})
	})
	h("GET /v1/logs", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if e := s.a.Engine(); e != nil {
			writeJSON(w, 200, e.Logs(n))
			return
		}
		writeJSON(w, 200, []string{})
	})
	h("GET /v1/events", s.events)

	// profiles
	st := s.a.Store()
	h("GET /v1/profiles", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, st.List(false)) })
	h("POST /v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ URI, Name string }
		if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&b) != nil {
			fail(w, 400, "bad_config", "expected {\"uri\":...}")
			return
		}
		p, err := st.Add(b.URI, b.Name)
		if err != nil {
			fail(w, 400, "bad_config", maskErr(err))
			return
		}
		p.URI = ""
		writeJSON(w, 200, p)
	})
	h("POST /v1/profiles/import", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Text string }
		if json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&b) != nil {
			fail(w, 400, "bad_config", "expected {\"text\":...}")
			return
		}
		res, _ := st.ImportText(b.Text)
		writeJSON(w, 200, res)
	})
	h("GET /v1/profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := st.Get(r.PathValue("id"), r.URL.Query().Get("reveal") == "1")
		if !ok {
			fail(w, 404, "not_found", "no such profile")
			return
		}
		writeJSON(w, 200, p)
	})
	h("PUT /v1/profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Name string }
		if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&b) != nil || b.Name == "" {
			fail(w, 400, "bad_config", "expected {\"name\":...}")
			return
		}
		if err := st.Rename(r.PathValue("id"), b.Name); err != nil {
			fail(w, 404, "not_found", "no such profile")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	h("DELETE /v1/profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := st.Delete(r.PathValue("id")); err != nil {
			fail(w, 404, "not_found", "no such profile")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	h("POST /v1/profiles/{id}/activate", func(w http.ResponseWriter, r *http.Request) {
		if err := s.a.Activate(r.Context(), r.PathValue("id")); err != nil {
			code := 500
			if errors.Is(err, os.ErrNotExist) {
				code = 404
			}
			fail(w, code, "activate_failed", maskErr(err))
			return
		}
		writeJSON(w, 200, s.a.Status())
	})

	// subscriptions
	h("GET /v1/subscriptions", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, st.Subscriptions()) })
	h("POST /v1/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Name, URL, Via string
			IntervalH      int `json:"interval_h"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&b) != nil {
			fail(w, 400, "bad_config", "expected {\"url\":...}")
			return
		}
		sub, err := st.AddSubscription(b.Name, b.URL, b.IntervalH, b.Via)
		if err != nil {
			fail(w, 400, "bad_config", err.Error())
			return
		}
		writeJSON(w, 200, sub)
	})
	h("POST /v1/subscriptions/{id}/update", func(w http.ResponseWriter, r *http.Request) {
		res, err := s.a.UpdateSubscription(r.Context(), r.PathValue("id"))
		if err != nil {
			code := 502
			if errors.Is(err, os.ErrNotExist) {
				code = 404
			}
			fail(w, code, "update_failed", maskErr(err))
			return
		}
		writeJSON(w, 200, res)
	})
	h("DELETE /v1/subscriptions/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := st.DeleteSubscription(r.PathValue("id")); err != nil {
			fail(w, 404, "not_found", "no such subscription")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	return s.guard(mux)
}

func maskErr(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "snowlink://"); i >= 0 {
		return msg[:i] + "snowlink://****"
	}
	return msg
}

// guard enforces the bearer token and a loopback Host header (DNS-rebinding defence).
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if ip := net.ParseIP(strings.Trim(host, "[]")); (ip == nil || !ip.IsLoopback()) && host != "localhost" {
			fail(w, 403, "unauthorized", "bad Host header")
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Header.Get("Authorization") == got || subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			fail(w, 401, "unauthorized", "missing or wrong token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// events streams engine events as SSE. It survives engine restarts by re-subscribing.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		fail(w, 500, "internal", "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	send := func(typ string, data any) bool {
		b, _ := json.Marshal(data)
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
		fl.Flush()
		return err == nil
	}
	if !send("status", s.a.Status()) {
		return
	}
	var cur *engine.Engine
	var ch <-chan engine.Event
	var cancel func()
	defer func() {
		if cancel != nil {
			cancel()
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	ctx := r.Context()
	for {
		if e := s.a.Engine(); e != cur && e != nil {
			if cancel != nil {
				cancel()
			}
			cur = e
			ch, cancel = e.Subscribe()
		}
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				ch = nil
				cur = nil
				continue
			}
			if !send(ev.Type, ev) {
				return
			}
		case <-tick.C:
			if cur == nil { // engine not created yet: keep the stream alive with idle status
				if !send("stats", s.a.Status()) {
					return
				}
			}
		}
	}
}

var _ = context.Background
