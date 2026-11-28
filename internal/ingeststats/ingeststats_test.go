package ingeststats

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/pipeline/events"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
)

type fakeProjects map[string]auth.ProjectRef

func (f fakeProjects) ResolveProject(_ context.Context, ref string) (auth.ProjectRef, error) {
	if p, ok := f[ref]; ok {
		return p, nil
	}
	for _, p := range f {
		if strconv.FormatInt(p.ID, 10) == ref {
			return p, nil
		}
	}
	return auth.ProjectRef{}, api.Errorf(api.CodeNotFound, "no project %s", ref)
}

func setupPG(t *testing.T) (*pgxpool.Pool, fakeProjects) {
	t.Helper()
	ctx := context.Background()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	projects := fakeProjects{}
	for _, slug := range []string{"alpha", "beta"} {
		var id int64
		prefix := strings.ToUpper(slug)
		if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ($1)`, prefix); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name) VALUES ($1, $2, $1) RETURNING id`, slug, prefix).Scan(&id); err != nil {
			t.Fatal(err)
		}
		projects[slug] = auth.ProjectRef{ID: id, Slug: slug}
	}
	ins := func(slug, day, kind, reason string, n int64) {
		if _, err := pool.Exec(ctx, `INSERT INTO ingest_counters (project_id, day, kind, reason, n) VALUES ($1, $2, $3, $4, $5)`,
			projects[slug].ID, day, kind, reason, n); err != nil {
			t.Fatal(err)
		}
	}
	ins("alpha", "2026-11-25", "rejected", "bad_timestamp", 100) // before the window
	ins("alpha", "2026-11-26", "rejected", "bad_timestamp", 3)
	ins("alpha", "2026-11-27", "rejected", "bad_timestamp", 1)
	ins("alpha", "2026-11-27", "sdk_dropped", "expired", 12)
	ins("beta", "2026-11-27", "sentry_item_dropped", "session", 7)
	ins("beta", "2026-11-27", "rejected", "bad_id", 2)
	return pool, projects
}

var now = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func newHandler(pool *pgxpool.Pool, projects fakeProjects) *Handler {
	analytics := spool.Stats{Bytes: 5000, MaxBytes: 1 << 31, Segments: 2, Consumers: []spool.ConsumerStats{
		{Name: "events", Backlog: 10, BacklogBytes: 900, OldestAge: 2 * time.Second},
		{Name: "people", Backlog: 40, BacklogBytes: 4000, OldestAge: time.Minute},
	}}
	sentry := spool.Stats{MaxBytes: 1 << 31, Segments: 1, Full: true, Consumers: []spool.ConsumerStats{{Name: "crash"}}}
	return New(Options{
		Projects: projects, DB: pool, Now: func() time.Time { return now },
		Topics: []Topic{{"analytics", func() spool.Stats { return analytics }}, {"sentry", func() spool.Stats { return sentry }}},
		Events: func() events.Snapshot {
			return events.Snapshot{Written: 5, Failures: 1, LastSuccess: now.Add(-time.Second), Backlog: 10, OldestAge: 2 * time.Second}
		},
	})
}

func get(t *testing.T, h *Handler, p auth.Principal, query string) (*api.IngestStats, error) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/v1/stats/ingest?"+query, nil)
	ctx := httpd.WithPrincipal(r.Context(), p)
	return h.Stats(ctx, r.WithContext(ctx))
}

func TestStatsAllProjects(t *testing.T) {
	pool, projects := setupPG(t)
	h := newHandler(pool, projects)
	since := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC).UnixMilli()
	out, err := get(t, h, auth.Principal{Kind: api.TokenCLI, Role: api.RoleViewer}, "since_ms="+strconv.FormatInt(since, 10))
	if err != nil {
		t.Fatal(err)
	}
	if out.SinceMs != since {
		t.Errorf("since %d", out.SinceMs)
	}
	if want := map[string]int64{"bad_timestamp": 4, "bad_id": 2}; !reflect.DeepEqual(out.BatchRejected, want) {
		t.Errorf("rejected %v", out.BatchRejected)
	}
	if out.SDKDropped["expired"] != 12 || out.SentryItemsDropped["session"] != 7 {
		t.Errorf("sdk %v sentry %v", out.SDKDropped, out.SentryItemsDropped)
	}
	if len(out.Counters) != 5 || out.Counters[0] != (api.IngestCounter{Project: "alpha", Day: "2026-11-26", Kind: "rejected", Reason: "bad_timestamp", N: 3}) {
		t.Errorf("counters %+v", out.Counters)
	}
	if len(out.Spool) != 2 {
		t.Fatalf("spool %+v", out.Spool)
	}
	a, s := out.Spool[0], out.Spool[1]
	if a.Topic != "analytics" || a.BacklogBytes != 4000 || a.OldestPendingMs != now.Add(-time.Minute).UnixMilli() || a.Full || len(a.Consumers) != 2 {
		t.Errorf("analytics %+v", a)
	}
	if a.Consumers[0] != (api.SpoolConsumerStats{Name: "events", Backlog: 10, BacklogBytes: 900, OldestPendingMs: now.Add(-2 * time.Second).UnixMilli()}) {
		t.Errorf("events consumer %+v", a.Consumers[0])
	}
	if s.Topic != "sentry" || !s.Full || s.OldestPendingMs != 0 || s.Consumers[0].OldestPendingMs != 0 {
		t.Errorf("sentry %+v", s)
	}
	if e := out.EventsConsumer; e == nil || e.Written != 5 || e.Failures != 1 || e.Backlog != 10 || e.LastSuccessMs != now.Add(-time.Second).UnixMilli() {
		t.Errorf("events %+v", out.EventsConsumer)
	}
}

