package crashapi_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/crashapi"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

var now = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

type env struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	svc   *auth.Service
	dir   string
	store *debugfiles.Store
	att   *attachments.Store
	srv   *httptest.Server
	demo  api.Project
	other api.Project
	// tokens
	member, viewer, otherViewer string
	memberID                    int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := t.Context()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.EnsureCrashEventPartitions(ctx, pool, now.AddDate(0, -2, 0), now.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, auth.Options{})
	e := &env{t: t, ctx: ctx, pool: pool, svc: svc, dir: t.TempDir()}
	e.demo = e.project("demo", "DEMO")
	e.other = e.project("other", "OTHER")
	var c api.TokenCreated
	c, e.member = e.token(api.RoleMember, nil)
	e.memberID = c.Token.ID
	_, e.viewer = e.token(api.RoleViewer, nil)
	_, e.otherViewer = e.token(api.RoleMember, []string{"other"})
	e.store = debugfiles.New(e.dir, pool)
	sym := symbolicate.New(e.store, symbolicate.Options{})
	t.Cleanup(sym.Close)
	e.att = attachments.New(e.dir, pool, attachments.Options{})
	h := crashapi.New(crashapi.Options{DB: pool, Auth: svc, Symbolicator: sym, Attachments: e.att,
		Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }})
	mux := http.NewServeMux()
	h.Register(mux)
	mux.HandleFunc("/", httpd.NotFound)
	e.srv = httptest.NewServer(httpd.Handler(mux, slog.New(slog.DiscardHandler)))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) project(slug, prefix string) api.Project {
	p, err := e.svc.CreateProject(e.ctx, auth.ServerActor, api.ProjectCreate{Slug: slug, ShortPrefix: prefix, Name: slug})
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) token(role api.Role, projects []string) (api.TokenCreated, string) {
	c, err := e.svc.CreateToken(e.ctx, auth.ServerActor, api.TokenCreate{Kind: api.TokenCLI, Name: string(role), Role: role, Projects: projects})
	if err != nil {
		e.t.Fatal(err)
	}
	return c, c.Secret
}

func (e *env) client(tok string) *client.Client { return client.New(e.srv.URL, tok, client.Options{}) }

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%v\n%s", err, sql)
	}
}

type seed struct {
	num                       int64
	title, culprit, level     string
	status                    string
	regressed                 bool
	first, last               time.Time
	count, users              int64
	firstRelease, lastRelease string
}

func (e *env) issue(p api.Project, s seed) int64 {
	e.t.Helper()
	if s.level == "" {
		s.level = "error"
	}
	if s.status == "" {
		s.status = "unresolved"
	}
	if s.first.IsZero() {
		s.first = now.Add(-48 * time.Hour)
	}
	if s.last.IsZero() {
		s.last = now.Add(-time.Hour)
	}
	var sub *string
	if s.regressed {
		r := "regressed"
		sub = &r
	}
	var id int64
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO issues (project_id, short_number, title, culprit, level, status, substatus,
		first_seen, last_seen, event_count, user_count, first_release, last_release)
		VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,NULLIF($12,''),NULLIF($13,'')) RETURNING id`,
		p.ID, s.num, s.title, s.culprit, s.level, s.status, sub, s.first, s.last, s.count, s.users, s.firstRelease, s.lastRelease).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO issue_fingerprints (project_id, fingerprint, issue_id, source) VALUES ($1, $2, $3, 'computed')`, p.ID, "fp-"+s.title, id)
	e.exec(`INSERT INTO issue_history (issue_id, kind, to_status) VALUES ($1, 'created', 'unresolved')`, id)
	return id
}

func (e *env) event(p api.Project, issueID int64, eventID string, ts time.Time, release, environ, sym string, payload []byte) {
	e.t.Helper()
	e.exec(`INSERT INTO crash_events (project_id, event_id, ts, issue_id, release, environment, level, platform, distinct_id, session_id, symbolication, payload)
		VALUES ($1, $2::uuid, $3, NULLIF($4, 0), NULLIF($5,''), NULLIF($6,''), 'error', 'other', 'user-1', 'sess-1', NULLIF($7,''), $8::jsonb)`,
		p.ID, eventID, ts, issueID, release, environ, sym, string(payload))
}

