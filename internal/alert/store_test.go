package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
)

type pgEnv struct {
	pool  *pgxpool.Pool
	svc   *auth.Service
	store *Store
	srv   *httptest.Server
	proj  []api.Project
}

func setupPG(t *testing.T) *pgEnv {
	t.Helper()
	pool := testutil.PG(t)
	ctx := context.Background()
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, auth.Options{})
	e := &pgEnv{pool: pool, svc: svc, store: NewStore(pool)}
	for _, slug := range []string{"clipapp", "yak"} {
		p, err := svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: slug, Name: strings.ToUpper(slug[:1]) + slug[1:], ShortPrefix: strings.ToUpper(slug)})
		if err != nil {
			t.Fatal(err)
		}
		e.proj = append(e.proj, p)
	}
	if err := svc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	(&API{Store: e.store, Projects: svc, Auth: svc}).Register(mux)
	mux.HandleFunc("/", httpd.NotFound)
	e.srv = httptest.NewServer(httpd.Handler(mux, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *pgEnv) token(t *testing.T, role api.Role, projects ...string) string {
	t.Helper()
	tc, err := e.svc.CreateToken(context.Background(), auth.ServerActor, api.TokenCreate{Kind: api.TokenCLI, Name: string(role), Role: role, Projects: projects})
	if err != nil {
		t.Fatal(err)
	}
	return tc.Secret
}

func (e *pgEnv) do(t *testing.T, tok, method, path string, body any, out any) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func TestMigrationShape(t *testing.T) {
	e := setupPG(t)
	ctx := context.Background()
	_, err := e.pool.Exec(ctx, `INSERT INTO alert_rules (name, trigger, format, webhook_url) VALUES ('x', 'regression', 'json', 'https://x/')`)
	if err == nil {
		t.Error("old trigger regression accepted")
	}
	_, err = e.pool.Exec(ctx, `INSERT INTO alert_rules (name, trigger, format, webhook_url) VALUES ('x', 'new_or_regressed', 'webhook', 'https://x/')`)
	if err == nil {
		t.Error("old channel webhook accepted")
	}
	_, err = e.pool.Exec(ctx, `INSERT INTO alert_rules (name, trigger, webhook_url) VALUES ('x', 'spike', 'https://x/')`)
	if err == nil {
		t.Error("spike without parameters accepted")
	}
	var f string
	if err := e.pool.QueryRow(ctx, `INSERT INTO alert_rules (name, trigger, webhook_url) VALUES ('x', 'new_or_regressed', 'https://x/') RETURNING format`).Scan(&f); err != nil || f != "json" {
		t.Errorf("default format %q %v", f, err)
	}
}

func TestCRUDRolesMaskAudit(t *testing.T) {
	e := setupPG(t)
	admin := e.token(t, api.RoleAdmin)
	member := e.token(t, api.RoleMember)
	scoped := e.token(t, api.RoleAdmin, "yak")
	secret := "https://discord.com/api/webhooks/123/very-secret"

	create := api.AlertRuleCreate{Name: "Discord", Enabled: true, Trigger: api.TriggerNewOrRegressed, WebhookURL: secret, Format: api.WebhookDiscord}
	if c := e.do(t, member, "POST", api.PathAlertRules, create, nil); c != 403 {
		t.Errorf("member create: %d", c)
	}
	var got api.AlertRule
	if c := e.do(t, admin, "POST", api.PathAlertRules, create, &got); c != 201 {
		t.Fatalf("admin create: %d", c)
	}
	if got.WebhookURL != "https://discord.com/…" || got.CooldownMs != 300000 || got.Format != "discord" || got.Projects != nil {
		t.Errorf("created %+v", got)
	}
	bad := create
	bad.WebhookURL = "http://example.com/hook"
	if c := e.do(t, admin, "POST", api.PathAlertRules, bad, nil); c != 400 {
		t.Errorf("http url: %d", c)
	}
	// Project-scoped admin: no global rules, only its own projects.
	if c := e.do(t, scoped, "POST", api.PathAlertRules, create, nil); c != 403 {
		t.Errorf("scoped global create: %d", c)
	}
	sc := create
	sc.Projects, sc.Name, sc.WebhookURL = []string{"yak"}, "Yak only", "http://127.0.0.1:9/x"
	var yanRule api.AlertRule
	if c := e.do(t, scoped, "POST", api.PathAlertRules, sc, &yanRule); c != 201 || len(yanRule.Projects) != 1 || yanRule.Projects[0] != "yak" {
		t.Fatalf("scoped create: %d %+v", c, yanRule)
	}
	sc.Projects = []string{"clipapp"}
	if c := e.do(t, scoped, "POST", api.PathAlertRules, sc, nil); c != 403 {
		t.Errorf("scoped create outside scope: %d", c)
	}

	var list api.AlertRuleListResponse
	if c := e.do(t, admin, "GET", api.PathAlertRules, nil, &list); c != 200 || len(list.Rules) != 2 {
		t.Fatalf("list: %d %d", c, len(list.Rules))
	}
	for _, r := range list.Rules {
		if strings.Contains(r.WebhookURL, "secret") || strings.Contains(r.WebhookURL, "/x") {
			t.Errorf("list leaks the url: %q", r.WebhookURL)
		}
	}
	if c := e.do(t, scoped, "GET", api.PathAlertRules, nil, &list); c != 200 || len(list.Rules) != 1 || list.Rules[0].ID != yanRule.ID {
		t.Errorf("scoped list: %d %+v", c, list.Rules)
	}
	if c := e.do(t, member, "GET", api.PathAlertRules, nil, nil); c != 403 {
		t.Errorf("member list: %d", c)
	}

	path := "/v1/alert-rules/" + strconv.FormatInt(got.ID, 10)
	off, cd := false, int64(600000)
	if c := e.do(t, admin, "PATCH", path, api.AlertRulePatch{Enabled: &off, CooldownMs: &cd}, &got); c != 200 || got.Enabled || got.CooldownMs != 600000 || got.Name != "Discord" {
		t.Errorf("patch: %d %+v", c, got)
	}
	r, _ := e.store.Rule(context.Background(), got.ID)
	if r.WebhookURL != secret {
		t.Error("patch lost the webhook url")
	}
	bt := api.TriggerSpike
	if c := e.do(t, admin, "PATCH", path, api.AlertRulePatch{Trigger: &bt}, nil); c != 400 {
		t.Errorf("patch to spike without params: %d", c)
	}
	if c := e.do(t, scoped, "PATCH", path, api.AlertRulePatch{Enabled: &off}, nil); c != 404 {
		t.Errorf("scoped patch of a global rule: %d", c)
	}
	if c := e.do(t, scoped, "DELETE", path, nil, nil); c != 404 {
		t.Errorf("scoped delete of a global rule: %d", c)
	}
	if c := e.do(t, admin, "DELETE", path, nil, nil); c != 204 {
		t.Errorf("delete: %d", c)
	}
	if c := e.do(t, admin, "DELETE", path, nil, nil); c != 404 {
		t.Errorf("delete again: %d", c)
	}

	var n int
	var leaked bool
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*), bool_or(details::text LIKE '%secret%') FROM audit_log WHERE object_type = 'alert_rule'`).Scan(&n, &leaked); err != nil || n != 4 || leaked {
		t.Errorf("audit rows %d leaked %v err %v", n, leaked, err)
	}
}

func insertIssue(t *testing.T, pool *pgxpool.Pool, projectID, num int64, level string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `INSERT INTO issues (project_id, short_number, title, level, first_seen, last_seen, event_count)
		VALUES ($1, $2, 'Boom', $3, now(), now(), 1) RETURNING id`, projectID, num, level).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Cooldown lives in alert_firings: a new Store (a restarted process) still
// suppresses; new and regressed are counted separately.
func TestClaimCooldownSurvivesRestart(t *testing.T) {
	e := setupPG(t)
	ctx := context.Background()
	issue := insertIssue(t, e.pool, e.proj[0].ID, 1, "error")
	r, err := e.store.Create(ctx, Rule{Name: "r", Enabled: true, Trigger: api.TriggerNewOrRegressed, WebhookURL: "https://x/", Format: "json", Cooldown: 5 * time.Minute}, auth.ServerActor)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	f := Firing{RuleID: r.ID, ProjectID: e.proj[0].ID, IssueID: issue, Kind: KindNewIssue, EventID: "0123456789abcdef0123456789abcdef", Cooldown: r.Cooldown, At: at}
	id, ok, err := e.store.Claim(ctx, f)
	if err != nil || !ok {
		t.Fatalf("first claim %v %v", ok, err)
	}
	if err := e.store.Finish(ctx, id, Result{Status: "sent", Attempts: 1, HTTPStatus: 204}); err != nil {
		t.Fatal(err)
	}
	restarted := NewStore(e.pool)
	f.At = at.Add(4 * time.Minute)
	if _, ok, _ := restarted.Claim(ctx, f); ok {
		t.Error("claim inside cooldown after restart")
	}
	g := f
	g.Kind = KindRegressed
	if _, ok, _ := restarted.Claim(ctx, g); !ok {
		t.Error("regressed suppressed by new_issue's cooldown")
	}
	f.At = at.Add(6 * time.Minute)
	if _, ok, _ := restarted.Claim(ctx, f); !ok {
		t.Error("claim after cooldown refused")
	}
	got, _ := restarted.Rule(ctx, r.ID)
	if got.LastFiredAt.IsZero() {
		t.Error("last_fired not derived from sent firings")
	}
	var status string
	var hs int
	if err := e.pool.QueryRow(ctx, `SELECT status, http_status FROM alert_firings WHERE id = $1`, id).Scan(&status, &hs); err != nil || status != "sent" || hs != 204 {
		t.Errorf("firing row %s %d %v", status, hs, err)
	}
}

// End to end against a local receiver: dispatcher on the real Store,
// enrichment from projects / crash_events, and the spike scan.
func TestDispatchAndSpikeWithPG(t *testing.T) {
	e := setupPG(t)
	ctx := context.Background()
	var hits atomic.Int32
	bodies := make(chan []byte, 10)
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- b
		hits.Add(1)
	}))
	defer recv.Close()
	p := e.proj[0]
	issue := insertIssue(t, e.pool, p.ID, 7, "error")
	now := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := pg.EnsureCrashEventPartitions(ctx, e.pool, now.Add(-time.Hour), now); err != nil {
		t.Fatal(err)
	}
	payload := `{"exception":{"values":[{"type":"StateError","stacktrace":{"frames":[{"function":"main","in_app":true,"filename":"lib/main.dart","lineno":3}]}}]}}`
	for i := range 4 {
		_, err := e.pool.Exec(ctx, `INSERT INTO crash_events (project_id, event_id, ts, issue_id, release, environment, platform, level, os, os_version, sdk_name, payload)
			VALUES ($1, gen_random_uuid(), $2, $3, 'app@2.0.0+5', 'production', 'other', 'error', 'Android', '15', 'sentry.dart.flutter', $4)`,
			p.ID, now.Add(-time.Duration(i)*time.Second), issue, payload)
		if err != nil {
			t.Fatal(err)
		}
	}
	spike, err := e.store.Create(ctx, Rule{Name: "spike", Enabled: true, Trigger: api.TriggerSpike, WebhookURL: recv.URL, Format: "json",
		SpikeThreshold: 3, SpikeWindow: time.Minute, Cooldown: time.Hour, Environments: []string{"production"}}, auth.ServerActor)
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := e.store.Create(ctx, Rule{Name: "spike5", Enabled: true, Trigger: api.TriggerSpike, WebhookURL: recv.URL, Format: "json",
		SpikeThreshold: 5, SpikeWindow: time.Minute, Cooldown: time.Hour}, auth.ServerActor)
	if err != nil {
		t.Fatal(err)
	}
	_ = quiet
	d := New(Options{Backend: e.store})
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = d.Run(rctx); close(done) }()
	defer func() { cancel(); <-done }()

	n, err := ScanSpikes(ctx, e.store, d, now.Add(time.Second))
	if err != nil || n != 1 {
		t.Fatalf("scan: %d %v", n, err)
	}
	var pl JSONPayload
	var rawBody []byte
	select {
	case b := <-bodies:
		rawBody = b
		if err := json.Unmarshal(b, &pl); err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no spike webhook")
	}
	if pl.Type != KindSpike || pl.Spike == nil || pl.Spike.Count != 4 || pl.Issue.ShortID != "CLIPAPP-7" || pl.Project.Name != "Clipapp" ||
		pl.Event.OS != "Android 15" || pl.Event.TopFrame == "" || pl.Rule.ID != spike.ID {
		t.Errorf("spike payload %+v", pl)
	}
	for _, forbid := range []string{"hachi://", "http://", "https://", `"deep_link"`} {
		if strings.Contains(string(rawBody), forbid) {
			t.Errorf("spike payload must not contain %q: %s", forbid, rawBody)
		}
	}
	// Second scan: same hit, cooldown suppresses.
	if _, err := ScanSpikes(ctx, e.store, d, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "suppressed", func() bool { return d.Stats().Suppressed == 1 })
	if hits.Load() != 1 {
		t.Errorf("hits %d", hits.Load())
	}
}
