package query

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

func TestHomeSummaryHTTP(t *testing.T) {
	ctx := context.Background()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, auth.Options{})
	if err := svc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	pa, err := svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{
		Slug: "alpha", Name: "Alpha App", ShortPrefix: "ALPHA", Sources: []api.Source{api.SourceApp, api.SourceWeb},
	})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{
		Slug: "beta", Name: "Beta Web", ShortPrefix: "BETA", Sources: []api.Source{api.SourceWeb},
	})
	if err != nil {
		t.Fatal(err)
	}
	tokAll, err := svc.CreateToken(ctx, auth.ServerActor, api.TokenCreate{Kind: api.TokenCLI, Name: "viewer-all", Role: api.RoleViewer})
	if err != nil {
		t.Fatal(err)
	}
	tokScoped, err := svc.CreateToken(ctx, auth.ServerActor, api.TokenCreate{Kind: api.TokenCLI, Name: "viewer-alpha", Role: api.RoleViewer, Projects: []string{"alpha"}})
	if err != nil {
		t.Fatal(err)
	}

	// Fixed "now": 2026-11-28 15:00:00 JST (06:00:00Z).
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	now := time.Date(2026, 11, 28, 15, 0, 0, 0, tokyo)

	conn := migrated(t)
	exc := fmt.Sprintf(`{"event_id":"0123456789abcdef0123456789abcdef","level":"error","release":"com.alpha@2.0.0+10","handled":false}`)
	insertP(t, conn, pa.ID, []pev{
		// Today (2026-11-28 JST): u1 (ios), u2 (android), u_int (ios, internal -> excluded), w1 (web).
		{ts: now.Add(-2 * time.Hour).UTC().Format(time.RFC3339), name: "app_open", user: "u1", platform: "ios", version: "2.0.0", build: "10"},
		{ts: now.Add(-1 * time.Hour).UTC().Format(time.RFC3339), name: "app_open", user: "u2", platform: "android", version: "2.0.0", build: "10"},
		{ts: now.Add(-1 * time.Hour).UTC().Format(time.RFC3339), name: "app_open", user: "u_int", platform: "ios", version: "2.0.0", build: "10"},
		{ts: now.Add(-30 * time.Minute).UTC().Format(time.RFC3339), name: "$exception", user: "u1", platform: "ios", version: "2.0.0", build: "10", props: exc},
		{ts: now.Add(-2 * time.Hour).UTC().Format(time.RFC3339), name: "pageview", user: "w1", platform: "web"},
		// 3 days ago: u3 (ios), u1 (ios) -> WAU ios = {u1, u3} (2), WAU app = {u1, u2, u3} (3).
		{ts: now.Add(-3 * 24 * time.Hour).UTC().Format(time.RFC3339), name: "app_open", user: "u3", platform: "ios", version: "2.0.0", build: "10"},
		{ts: now.Add(-3 * 24 * time.Hour).UTC().Format(time.RFC3339), name: "app_open", user: "u1", platform: "ios", version: "2.0.0", build: "10"},
		// 20 days ago: u4 (android) -> MAU android = {u2, u4} (2), MAU app = {u1, u2, u3, u4} (4).
		{ts: now.Add(-20 * 24 * time.Hour).UTC().Format(time.RFC3339), name: "app_open", user: "u4", platform: "android", version: "1.9.0", build: "9"},
	})
	insertP(t, conn, pb.ID, []pev{
		{ts: now.Add(-1 * time.Hour).UTC().Format(time.RFC3339), name: "pageview", user: "bw1", platform: "web"},
	})
	profiles(t, conn, pa.ID, map[string]string{"u_int": `{"$internal":true}`})
	if err := ch.ReloadAliases(ctx, conn); err != nil {
		t.Fatal(err)
	}

	// Seed Postgres issues for alpha:
	// - 1 new in last 24h
	// - 1 new 3 days ago
	// - 1 old issue regressed 5 hours ago
	if _, err := pool.Exec(ctx, `INSERT INTO issues (project_id, short_number, title, level, status, substatus, first_seen, last_seen, regressed_at)
		VALUES
		($1, 1, 'New 24h', 'error', 'unresolved', NULL, $2, $2, NULL),
		($1, 2, 'New 3d', 'error', 'unresolved', NULL, $3, $3, NULL),
		($1, 3, 'Regressed 5h', 'error', 'unresolved', 'regressed', $4, $5, $5)`,
		pa.ID, now.Add(-2*time.Hour), now.Add(-72*time.Hour), now.Add(-20*24*time.Hour), now.Add(-5*time.Hour)); err != nil {
		t.Fatal(err)
	}

	ready := &readyFlag{}
	ready.Store(true)
	mux := http.NewServeMux()
	New(Options{
		CH: conn, Ready: ready, Auth: svc, PG: pool,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return now },
	}).Register(mux)
	mux.HandleFunc("/", httpd.NotFound)
	srv := httptest.NewServer(httpd.Handler(mux, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)

	clAll := client.New(srv.URL, tokAll.Secret, client.Options{})
	clScoped := client.New(srv.URL, tokScoped.Secret, client.Options{})

	// 1. Explicit projects list: alpha,beta
	resp, err := clAll.HomeSummary(ctx, api.HomeSummaryRequest{Projects: "alpha,beta", TZ: "Asia/Tokyo"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.TZ != "Asia/Tokyo" || len(resp.DaysMs) != homeDays || len(resp.Projects) != 2 {
		t.Fatalf("resp meta: tz=%s days=%d projects=%d", resp.TZ, len(resp.DaysMs), len(resp.Projects))
	}
	ap := resp.Projects[0]
	if ap.Project != "alpha" || len(ap.Sources) != 2 {
		t.Fatalf("alpha: %+v", ap)
	}
	appSrc := ap.Sources[0]
	if appSrc.Source != api.SourceApp || appSrc.DAU != 2 || appSrc.WAU != 3 || appSrc.MAU != 4 || len(appSrc.Daily) != homeDays || appSrc.Daily[homeDays-1] != 2 {
		t.Errorf("alpha app active: %+v", appSrc)
	}
	if len(appSrc.Platforms) != 2 || appSrc.Platforms[0].Platform != "ios" || appSrc.Platforms[0].DAU != 1 || appSrc.Platforms[0].WAU != 2 || appSrc.Platforms[0].MAU != 2 ||
		appSrc.Platforms[1].Platform != "android" || appSrc.Platforms[1].DAU != 1 || appSrc.Platforms[1].WAU != 1 || appSrc.Platforms[1].MAU != 2 {
		t.Errorf("alpha platforms: %+v", appSrc.Platforms)
	}
	webSrc := ap.Sources[1]
	if webSrc.Source != api.SourceWeb || webSrc.DAU != 1 || webSrc.WAU != 1 || webSrc.MAU != 1 {
		t.Errorf("alpha web active: %+v", webSrc)
	}
	if ap.Crash == nil || ap.Crash.New7 != 2 || ap.Crash.New24 != 1 || ap.Crash.Regressed7 != 1 || ap.Crash.Regressed24 != 1 || ap.Crash.LatestVersion != "2.0.0 (10)" || ap.Crash.CrashFreeRate == nil {
		t.Fatalf("alpha crash: %+v", ap.Crash)
	}
	// Version 2.0.0 (10) has 3 non-internal users (u1, u2, u3) and 1 crashed (u1) -> 2/3.
	if want := 2.0 / 3.0; math.Abs(*ap.Crash.CrashFreeRate-want) > 1e-9 {
		t.Errorf("crash free rate = %v, want %v", *ap.Crash.CrashFreeRate, want)
	}

	// Beta is web-only: Crash must be nil.
	bp := resp.Projects[1]
	if bp.Project != "beta" || bp.Crash != nil || len(bp.Sources) != 1 || bp.Sources[0].DAU != 1 {
		t.Errorf("beta: %+v", bp)
	}

	// 2. Scoped token: projects="" only sees alpha; requesting beta -> 403 forbidden.
	scopedResp, err := clScoped.HomeSummary(ctx, api.HomeSummaryRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(scopedResp.Projects) != 1 || scopedResp.Projects[0].Project != "alpha" {
		t.Errorf("scoped empty projects: %+v", scopedResp.Projects)
	}
	if _, err := clScoped.HomeSummary(ctx, api.HomeSummaryRequest{Projects: "alpha,beta"}); !client.IsCode(err, api.CodeForbidden) {
		t.Errorf("scoped forbidden: %v", err)
	}

	// 3. Bad timezone -> 400 invalid_request.
	if _, err := clAll.HomeSummary(ctx, api.HomeSummaryRequest{Projects: "alpha", TZ: "Mars/Base"}); !client.IsCode(err, api.CodeInvalidRequest) {
		t.Errorf("bad tz: %v", err)
	}
}
