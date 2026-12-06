// Package app is the controller shared by the Windows control API (client/ctl) and the Android
// binding (client/mobile): it owns the data directory, settings, profiles and the running engine.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"snowlink.local/client/engine"
	"snowlink.local/client/profile"
	"snowlink.local/client/route"
)

type Options struct {
	DataDir string
	Protect func(fd uintptr) bool // Android: VpnService.protect
	Logf    func(level, msg string)
}

type App struct {
	opts  Options
	store *profile.Store

	mu        sync.Mutex
	settings  engine.Config
	eng       *engine.Engine
	tunFD     int // fd handed to the last Start (Android), reused on profile switch
	stopSched context.CancelFunc
}

var ErrNoProfile = errors.New("no profile selected")

func New(o Options) (*App, error) {
	if o.DataDir == "" {
		return nil, errors.New("app: DataDir is required")
	}
	if err := os.MkdirAll(filepath.Join(o.DataDir, "logs"), 0o700); err != nil {
		return nil, err
	}
	st, err := profile.Open(o.DataDir)
	if err != nil {
		return nil, err
	}
	a := &App{opts: o, store: st, tunFD: -1}
	a.settings, err = a.loadSettings()
	if err != nil {
		return nil, err
	}
	return a, nil
}

func (a *App) Store() *profile.Store { return a.store }

func (a *App) settingsPath() string { return filepath.Join(a.opts.DataDir, "settings.json") }

func (a *App) loadSettings() (engine.Config, error) {
	b, err := os.ReadFile(a.settingsPath())
	if errors.Is(err, os.ErrNotExist) {
		c := engine.Config{}
		c.TUN.FD = -1
		return c.WithDefaults(), nil
	}
	if err != nil {
		return engine.Config{}, err
	}
	c, err := engine.ParseConfig(b)
	if err != nil {
		return engine.Config{}, fmt.Errorf("settings.json: %w", err)
	}
	c.Profile = "" // never persisted here
	return c, nil
}

// Settings returns the stored configuration (without any profile/key).
func (a *App) Settings() engine.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settings
}

// SetSettings validates and stores a new configuration. If the engine is running, fields that can be
// applied live (mode, rules) are applied; restartRequired reports whether others changed.
func (a *App) SetSettings(c engine.Config) (restartRequired bool, err error) {
	c.Profile = ""
	c = c.WithDefaults()
	if err := c.Validate(); err != nil {
		return false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	old := a.settings
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := a.settingsPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, a.settingsPath()); err != nil {
		return false, err
	}
	a.settings = c
	if a.eng != nil && a.eng.Status().Running {
		if err := a.eng.SetMode(c.Mode); err != nil {
			return false, err
		}
		if err := a.eng.SetRules(c.Rules, c.Final); err != nil {
			return false, err
		}
		o, n := old, c
		o.Mode, o.Rules, o.Final, n.Mode, n.Rules, n.Final = "", nil, "", "", nil, ""
		ob, _ := json.Marshal(o)
		nb, _ := json.Marshal(n)
		restartRequired = string(ob) != string(nb)
	}
	return restartRequired, nil
}

// Start launches the engine with the stored settings and the active profile. override (optional)
// replaces the settings for this run only; tunFD >= 0 selects the Android fd path.
func (a *App) Start(ctx context.Context, override *engine.Config, tunFD int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.startLocked(ctx, override, tunFD)
}

func (a *App) startLocked(ctx context.Context, override *engine.Config, tunFD int) error {
	if a.eng != nil && a.eng.Status().Running {
		return errors.New("already running")
	}
	cfg := a.settings
	if override != nil {
		cfg = override.WithDefaults()
	}
	if cfg.DataDir == "" {
		cfg.DataDir = a.opts.DataDir
	}
	if tunFD >= 0 {
		cfg.TUN.Enabled, cfg.TUN.FD = true, tunFD
	}
	if p, ok := a.store.ActiveURI(); ok {
		cfg.Profile = p.URI
	} else if cfg.Mode != engine.ModeDirect {
		return ErrNoProfile
	}
	e, err := engine.New(engine.Options{Config: cfg, Protect: a.opts.Protect, DataDir: a.opts.DataDir, Logf: a.opts.Logf})
	if err != nil {
		return err
	}
	if err := e.Start(ctx); err != nil {
		return err
	}
	a.tunFD = tunFD
	a.eng = e
	return nil
}

func (a *App) Stop() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopLocked(false)
}

func (a *App) stopLocked(keepTUNFD bool) error {
	var err error
	if a.eng != nil {
		err = a.eng.Stop()
	}
	if !keepTUNFD && a.tunFD >= 0 {
		closeFD(a.tunFD)
		a.tunFD = -1
	}
	return err
}

// Engine returns the current engine (nil before the first Start).
func (a *App) Engine() *engine.Engine {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.eng
}

func (a *App) Running() bool {
	e := a.Engine()
	return e != nil && e.Status().Running
}

func (a *App) Status() engine.Status {
	if e := a.Engine(); e != nil {
		return e.Status()
	}
	return engine.Status{Mode: string(a.Settings().Mode), State: "idle"}
}

func (a *App) SetMode(m engine.Mode) error {
	switch m {
	case engine.ModeRule, engine.ModeGlobal, engine.ModeDirect:
	default:
		return fmt.Errorf("bad mode %q", m)
	}
	a.mu.Lock()
	s := a.settings
	s.Mode = m
	a.mu.Unlock()
	_, err := a.SetSettings(s)
	return err
}

// Activate switches the active profile; if running, the engine is restarted on the new profile.
func (a *App) Activate(ctx context.Context, id string) error {
	if err := a.store.SetActive(id); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.eng == nil || !a.eng.Status().Running {
		return nil
	}
	tunFD := a.tunFD
	if err := a.stopLocked(true); err != nil {
		return err
	}
	return a.startLocked(ctx, nil, tunFD)
}

// LocalProxyURL returns the running local proxy for subscription fetching via=proxy ("" if none).
func (a *App) LocalProxyURL() string {
	e := a.Engine()
	if e == nil || !e.Status().Running {
		return ""
	}
	if s, h := e.Addrs(); h != "" {
		return "http://" + h
	} else if s != "" {
		return "socks5://" + s
	}
	return ""
}

func (a *App) UpdateSubscription(ctx context.Context, id string) (profile.UpdateResult, error) {
	return a.store.UpdateSubscription(ctx, id, func(ctx context.Context, u, via string) ([]byte, error) {
		return profile.HTTPFetcher(a.LocalProxyURL())(ctx, u, via)
	})
}

// StartSubscriptionScheduler refreshes due subscriptions hourly until ctx ends or Close is called.
func (a *App) StartSubscriptionScheduler(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.stopSched = cancel
	a.mu.Unlock()
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			for _, s := range a.store.Subscriptions() {
				if time.Since(s.LastUpdate) >= time.Duration(s.IntervalH)*time.Hour {
					c, cancel := context.WithTimeout(ctx, time.Minute)
					a.UpdateSubscription(c, s.ID)
					cancel()
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (a *App) Close() error {
	a.mu.Lock()
	if a.stopSched != nil {
		a.stopSched()
	}
	a.mu.Unlock()
	return a.Stop()
}

// Rules helpers for the UI.
func (a *App) SetRules(rules []route.Rule, final route.Action) error {
	s := a.Settings()
	s.Rules, s.Final = rules, final
	_, err := a.SetSettings(s)
	return err
}