func shortIDs(is []api.Issue) []string {
	var out []string
	for _, i := range is {
		out = append(out, i.ShortID)
	}
	return out
}

func wantCode(t *testing.T, what string, err error, code api.ErrorCode) {
	t.Helper()
	if !client.IsCode(err, code) {
		t.Errorf("%s: err %v, want %s", what, err, code)
	}
}

func TestIssueList(t *testing.T) {
	e := newEnv(t)
	h := func(n int) time.Time { return now.Add(-time.Duration(n) * time.Hour) }
	i1 := e.issue(e.demo, seed{num: 1, title: "StateError: encoder closed", culprit: "video in Encoder.close", count: 5, users: 2, last: h(1), level: "fatal"})
	e.issue(e.demo, seed{num: 2, title: "TypeError: null", count: 9, users: 1, last: h(2), regressed: true})
	e.issue(e.demo, seed{num: 3, title: "Timeout 50%_x", count: 5, users: 7, last: h(3), level: "warning"})
	e.issue(e.demo, seed{num: 4, title: "Resolved one", count: 1, last: h(4), status: "resolved"})
	e.issue(e.demo, seed{num: 5, title: "Ignored one", count: 2, last: h(5), status: "ignored"})
	e.issue(e.demo, seed{num: 6, title: "Old", count: 5, last: h(100), first: h(200)})
	e.issue(e.other, seed{num: 1, title: "Other project", count: 100, last: h(1)})
	e.event(e.demo, i1, "fc6d8c0c43fc4630ad850ee518f1b9d0", h(1), "app@1.5.1+27", "production", "", []byte(`{"exception":{"values":[{"type":"StateError","value":"x"}]}}`))

	c := e.client(e.viewer)
	list := func(req api.IssueListRequest) []string {
		t.Helper()
		if req.Project == "" {
			req.Project = "demo"
		}
		r, err := c.Issues(e.ctx, req)
		if err != nil {
			t.Fatalf("%+v: %v", req, err)
		}
		return shortIDs(r.Issues)
	}
	cases := []struct {
		name string
		req  api.IssueListRequest
		want []string
	}{
		{"default unresolved incl regressed", api.IssueListRequest{}, []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-6"}},
		{"regressed", api.IssueListRequest{Status: "regressed"}, []string{"DEMO-2"}},
		{"resolved", api.IssueListRequest{Status: "resolved"}, []string{"DEMO-4"}},
		{"ignored", api.IssueListRequest{Status: "ignored"}, []string{"DEMO-5"}},
		{"all", api.IssueListRequest{Status: "all"}, []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4", "DEMO-5", "DEMO-6"}},
		{"level error+", api.IssueListRequest{Level: api.LevelError}, []string{"DEMO-1", "DEMO-2", "DEMO-6"}},
		{"level fatal", api.IssueListRequest{Level: api.LevelFatal}, []string{"DEMO-1"}},
		{"query title", api.IssueListRequest{Query: "typeerror"}, []string{"DEMO-2"}},
		{"query culprit", api.IssueListRequest{Query: "Encoder.close"}, []string{"DEMO-1"}},
		{"query short id", api.IssueListRequest{Query: "demo-3", Status: "all"}, []string{"DEMO-3"}},
		{"query like chars", api.IssueListRequest{Query: "50%_"}, []string{"DEMO-3"}},
		{"env", api.IssueListRequest{Environment: "production"}, []string{"DEMO-1"}},
		{"release", api.IssueListRequest{Release: "app@1.5.1+27"}, []string{"DEMO-1"}},
		{"release none", api.IssueListRequest{Release: "app@9"}, nil},
		{"last seen range", api.IssueListRequest{FromMs: h(50).UnixMilli(), ToMs: h(2).UnixMilli() + 1}, []string{"DEMO-2", "DEMO-3"}},
		{"sort count", api.IssueListRequest{Sort: api.SortCount}, []string{"DEMO-2", "DEMO-6", "DEMO-3", "DEMO-1"}},
		{"sort users", api.IssueListRequest{Sort: api.SortUserCount}, []string{"DEMO-3", "DEMO-1", "DEMO-2", "DEMO-6"}},
		{"sort first_seen", api.IssueListRequest{Sort: api.SortFirstSeen}, []string{"DEMO-3", "DEMO-2", "DEMO-1", "DEMO-6"}},
	}
	for _, cs := range cases {
		if got := list(cs.req); !slices.Equal(got, cs.want) {
			t.Errorf("%s: %v, want %v", cs.name, got, cs.want)
		}
	}
	// Paging over ties (counts 5,5,5) neither repeats nor skips.
	for _, sort := range []api.IssueSort{api.SortCount, api.SortLastSeen, api.SortUserCount, api.SortFirstSeen} {
		full := list(api.IssueListRequest{Status: "all", Sort: sort})
		var paged []string
		cursor := ""
		for range 10 {
			r, err := c.Issues(e.ctx, api.IssueListRequest{Project: "demo", Status: "all", Sort: sort, Limit: 2, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			paged = append(paged, shortIDs(r.Issues)...)
			if cursor = r.NextCursor; cursor == "" {
				break
			}
		}
		if !slices.Equal(paged, full) {
			t.Errorf("paging by %s: %v, want %v", sort, paged, full)
		}
	}
	// Without project: every project the token sees.
	r, _ := c.Issues(e.ctx, api.IssueListRequest{Status: "all"})
	if len(r.Issues) != 7 {
		t.Errorf("all projects: %v", shortIDs(r.Issues))
	}
	o := e.client(e.otherViewer)
	r, _ = o.Issues(e.ctx, api.IssueListRequest{Status: "all"})
	if got := shortIDs(r.Issues); !slices.Equal(got, []string{"OTHER-1"}) {
		t.Errorf("scoped token: %v", got)
	}
	_, err := o.Issues(e.ctx, api.IssueListRequest{Project: "demo"})
	wantCode(t, "scoped token, other project", err, api.CodeForbidden)
	for _, bad := range []api.IssueListRequest{{Status: "closed"}, {Sort: "x"}, {Level: "critical"}, {Cursor: "nope"}, {Limit: 5000}} {
		_, err := c.Issues(e.ctx, bad)
		wantCode(t, "bad request", err, api.CodeInvalidRequest)
	}
}

func TestIssueListPlatformAndUnhandled(t *testing.T) {
	e := newEnv(t)
	h := func(n int) time.Time { return now.Add(-time.Duration(n) * time.Hour) }
	i1 := e.issue(e.demo, seed{num: 1, title: "Flutter iOS unhandled", last: h(1)})
	i2 := e.issue(e.demo, seed{num: 2, title: "Flutter Android handled", last: h(2)})
	i3 := e.issue(e.demo, seed{num: 3, title: "Cocoa macOS unhandled", last: h(3)})
	i4 := e.issue(e.demo, seed{num: 4, title: "Direct iOS platform no events", last: h(4)})
	e.exec(`UPDATE issues SET platform = 'dart' WHERE id IN ($1, $2)`, i1, i2)
	e.exec(`UPDATE issues SET platform = 'cocoa' WHERE id = $1`, i3)
	e.exec(`UPDATE issues SET platform = 'ios' WHERE id = $1`, i4)

	insertEv := func(issueID int64, eventID, platform, osName string, payload string) {
		e.exec(`INSERT INTO crash_events (project_id, event_id, ts, issue_id, environment, level, platform, os, distinct_id, payload)
			VALUES ($1, $2::uuid, $3, $4, 'production', 'error', $5, NULLIF($6,''), 'u-1', $7::jsonb)`,
			e.demo.ID, eventID, h(1), issueID, platform, osName, payload)
	}
	insertEv(i1, "11111111111111111111111111111111", "dart", "iOS",
		`{"exception":{"values":[{"type":"StateError","value":"boom","mechanism":{"type":"onError","handled":false}}]}}`)
	insertEv(i2, "22222222222222222222222222222222", "dart", "Android",
		`{"exception":{"values":[{"type":"FormatException","value":"caught","mechanism":{"type":"generic","handled":true}}]}}`)
	insertEv(i3, "33333333333333333333333333333333", "cocoa", "Mac OS X",
		`{"exception":[{"type":"NSException","value":"crash","mechanism":{"type":"mach","handled":false}}]}`)

	c := e.client(e.viewer)
	list := func(req api.IssueListRequest) []string {
		t.Helper()
		req.Project = "demo"
		r, err := c.Issues(e.ctx, req)
		if err != nil {
			t.Fatalf("%+v: %v", req, err)
		}
		return shortIDs(r.Issues)
	}
	cases := []struct {
		name string
		req  api.IssueListRequest
		want []string
	}{
		{"platform ios matches os iOS and issues.platform ios", api.IssueListRequest{Platform: "ios"}, []string{"DEMO-1", "DEMO-4"}},
		{"platform android matches os Android", api.IssueListRequest{Platform: "android"}, []string{"DEMO-2"}},
		{"platform macos matches Mac OS X not ios", api.IssueListRequest{Platform: "macos"}, []string{"DEMO-3"}},
		{"platform cocoa matches exact Sentry platform", api.IssueListRequest{Platform: "cocoa"}, []string{"DEMO-3"}},
		{"platform dart matches both Flutter issues", api.IssueListRequest{Platform: "dart"}, []string{"DEMO-1", "DEMO-2"}},
		{"unhandled_only matches handled=false in values and array form", api.IssueListRequest{UnhandledOnly: true}, []string{"DEMO-1", "DEMO-3"}},
		{"ios + unhandled_only", api.IssueListRequest{Platform: "ios", UnhandledOnly: true}, []string{"DEMO-1"}},
		{"android + unhandled_only none", api.IssueListRequest{Platform: "android", UnhandledOnly: true}, nil},
	}
	for _, cs := range cases {
		if got := list(cs.req); !slices.Equal(got, cs.want) {
			t.Errorf("%s: got %v, want %v", cs.name, got, cs.want)
		}
	}
}

func TestIssueRefAndDetail(t *testing.T) {
	e := newEnv(t)
	id := e.issue(e.demo, seed{num: 26, title: "StateError: closed", count: 3, users: 1})
	e.issue(e.other, seed{num: 26, title: "other 26"})
	e.event(e.demo, id, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1", now.Add(-3*time.Hour), "app@1.0+1", "production", "", []byte(`{"exception":{"values":[{"type":"StateError","value":"closed"}]}}`))
	e.event(e.demo, id, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa2", now.Add(-time.Hour), "app@1.0+2", "production", "", []byte(`{"message":"newest"}`))
	c := e.client(e.viewer)
	for _, ref := range []string{"DEMO-26", "demo-26", "Demo-26"} {
		is, err := c.Issue(e.ctx, ref)
		if err != nil || is.ID != id || is.ShortID != "DEMO-26" {
			t.Fatalf("%s: %+v %v", ref, is, err)
		}
	}
	is, err := c.Issue(e.ctx, "x-y")
	wantCode(t, "garbage ref", err, api.CodeNotFound)
	is, err = c.Issue(e.ctx, itoa(id))
	if err != nil || is.ShortID != "DEMO-26" {
		t.Fatalf("numeric: %+v %v", is, err)
	}
	if is.FingerprintCount != 1 || is.LatestEvent == nil || is.LatestEvent.EventID != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa2" ||
		is.LatestEvent.Title != "newest" || len(is.History) != 1 || is.History[0].Kind != "created" {
		t.Errorf("detail: %+v latest %+v history %+v", is, is.LatestEvent, is.History)
	}
	_, err = c.Issue(e.ctx, "DEMO-99")
	wantCode(t, "missing short id", err, api.CodeNotFound)
	_, err = c.Issue(e.ctx, "NOPE-1")
	wantCode(t, "unknown prefix", err, api.CodeNotFound)
	// A token of another project: 404, the issue's existence does not leak.
	o := e.client(e.otherViewer)
	_, err = o.Issue(e.ctx, "DEMO-26")
	wantCode(t, "cross project short id", err, api.CodeNotFound)
	_, err = o.Issue(e.ctx, itoa(id))
	wantCode(t, "cross project id", err, api.CodeNotFound)
	_, err = o.UpdateIssue(e.ctx, "DEMO-26", api.IssuePatch{Status: api.StatusResolved})
	wantCode(t, "cross project patch", err, api.CodeNotFound)
	if is, err := o.Issue(e.ctx, "other-26"); err != nil || is.Title != "other 26" {
		t.Errorf("own project: %+v %v", is, err)
	}
	// Events of the issue, newest first, paged.
	r, err := c.IssueEvents(e.ctx, "DEMO-26", api.IssueEventsRequest{Limit: 1})
	if err != nil || len(r.Events) != 1 || r.NextCursor == "" || r.Events[0].UserID != "user-1" {
		t.Fatalf("events page 1: %+v %v", r, err)
	}
	r2, err := c.IssueEvents(e.ctx, "DEMO-26", api.IssueEventsRequest{Limit: 1, Cursor: r.NextCursor})
	if err != nil || len(r2.Events) != 1 || r2.Events[0].EventID != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1" || r2.NextCursor != "" ||
		r2.Events[0].Title != "StateError: closed" {
		t.Fatalf("events page 2: %+v %v", r2, err)
	}
	if r3, _ := c.IssueEvents(e.ctx, "DEMO-26", api.IssueEventsRequest{Release: "app@1.0+1"}); len(r3.Events) != 1 {
		t.Errorf("release filter: %+v", r3)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type stateRow struct {
	status, substatus, rel   string
	next                     bool
	resolvedAt, ignoreUntil  *time.Time
	ignoreLimit, ignoreCount int64
	resolvedBy               *int64
}

func (e *env) state(id int64) stateRow {
	e.t.Helper()
	var s stateRow
	if err := e.pool.QueryRow(e.ctx, `SELECT status, COALESCE(substatus,''), COALESCE(resolved_in_release,''), resolved_in_next_release,
		resolved_at, ignore_until, COALESCE(ignore_count_limit,0), ignore_count, resolved_by FROM issues WHERE id = $1`, id).
		Scan(&s.status, &s.substatus, &s.rel, &s.next, &s.resolvedAt, &s.ignoreUntil, &s.ignoreLimit, &s.ignoreCount, &s.resolvedBy); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestPatchActions(t *testing.T) {
	e := newEnv(t)
	id := e.issue(e.demo, seed{num: 1, title: "boom", regressed: true, lastRelease: "com.x@1.5.1+27"})
	for _, v := range []string{"com.x@1.5.0+24", "com.x@1.5.1+27", "com.x@1.5.2+29", "other.pkg@9.0.0+1"} {
		e.exec(`INSERT INTO releases (project_id, version) VALUES ($1, $2)`, e.demo.ID, v)
	}
	m := e.client(e.member)
	// viewer cannot change status.
	_, err := e.client(e.viewer).UpdateIssue(e.ctx, "DEMO-1", api.IssuePatch{Status: api.StatusResolved})
	wantCode(t, "viewer patch", err, api.CodeForbidden)

	steps := []struct {
		name  string
		patch api.IssuePatch
		api   api.IssueStatus
		check func(s stateRow) bool
	}{
		{"resolve", api.IssuePatch{Status: api.StatusResolved}, api.StatusResolved,
			func(s stateRow) bool {
				return s.status == "resolved" && s.substatus == "" && s.rel == "" && !s.next && s.resolvedAt != nil && s.resolvedBy != nil && *s.resolvedBy == e.memberID
			}},
		{"in release (sentry alias)", api.IssuePatch{Status: api.StatusResolved, StatusDetails: &api.StatusDetails{InRelease: "com.x@1.5.2+29"}}, api.StatusResolved,
			func(s stateRow) bool { return s.status == "resolved" && s.rel == "com.x@1.5.2+29" && !s.next }},
		{"in next release (crashlite alias)", api.IssuePatch{InNextReleaseCamel: true}, api.StatusResolved,
			func(s stateRow) bool { return s.status == "resolved" && s.rel == "com.x@1.5.2+29" && s.next }},
		{"ignore", api.IssuePatch{Status: api.StatusIgnored, IgnoreUntilMs: now.Add(24 * time.Hour).UnixMilli(), IgnoreCount: 10}, api.StatusIgnored,
			func(s stateRow) bool {
				return s.status == "ignored" && s.rel == "" && !s.next && s.ignoreLimit == 10 && s.ignoreCount == 0 && s.ignoreUntil != nil && s.ignoreUntil.Equal(now.Add(24*time.Hour))
			}},
		{"unresolve (open)", api.IssuePatch{Status: "open"}, api.StatusUnresolved,
			func(s stateRow) bool {
				return s.status == "unresolved" && s.ignoreUntil == nil && s.ignoreLimit == 0 && s.resolvedAt != nil
			}},
	}
	prev := api.StatusRegressed
	for i, st := range steps {
		is, err := m.UpdateIssue(e.ctx, "demo-1", st.patch)
		if err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if is.Status != st.api {
			t.Errorf("%s: status %s", st.name, is.Status)
		}
		if s := e.state(id); !st.check(s) {
			t.Errorf("%s: row %+v", st.name, s)
		}
		var kind, from, to, actor, dfrom, dto string
		var actorID *int64
		if err := e.pool.QueryRow(e.ctx, `SELECT kind, from_status, to_status, details->>'actor', details->>'from', details->>'to', actor_token_id
			FROM issue_history WHERE issue_id = $1 ORDER BY id DESC LIMIT 1`, id).Scan(&kind, &from, &to, &actor, &dfrom, &dto, &actorID); err != nil {
			t.Fatal(err)
		}
		if kind != "status_changed" || dfrom != string(prev) || dto != string(st.api) || actor != "cli:member" || actorID == nil || *actorID != e.memberID {
			t.Errorf("%s: history %s %s→%s (%s→%s) by %s", st.name, kind, from, to, dfrom, dto, actor)
		}
		var audits int
		_ = e.pool.QueryRow(e.ctx, `SELECT count(*) FROM audit_log WHERE action = 'issue.status_changed' AND object_id = 'DEMO-1'`).Scan(&audits)
		if audits != i+1 {
			t.Errorf("%s: audit rows %d", st.name, audits)
		}
		prev = st.api
	}
	is, err := e.client(e.viewer).Issue(e.ctx, "DEMO-1")
	if err != nil || len(is.History) != 6 || is.History[5].Actor != "cli:member" || is.History[2].Details == nil {
		t.Errorf("history in detail: %+v %v", is.History, err)
	}
	for _, bad := range []api.IssuePatch{
		{Status: api.StatusResolved, ResolvedInRelease: "a", InNextRelease: true},
		{Status: api.StatusRegressed},
		{Status: api.StatusUnresolved, IgnoreCount: 2},
		{},
	} {
		_, err := m.UpdateIssue(e.ctx, "DEMO-1", bad)
		wantCode(t, "bad patch", err, api.CodeInvalidRequest)
	}
	_, err = m.UpdateIssue(e.ctx, "DEMO-404", api.IssuePatch{Status: api.StatusResolved})
	wantCode(t, "missing issue", err, api.CodeNotFound)
}

const e2eDebugID = "bd2d69fa-9445-5b64-cf77-969c7f60f110"

func e2eTestdata(name string) string {
	return filepath.Join("..", "symbolicate", "testdata", "e2e", name)
}
