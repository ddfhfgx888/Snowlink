package engine

import (
	"context"
	"time"

	api "snowlink.local/api"
	"snowlink.local/client/dnsx"
)

type Status struct {
	Running  bool             `json:"running"`
	Mode     string           `json:"mode"`
	State    string           `json:"state"`
	Up       uint64           `json:"up"`
	Down     uint64           `json:"down"`
	UpRate   uint64           `json:"up_rate"`
	DownRate uint64           `json:"down_rate"`
	Proxy    api.Stats        `json:"proxy"`
	Paths    []api.PathHealth `json:"paths"`
	Conns    int              `json:"conns"`
	TUN      bool             `json:"tun"`
	DNS      dnsx.Stats       `json:"dns"`
	Error    string           `json:"error,omitempty"`
}

func (e *Engine) Status() Status {
	running := e.running.Load()
	up := e.getUp()
	st := Status{Running: running, Mode: string(e.curMode()), State: api.State(e.upState.Load()).String(),
		Up: e.upB.Load(), Down: e.downB.Load(), UpRate: e.upRate.Load(), DownRate: e.downRate.Load(), TUN: e.tunActive()}
	if v, ok := e.lastErr.Load().(string); ok {
		st.Error = v
	}
	if up != nil && running {
		st.Proxy = up.Stats()
		st.Paths = up.Health()
	}
	if e.getDNS() != nil {
		st.DNS = e.getDNS().Stats()
	}
	e.connsMu.Lock()
	st.Conns = len(e.conns)
	e.connsMu.Unlock()
	return st
}

func (e *Engine) publishStatus() { e.bus.publish(Event{Type: "status", Data: e.Status()}) }

// Connections returns a snapshot of live connections.
func (e *Engine) Connections() []*ConnInfo {
	e.connsMu.Lock()
	defer e.connsMu.Unlock()
	out := make([]*ConnInfo, 0, len(e.conns))
	for _, c := range e.conns {
		out = append(out, c)
	}
	return out
}

func (e *Engine) statsLoop(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			u, d := e.upB.Load(), e.downB.Load()
			e.upRate.Store(u - e.lastUp.Swap(u))
			e.downRate.Store(d - e.lastDown.Swap(d))
			e.bus.publish(Event{Type: "stats", Data: e.Status()})
		}
	}
}
