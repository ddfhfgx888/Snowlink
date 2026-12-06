// Package mobile is the gomobile-compatible surface for Android: only strings, ints, bools,
// []byte and interfaces cross the boundary. Errors are returned as strings ("" = success) because
// gomobile maps (T, error) awkwardly for some callers; every method is safe to call from any thread.
package mobile

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"snowlink.local/client/app"
	"snowlink.local/client/engine"
	"snowlink.local/client/route"
)

// Protector is implemented in Java/Kotlin as VpnService.protect(int).
type Protector interface{ Protect(fd int) bool }

// EventSink receives one JSON document per event ({"type":...,"time":...,"data":...}).
// It is called from a Go goroutine: switch threads on the Java side and do not block.
type EventSink interface{ OnEvent(json string) }

type Core struct {
	a    *app.App
	sink EventSink

	mu     sync.Mutex
	cancel func()
}

// NewCore opens (or creates) the data directory. On error the returned Core is nil and the error text
// is in errOut-style form via the second constructor NewCoreChecked.
func NewCore(dataDir string, p Protector, s EventSink) *Core {
	c, _ := newCore(dataDir, p, s)
	return c
}

// NewCoreError returns "" if NewCore would succeed, else the reason (call before NewCore to show it).
func NewCoreError(dataDir string) string {
	_, err := newCore(dataDir, nil, nil)
	return errStr(err)
}

func newCore(dataDir string, p Protector, s EventSink) (*Core, error) {
	var protect func(fd uintptr) bool
	if p != nil {
		protect = func(fd uintptr) bool { return p.Protect(int(fd)) }
	}
	a, err := app.New(app.Options{DataDir: dataDir, Protect: protect})
	if err != nil {
		return nil, err
	}
	return &Core{a: a, sink: s}, nil
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

// Start launches the engine. tunFd is the detached VpnService fd (>=0) or -1 for proxy-only.
func (c *Core) Start(configJSON string, tunFd int) string {
	var override *engine.Config
	if configJSON != "" {
		cfg, err := engine.ParseConfig([]byte(configJSON))
		if err != nil {
			return err.Error()
		}
		override = &cfg
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := c.a.Start(ctx, override, tunFd); err != nil {
		return err.Error()
	}
	c.pump()
	return ""
}

func (c *Core) pump() {
	if c.sink == nil {
		return
	}
	e := c.a.Engine()
	if e == nil {
		return
	}
	c.mu.Lock()
	if c.cancel != nil {
		c.cancel()
	}
	ch, cancel := e.Subscribe()
	c.cancel = cancel
	c.mu.Unlock()
	go func() {
		for ev := range ch {
			c.sink.OnEvent(js(ev))
		}
	}()
}

func (c *Core) Stop() string {
	err := c.a.Stop()
	c.mu.Lock()
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	c.mu.Unlock()
	return errStr(err)
}

func (c *Core) SetMode(mode string) string { return errStr(c.a.SetMode(engine.Mode(mode))) }
func (c *Core) Status() string             { return js(c.a.Status()) }
func (c *Core) NetworkChanged() {
	if e := c.a.Engine(); e != nil {
		e.NetworkChanged()
	}
}

// Settings / SetSettings use the JSON config schema; SetSettings returns "" or an error text.
func (c *Core) Settings() string { return js(c.a.Settings()) }
func (c *Core) SetSettings(configJSON string) string {
	cfg, err := engine.ParseConfig([]byte(configJSON))
	if err != nil {
		return err.Error()
	}
	_, err = c.a.SetSettings(cfg)
	return errStr(err)
}

// SetRules takes {"rules":[...],"final":"proxy"}.
func (c *Core) SetRules(rulesJSON string) string {
	var b struct {
		Rules []route.Rule
		Final route.Action
	}
	if err := json.Unmarshal([]byte(rulesJSON), &b); err != nil {
		return err.Error()
	}
	return errStr(c.a.SetRules(b.Rules, b.Final))
}

// RouteTest returns {"action":..,"rule":..} or {"error":..}.
func (c *Core) RouteTest(target string) string {
	e := c.a.Engine()
	if e == nil {
		return js(map[string]string{"error": "not running"})
	}
	d, err := e.Route(target, "tcp")
	if err != nil {
		return js(map[string]string{"error": err.Error()})
	}
	return js(d)
}

// ImportLinks accepts snowlink:// links (one per line) or a base64 blob; returns {added,skipped,errors}.
func (c *Core) ImportLinks(text string) string {
	r, _ := c.a.Store().ImportText(text)
	return js(r)
}

// Profiles returns the masked list; ProfileURI returns the full URI for QR/copy.
func (c *Core) Profiles() string { return js(c.a.Store().List(false)) }
func (c *Core) ProfileURI(id string) string {
	p, ok := c.a.Store().Get(id, true)
	if !ok {
		return ""
	}
	return p.URI
}
func (c *Core) DeleteProfile(id string) string { return errStr(c.a.Store().Delete(id)) }
func (c *Core) SetActive(id string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := c.a.Activate(ctx, id); err != nil {
		return err.Error()
	}
	if c.a.Running() {
		c.pump()
	}
	return ""
}

func (c *Core) Subscriptions() string { return js(c.a.Store().Subscriptions()) }
func (c *Core) AddSubscription(name, url string) string {
	_, err := c.a.Store().AddSubscription(name, url, 24, "auto")
	return errStr(err)
}
func (c *Core) UpdateSubscription(id string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r, err := c.a.UpdateSubscription(ctx, id)
	if err != nil {
		return js(map[string]string{"error": err.Error()})
	}
	return js(r)
}

func (c *Core) Logs(n int) string {
	if e := c.a.Engine(); e != nil {
		return js(e.Logs(n))
	}
	return "[]"
}
