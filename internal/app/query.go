package app

import (
	"context"
	"os"

	"github.com/xcc3641/hachi/internal/query"
	"github.com/xcc3641/hachi/internal/store/ch"
)

// queryAPI serves the analytics read API (M1-6): /v1/query/trends, /events,
// /sql and /v1/meta/*. Queries answer 503 until ClickHouse migrations are
// applied. HACHI_QUERY_TIMEOUT overrides the 30 s per-query limit.
func queryAPI(ctx context.Context, d *Deps) error {
	o := query.Options{CH: d.CH, Ready: d.CHReady, Auth: d.Auth, PG: d.PG, Log: d.Log}
	if err := o.FromEnv(os.LookupEnv); err != nil {
		return err
	}
	if opts, err := ch.Options(d.Cfg.CHDSN); err == nil {
		o.Redact = append(o.Redact, opts.Addr...)
		o.Redact = append(o.Redact, opts.Auth.Password)
		o.User = opts.Auth.Username
	}
	query.New(o).Register(d.Mux)
	return nil
}
