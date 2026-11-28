package app

import (
	"context"
	"os"

	"github.com/xcc3641/hachi/internal/ingeststats"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/pipeline/events"
)

// eventsPipeline runs the analytics events consumer (M1-2: queue → batches →
// ClickHouse, waits on d.CHReady) and serves GET /v1/stats/ingest. Tunables:
// HACHI_EVENTS_BATCH, HACHI_EVENTS_WAIT, HACHI_EVENTS_BACKOFF_MAX.
func eventsPipeline(ctx context.Context, d *Deps) error {
	o := events.Options{Spool: d.AnalyticsSpool, Conn: d.CH, Ready: d.CHReady, Log: d.Log}
	if err := o.FromEnv(os.LookupEnv); err != nil {
		return err
	}
	c := events.New(o)
	d.Go("events-consumer", replay(d.AnalyticsSpool, "events", c.Run))

	ingeststats.New(ingeststats.Options{
		Auth: d.Auth, Projects: d.Auth, DB: d.PG, Events: c.Snapshot,
		Crash: func() (crash.Snapshot, bool) { // set by crashPipeline, which runs later
			if d.crashSnapshot == nil {
				return crash.Snapshot{}, false
			}
			return d.crashSnapshot(), true
		},
		Topics: []ingeststats.Topic{
			{Name: "analytics", Stats: d.AnalyticsSpool.Stats},
			{Name: "sentry", Stats: d.SentrySpool.Stats},
		},
	}).Register(d.Mux)
	return nil
}
