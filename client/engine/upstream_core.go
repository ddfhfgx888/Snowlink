package engine

import (
	"context"
	"net/netip"

	api "snowlink.local/api"
)

var _ Upstream = (*api.Client)(nil) // compile-time check: the real core satisfies Upstream

func init() {
	UpstreamFactory = func(uri string, protect func(fd uintptr) bool, resolver func(ctx context.Context, host string) ([]netip.Addr, error), logf func(string, ...any)) (Upstream, error) {
		cfg, err := api.ParseURI(uri)
		if err != nil {
			return nil, err
		}
		cfg.Protect = protect
		cfg.Resolver = resolver
		cfg.Logf = logf
		return api.NewClient(cfg)
	}
}
