package app

import (
	"context"

	"github.com/xcc3641/hachi/internal/ingest/web"
)

// ingestWeb serves the Umami-compatible POST /api/send and the tracker at
// /script.js (M7-1, D29 / D30), flushes its counters and keeps the
// monthly visitor salt. A Postgres outage at startup only means the month's
// salt lives in memory until it can be stored.
func ingestWeb(ctx context.Context, d *Deps) error {
	salts := web.NewSalts(d.PG, d.Log, nil)
	if err := salts.Load(ctx); err != nil {
		d.Log.Warn("web salt not stored yet; using an in-memory salt", "err", err)
	}
	h := web.New(web.Options{Keys: d.Auth, Spool: d.AnalyticsSpool, Salts: salts, PG: d.PG, Log: d.Log})
	h.Register(d.Mux)
	d.Go("web-ingest-counters", h.Run)
	d.Go("web-salts", salts.Run)
	return nil
}
