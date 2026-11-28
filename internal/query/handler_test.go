package query

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

type readyFlag struct{ atomic.Bool }

func (r *readyFlag) IsReady() bool { return r.Load() }

// TestHandlerAuth: roles, project scope, readiness and the SQL audit row,
// over HTTP with real Postgres tokens.
func TestHandlerAuth(t *testing.T) {
	ctx := context.Background()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, auth.Options{})
	if err := svc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	pa, err := svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: "alpha", Name: "A", ShortPrefix: "ALPHA"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: "beta", Name: "B", ShortPrefix: "BETA"}); err != nil {
		t.Fatal(err)
	}
	token := func(role api.Role, projects ...string) string {
		tc, err := svc.CreateToken(ctx, auth.ServerActor, api.TokenCreate{Kind: api.TokenCLI, Name: string(role), Role: role, Projects: projects})
		if err != nil {
			t.Fatal(err)
		}
		return tc.Secret
	}
	admin, scopedAdmin, viewer := token(api.RoleAdmin), token(api.RoleAdmin, "alpha"), token(api.RoleViewer, "alpha")

	conn := migrated(t)
	insert(t, conn, pa.ID, fixture)
	ready := &readyFlag{}
	mux := http.NewServeMux()
	New(Options{CH: conn, Ready: ready, Auth: svc, PG: pool, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Register(mux)
	mux.HandleFunc("/", httpd.NotFound)
	srv := httptest.NewServer(httpd.Handler(mux, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)
	cl := func(tok string) *client.Client { return client.New(srv.URL, tok, client.Options{}) }

	trends := func(tok, project string) error {
		_, err := cl(tok).Trends(ctx, api.TrendsRequest{Filter: api.Filter{Project: project, FromMs: fFrom, ToMs: fTo},
			Series: []api.TrendSeriesSpec{{Event: "app_open"}}, Measure: api.MeasureCount, Interval: api.IntervalDay})
		return err
	}
	if err := trends(viewer, "alpha"); !client.IsCode(err, api.CodeUnavailable) {
		t.Errorf("not ready: %v", err)
	}
	ready.Store(true)
	if err := trends(viewer, "alpha"); err != nil {
		t.Errorf("viewer alpha: %v", err)
	}
	if err := trends(viewer, "beta"); !client.IsCode(err, api.CodeForbidden) {
		t.Errorf("viewer beta: %v", err)
	}
	if err := trends(viewer, "nope"); !client.IsCode(err, api.CodeNotFound) {
		t.Errorf("unknown project: %v", err)
	}
	if _, err := cl(viewer).EventNames(ctx, api.EventNamesRequest{Project: "beta"}); !client.IsCode(err, api.CodeForbidden) {
		t.Errorf("meta beta: %v", err)
	}
	if _, err := cl(viewer).PropertyKeys(ctx, api.PropertyKeysRequest{Project: "alpha", Kind: "nope"}); !client.IsCode(err, api.CodeInvalidRequest) {
		t.Errorf("bad kind: %v", err)
	}

	sql := api.SQLRequest{SQL: "SELECT count() AS n FROM events"}
	if _, err := cl(viewer).SQL(ctx, sql); !client.IsCode(err, api.CodeForbidden) {
		t.Errorf("viewer sql: %v", err)
	}
	if _, err := cl(scopedAdmin).SQL(ctx, sql); !client.IsCode(err, api.CodeForbidden) {
		t.Errorf("scoped admin sql: %v", err)
	}
	res, err := cl(admin).SQL(ctx, sql)
	if err != nil || len(res.Rows) != 1 || string(res.Rows[0][0]) != `"8"` {
		t.Fatalf("admin sql: %+v %v", res, err)
	}
	if _, err := cl(admin).SQL(ctx, api.SQLRequest{SQL: "DROP TABLE events"}); !client.IsCode(err, api.CodeForbidden) {
		t.Errorf("drop: %v", err)
	}
	if _, err := cl(admin).SQL(ctx, api.SQLRequest{SQL: "SELECT nope"}); !client.IsCode(err, api.CodeQueryFailed) {
		t.Errorf("bad column: %v", err)
	}

	// Audit: one row per admin call (3), hash only.
	rows, err := pool.Query(ctx, `SELECT actor, object_id, details::text FROM audit_log WHERE action = 'query.sql' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var n int
	for rows.Next() {
		var actor, obj, details string
		if err := rows.Scan(&actor, &obj, &details); err != nil {
			t.Fatal(err)
		}
		n++
		if actor != "cli:admin" || len(obj) != 16 || strings.Contains(details, "SELECT") || strings.Contains(details, "DROP") ||
			!strings.Contains(details, "sql_sha256") {
			t.Errorf("audit row: %s %s %s", actor, obj, details)
		}
		if n == 1 && !strings.Contains(details, `"rows": 1`) {
			t.Errorf("first audit row: %s", details)
		}
		if n == 2 && !strings.Contains(details, `"error": "forbidden"`) {
			t.Errorf("second audit row: %s", details)
		}
	}
	if n != 3 {
		t.Errorf("audit rows = %d, want 3", n)
	}
}
