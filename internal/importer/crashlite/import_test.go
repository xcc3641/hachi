package crashlite

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

const (
	clipappUUID = "071a55d7-1bbb-425b-92b1-e128e53da411"
	// A known plaintext upload token (crashlite's tindra_ form); the fixture
	// only stores its hash, like the real dump.
	knownToken   = "tindra_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	expiredToken = "tindra_fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func setup(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("testdata/legacy.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // releases the conn when a Fatal skips Commit
	if _, err := tx.Exec(ctx, string(b)); err != nil {
		t.Fatalf("legacy fixture: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO legacy_crashlite.api_tokens (id, project_id, name, token_hash, writable, created_at, expires_at) VALUES
		 ('a0000000-0000-4000-8000-000000000010', $3, 'ci upload (known)', $1, true, now() - interval '1 day', '2027-11-21 10:05+00'),
		 ('a0000000-0000-4000-8000-000000000011', $3, 'ci upload (expired)', $2, true, now() - interval '100 days', now() - interval '1 day')`,
		auth.HashToken(knownToken), auth.HashToken(expiredToken), clipappUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO legacy_crashlite.crashlite_upload_tokens VALUES
		 ('a0000000-0000-4000-8000-000000000010'), ('a0000000-0000-4000-8000-000000000011')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return ctx, pool
}

func one[T any](t *testing.T, pool *pgxpool.Pool, sql string, args ...any) T {
	t.Helper()
	var v T
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func TestImportTwiceAndVerify(t *testing.T) {
	ctx, pool := setup(t)
	// analytics went first: hachi already has "clipapp" under its own UUID and prefix.
	if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ('COCO');
		INSERT INTO projects (slug, short_prefix, name) VALUES ('clipapp', 'COCO', 'ClipApp');
		INSERT INTO ingest_keys (key, project_id, kind) SELECT 'hk_pub_' || repeat('0', 32), id, 'analytics' FROM projects`); err != nil {
		t.Fatal(err)
	}
	preID := one[int64](t, pool, `SELECT id FROM projects WHERE slug = 'clipapp'`)

	rep, err := Import(ctx, pool, Options{Events: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Written() == 0 || rep.Events.Inserted != 4 || rep.Events.Bad != 0 {
		t.Fatalf("first run: %+v", rep)
	}

	// adopted, not duplicated
	if id := one[int64](t, pool, `SELECT id FROM projects WHERE sentry_project = $1`, clipappUUID); id != preID {
		t.Fatalf("clipapp adopted as %d, want existing %d", id, preID)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM ingest_keys WHERE kind = 'analytics'`); n != 2 {
		t.Fatalf("analytics keys = %d, want existing one + one for yak", n)
	}
	// short IDs keep their gaps; counters carry last_number, not max(short_number)
	ids := one[string](t, pool, `SELECT string_agg(p.short_prefix || '-' || i.short_number, ',' ORDER BY p.slug, i.short_number)
		FROM issues i JOIN projects p ON p.id = i.project_id`)
	if ids != "CLIPAPP-2,CLIPAPP-7,CLIPAPP-12,CLIPAPP-42,YAK-3" {
		t.Fatalf("short ids %s", ids)
	}
	if n := one[int64](t, pool, `SELECT last_number FROM issue_counters c JOIN projects p ON p.id = c.project_id WHERE p.slug = 'yak'`); n != 4 {
		t.Fatalf("yak counter %d", n)
	}
	for _, p := range []string{"CLIPAPP", "YAK", "CRASHDEMO", "COCO"} {
		if one[int64](t, pool, `SELECT count(*) FROM short_prefixes WHERE prefix = $1`, p) != 1 {
			t.Fatalf("prefix %s missing", p)
		}
	}
	// status mapping + resolve-in-release fields
	type st struct {
		s, sub, rir string
		next        bool
	}
	for n, want := range map[int64]st{
		2: {"unresolved", "", "", false}, 7: {"resolved", "", "com.acme.tide@1.5.0+27", true},
		12: {"resolved", "", "com.acme.tide@1.5.0+27", false}, 42: {"unresolved", "regressed", "", false},
	} {
		var got st
		if err := pool.QueryRow(ctx, `SELECT status, COALESCE(substatus, ''), COALESCE(resolved_in_release, ''), resolved_in_next_release
			FROM issues WHERE project_id = $1 AND short_number = $2`, preID, n).Scan(&got.s, &got.sub, &got.rir, &got.next); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("CLIPAPP-%d: %+v want %+v", n, got, want)
		}
	}
	if lim := one[*int64](t, pool, `SELECT ignore_count_limit FROM issues WHERE legacy_id = 'b0000000-0000-4000-8000-000000000004'`); lim != nil {
		t.Fatalf("ignore_count_limit 0 must become NULL, got %d", *lim)
	}
	// platform prefers normalized event OS, falling back to event platform when OS is absent
	if plat := one[string](t, pool, `SELECT COALESCE(platform, '') FROM issues WHERE legacy_id = 'b0000000-0000-4000-8000-000000000001'`); plat != "ios" {
		t.Fatalf("CLIPAPP-2 platform = %q, want ios", plat)
	}
	if plat := one[string](t, pool, `SELECT COALESCE(platform, '') FROM issues WHERE legacy_id = 'b0000000-0000-4000-8000-000000000002'`); plat != "other" {
		t.Fatalf("CLIPAPP-12 platform = %q, want other", plat)
	}
	// upload tokens only, hash + expires_at as is; the known one authenticates, the expired one does not
	if n := one[int64](t, pool, `SELECT count(*) FROM tokens WHERE kind = 'upload'`); n != 4 {
		t.Fatalf("upload tokens %d, want 4 (2 fixture + known + expired; not the triage token, not the orphan)", n)
	}
	if one[int64](t, pool, `SELECT count(*) FROM tokens WHERE token_hash = repeat('b', 64)`) != 0 {
		t.Fatal("non-upload token migrated")
	}
	if !one[bool](t, pool, `SELECT t.expires_at = l.expires_at FROM tokens t JOIN legacy_crashlite.api_tokens l USING (token_hash) WHERE l.name = 'ci upload (expired)'`) {
		t.Fatal("expires_at changed")
	}
	svc := auth.New(pool, auth.Options{})
	p, err := svc.Authenticate(ctx, knownToken)
	if err != nil || len(p.ProjectIDs) != 1 || p.ProjectIDs[0] != preID {
		t.Fatalf("migrated upload token: %+v %v", p, err)
	}
	if _, err := svc.Authenticate(ctx, expiredToken); err == nil {
		t.Fatal("expired migrated token accepted")
	}
	// events: IP stripped, both tag shapes, distinct ids; users rebuilt
	if n := one[int64](t, pool, `SELECT count(*) FROM crash_events WHERE payload -> 'user' ? 'ip_address'`); n != 0 {
		t.Fatalf("%d events still carry user.ip_address", n)
	}
	if s := one[string](t, pool, `SELECT string_agg(session_id, ',' ORDER BY ts) FROM crash_events WHERE session_id IS NOT NULL`); s !=
		"5d6c7b8a-0000-4000-8000-000000000001,5d6c7b8a-0000-4000-8000-000000000002" {
		t.Fatalf("session ids %s", s)
	}
	if n := one[int64](t, pool, `SELECT user_count FROM issues WHERE legacy_id = 'b0000000-0000-4000-8000-000000000001'`); n != 2 {
		t.Fatalf("CLIPAPP-2 user_count %d", n)
	}
	if v := one[string](t, pool, `SELECT app_version || '+' || build FROM crash_events WHERE event_id = '0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0'`); v != "1.4.1+22" {
		t.Fatalf("promoted app_version/build %s", v)
	}
	// hachi fingerprints: CLIPAPP-42's event groups like CLIPAPP-2's; CLIPAPP-2 (seen first) keeps it
	if len(rep.Fingerprints.Conflicts) != 1 || rep.Fingerprints.Conflicts[0].Kept != "CLIPAPP-2" || rep.Fingerprints.Conflicts[0].Lost != "CLIPAPP-42" {
		t.Fatalf("conflicts %+v", rep.Fingerprints.Conflicts)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM issue_fingerprints WHERE source = 'migrated'`); n != 5 {
		t.Fatalf("migrated fingerprints %d", n)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM issue_fingerprints WHERE source IN ('computed', 'custom')`); n != 2 {
		t.Fatalf("hachi fingerprints %d, want 2 (fallback → CLIPAPP-2, custom → CLIPAPP-12)", n)
	}
	// history keys from the real dump
	if s := one[string](t, pool, `SELECT from_status || '>' || to_status || ' ' || release FROM issue_history WHERE kind = 'status_changed'`); s !=
		"unresolved>resolved com.acme.tide@1.5.0+27" {
		t.Fatalf("history %s", s)
	}

	// second run: nothing new
	rep2, err := Import(ctx, pool, Options{Events: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Written() != 0 || rep2.Events.Existing != 4 || rep2.Fingerprints.Existing != 2 {
		t.Fatalf("second run wrote: %+v", rep2)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM audit_log WHERE action = 'import.crashlite'`); n != 1 {
		t.Fatalf("audit rows %d", n)
	}

	// verify: every count equal; replay misses exactly the conflicting event
	v, err := Verify(ctx, pool, "", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Checks {
		if !c.OK {
			t.Errorf("check %+v", c)
		}
	}
	if len(v.Diffs) != 0 {
		t.Errorf("diffs %+v", v.Diffs)
	}
	if v.Replay.Events != 4 || v.Replay.Matched != 3 || len(v.Replay.Misses) != 1 ||
		v.Replay.Misses[0].Issue != "CLIPAPP-42" || v.Replay.Misses[0].MappedTo != "CLIPAPP-2" {
		t.Fatalf("replay %+v", v.Replay)
	}
	if v.OK {
		t.Fatal("75% replay must not pass the gate")
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	ctx, pool := setup(t)
	rep, err := Import(ctx, pool, Options{Events: true, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Written() == 0 || rep.Events.Inserted != 4 {
		t.Fatalf("dry run should report what it would write: %+v", rep)
	}
	for _, tbl := range []string{"projects", "issues", "tokens", "crash_events", "issue_fingerprints", "audit_log"} {
		if n := one[int64](t, pool, `SELECT count(*) FROM `+tbl); n != 0 {
			t.Errorf("dry run left %d rows in %s", n, tbl)
		}
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM pg_class WHERE relname LIKE 'crash_events_p2026%'`); n != 0 {
		t.Errorf("dry run left %d partitions", n)
	}
}

func TestEventsNoneAndLater(t *testing.T) {
	ctx, pool := setup(t)
	rep, err := Import(ctx, pool, Options{Events: false})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Events.Scanned != 0 || one[int64](t, pool, `SELECT count(*) FROM crash_events`) != 0 {
		t.Fatalf("--events none imported events: %+v", rep.Events)
	}
	// a later run with events adds only them (the incremental path)
	rep, err = Import(ctx, pool, Options{Events: true, Since: time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Events.Inserted != 3 {
		t.Fatalf("since 11-25: %+v", rep.Events)
	}
	for _, s := range rep.Tables {
		if s.Rows != 0 && !strings.HasPrefix(s.Step, "2") {
			t.Errorf("step %s wrote %d rows on the second run", s.Step, s.Rows)
		}
	}
}

func TestRefusesProjectWithNativeIssues(t *testing.T) {
	ctx, pool := setup(t)
	if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ('YAK');
		INSERT INTO projects (slug, short_prefix, name) VALUES ('yak', 'YAK', 'Yak');
		INSERT INTO issues (project_id, short_number, title, first_seen, last_seen) SELECT id, 1, 'shadow', now(), now() FROM projects`); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(ctx, pool, Options{Events: true}); err == nil || !strings.Contains(err.Error(), "yak (1)") {
		t.Fatalf("want refusal naming yak, got %v", err)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM issues`); n != 1 {
		t.Fatalf("refused import still wrote: %d issues", n)
	}
}