// TestAcceptedAndCrash: batch_accepted / sentry_accepted rows fill the three
// totals; the crash consumer's snapshot shows up as crash_pipeline.
func TestAcceptedAndCrash(t *testing.T) {
	pool, projects := setupPG(t)
	ctx := context.Background()
	for _, r := range []struct {
		slug, kind, reason string
		n                  int64
	}{
		{"alpha", "batch_accepted", "records", 30}, {"beta", "batch_accepted", "records", 12},
		{"alpha", "sentry_accepted", "event", 2}, {"beta", "sentry_accepted", "event", 1},
		{"beta", "sentry_accepted", "attachment", 3},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO ingest_counters (project_id, day, kind, reason, n) VALUES ($1, '2026-11-27', $2, $3, $4)`,
			projects[r.slug].ID, r.kind, r.reason, r.n); err != nil {
			t.Fatal(err)
		}
	}
	h := newHandler(pool, projects)
	out, err := get(t, h, auth.Principal{Kind: api.TokenCLI, Role: api.RoleViewer}, "")
	if err != nil {
		t.Fatal(err)
	}
	if out.BatchAccepted != 42 || out.SentryEvents != 3 || out.SentryAttachments != 3 {
		t.Errorf("accepted %d events %d attachments %d", out.BatchAccepted, out.SentryEvents, out.SentryAttachments)
	}
	if out.CrashPipeline != nil {
		t.Errorf("crash_pipeline without a consumer: %+v", out.CrashPipeline)
	}
	h.o.Crash = func() (crash.Snapshot, bool) {
		return crash.Snapshot{Processed: 4, Duplicates: 1, NewIssues: 2, Attachments: 3, LastSuccess: now.Add(-time.Second),
			Backlog: 2, OldestAge: 5 * time.Second}, true
	}
	out, err = get(t, h, auth.Principal{Kind: api.TokenCLI, Role: api.RoleViewer}, "project=beta")
	if err != nil {
		t.Fatal(err)
	}
	want := api.CrashPipelineStats{Processed: 4, Duplicates: 1, NewIssues: 2, Attachments: 3,
		LastSuccessMs: now.Add(-time.Second).UnixMilli(), Backlog: 2, OldestPendingMs: now.Add(-5 * time.Second).UnixMilli()}
	if out.CrashPipeline == nil || *out.CrashPipeline != want {
		t.Errorf("crash_pipeline %+v", out.CrashPipeline)
	}
	if out.BatchAccepted != 12 || out.SentryEvents != 1 || out.SentryAttachments != 3 {
		t.Errorf("beta: accepted %d events %d attachments %d", out.BatchAccepted, out.SentryEvents, out.SentryAttachments)
	}
}

func TestStatsProjectScope(t *testing.T) {
	pool, projects := setupPG(t)
	h := newHandler(pool, projects)
	beta := projects["beta"].ID
	scoped := auth.Principal{Kind: api.TokenCLI, Role: api.RoleViewer, ProjectIDs: []int64{beta}}

	// No project param: only the token's projects. Default window: since now − 24 h.
	out, err := get(t, h, scoped, "")
	if err != nil {
		t.Fatal(err)
	}
	if out.SinceMs != now.Add(-24*time.Hour).UnixMilli() {
		t.Errorf("default since %d", out.SinceMs)
	}
	for _, c := range out.Counters {
		if c.Project != "beta" {
			t.Errorf("scoped token sees %+v", c)
		}
	}
	if len(out.Counters) != 2 {
		t.Errorf("counters %+v", out.Counters)
	}

	// Another project explicitly → 403.
	if _, err := get(t, h, scoped, "project=alpha"); err == nil || err.(*api.Error).Code != api.CodeForbidden {
		t.Errorf("alpha with beta token: %v", err)
	}
	// All-project token asking for one project.
	out, err = get(t, h, auth.Principal{Kind: api.TokenCLI, Role: api.RoleViewer}, "project=alpha&since_ms=1")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Counters) != 4 || out.BatchRejected["bad_timestamp"] != 104 || out.SentryItemsDropped != nil {
		t.Errorf("alpha: %+v", out)
	}
}

func TestPostgresDown(t *testing.T) {
	cfg, _ := pgxpool.ParseConfig("postgres://x:y@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	h := newHandler(pool, fakeProjects{})
	_, err = get(t, h, auth.Principal{Kind: api.TokenCLI, Role: api.RoleViewer}, "")
	if ae, ok := err.(*api.Error); !ok || ae.Code != api.CodeUnavailable {
		t.Fatalf("err %v", err)
	}
}

// Through the real middleware: no token → 401.
func TestRouteRequiresToken(t *testing.T) {
	pool := testutil.PG(t)
	if err := pg.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, auth.Options{})
	mux := http.NewServeMux()
	h := newHandler(pool, fakeProjects{})
	h.o.Auth = svc
	h.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, api.PathStatsIngest, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}
