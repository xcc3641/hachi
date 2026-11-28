package app

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/ingest/analytics"
	sentryingest "github.com/xcc3641/hachi/internal/ingest/sentry"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/selfmon"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/symbolicate"
)

// Deps is everything a module may use. PG and CH are always non-nil; they
// dial lazily, so a database that is down shows up as query errors, not nil.
type Deps struct {
	Cfg config.Config
	Log *slog.Logger
	PG  *pgxpool.Pool
	CH  driver.Conn
	Mux *http.ServeMux // register routes with Go 1.22 patterns: "POST /v1/batch"

	// Keys resolves ingest credentials from memory (D14): the
	// Postgres-backed auth service, falling back to HACHI_DEV_KEYS when
	// HACHI_ENV=dev.
	Keys auth.KeyResolver
	// Auth is the same service as Keys plus tokens, pairing and projects;
	// /v1 handlers register with httpd.Handle(d.Mux, d.Auth, route, h).
	Auth *auth.Service

	// CHReady flips once ClickHouse migrations have been applied; wait on it
	// (Wait / Done / IsReady) before the first ClickHouse write or query.
	CHReady *ch.Ready

	// The two disk queues (D4). Ingest handlers Append; pipeline
	// consumers read with Consumer("events" | "people") and Consumer("crash").
	AnalyticsSpool *spool.Spool
	SentrySpool    *spool.Spool

	// Set by crashPipeline (M3-4), shared with the sentry-cli upload API and
	// the issue API: one symbolicator per process (its caches hold DWARF).
	DebugFiles   *debugfiles.Store
	Symbolicator *symbolicate.Symbolicator
	Attachments  *attachments.Store

	crashSnapshot func() crash.Snapshot // set by crashPipeline; /v1/stats/ingest reads it
	selfMon       *selfmon.Reporter     // set by selfMonitor (first module); nil = off

	bg context.Context
	wg *sync.WaitGroup
}

// Go runs fn in the background for the life of the process. Its ctx is
// cancelled only after the HTTP server has stopped accepting and drained
// requests, so a consumer can flush what handlers already handed it. Run waits
// for every fn to return before closing PG and CH. Errors and panics are
// logged and self-reported; a panicking fn is restarted (selfmon.go).
func (d *Deps) Go(name string, fn func(ctx context.Context) error) {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.supervise(name, fn)
	}()
}

// Module wires one feature into `hachi serve`: register routes on d.Mux,
// start workers with d.Go. Returning an error aborts startup. Modules run in
// slice order, before the HTTP listener opens.
type Module func(ctx context.Context, d *Deps) error

// modules is the one wiring point. 接线只在这里加一行：each feature adds a
// single entry below and touches nothing else in internal/app.
var modules = []Module{
	selfMonitor,
	migratePG,
	migrateCH,
	health,
	ingestAnalytics,
	ingestSentry,
	ingestWeb,
	adminAPI,
	queryAPI,
	eventsPipeline,
	peoplePipeline,
	crashPipeline,
	crashAPI,
	sentryCLI,
	alerts,
	backgroundJobs,
}

// migratePG applies Postgres migrations before anything else starts.
// Postgres is a hard dependency at startup (keys and issues live there); if it
// stays unreachable the process exits and the container restart policy retries.
func migratePG(ctx context.Context, d *Deps) error { return pg.MigrateOnStart(ctx, d.PG) }

// migrateCH applies ClickHouse migrations in the background and retries until
// they succeed (D13: ClickHouse is not a startup dependency).
// Anything that writes to or queries ClickHouse waits on d.CHReady first.
func migrateCH(ctx context.Context, d *Deps) error {
	cred, err := ch.CredentialsFromDSN(d.Cfg.CHDSN)
	if err != nil {
		return err
	}
	d.Go("ch-migrate", func(ctx context.Context) error { return d.CHReady.Run(ctx, d.CH, cred) })
	return nil
}

// ingestAnalytics serves POST /v1/batch (M1-1) and flushes its rejection counters.
func ingestAnalytics(ctx context.Context, d *Deps) error {
	h := analytics.New(analytics.Options{Keys: d.Keys, Spool: d.AnalyticsSpool, PG: d.PG, Log: d.Log})
	h.Register(d.Mux)
	d.Go("analytics-ingest-counters", h.Run)
	return nil
}

// ingestSentry serves /api/{project}/envelope/ and /store/ (M1-4) and flushes
// its dropped-item counters.
func ingestSentry(ctx context.Context, d *Deps) error {
	o := sentryingest.Options{Keys: d.Keys, Spool: d.SentrySpool, PG: d.PG, Log: d.Log}
	if err := o.FromEnv(os.LookupEnv); err != nil {
		return err
	}
	h := sentryingest.New(o)
	h.Register(d.Mux)
	d.Go("sentry-ingest-counters", h.Run)
	return nil
}
