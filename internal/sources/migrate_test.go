package sources

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

func TestMigrate(t *testing.T) {
	ctx := context.Background()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	conn := testutil.CH(t)
	dsn := os.Getenv("HACHI_TEST_CH_DSN")
	if dsn == "" {
		dsn = testutil.DefaultCHDSN
	}
	cred, err := ch.CredentialsFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.Migrate(ctx, conn, cred); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	add := func(slug, prefix, settings string) int64 {
		t.Helper()
		exec(`INSERT INTO short_prefixes (prefix) VALUES ($1)`, prefix)
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name, settings) VALUES ($1, $2, $1, $3) RETURNING id`,
			slug, prefix, settings).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	coco := add("clipapp", "CLIPAPP", `{"geo_enabled": false}`)
	web := add("clipapp-web", "CLIPAPPWEB", `{"geo_enabled": true}`)
	lumina := add("lumina", "LUMINA", `{}`)
	ivory := add("ivory-web", "IVORYWEB", `{}`)
	exec(`INSERT INTO ingest_keys (key, project_id, kind) VALUES
		('hk_pub_00000000000000000000000000000001', $1, 'analytics'),
		('11111111-1111-4111-8111-111111111111', $2, 'umami'),
		('22222222-2222-4222-8222-222222222222', $3, 'umami'),
		('hk_pub_00000000000000000000000000000003', $3, 'analytics'),
		('00000000000000000000000000000003', $3, 'sentry')`, coco, web, lumina)
	exec(`UPDATE ingest_keys SET last_used_at = now() WHERE project_id = $1`, coco)
	exec(`INSERT INTO tokens (token_hash, kind, role, project_ids) VALUES ($1, 'cli', 'viewer', $2)`,
		"0000000000000000000000000000000000000000000000000000000000000001", []int64{web})
	exec(`INSERT INTO profiles (project_id, distinct_id, first_seen, last_seen) VALUES ($1, 'w_1', now(), now())`, web)

	now := time.Now().UTC()
	insert := func(pid int64, platform string, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := conn.Exec(ctx, `INSERT INTO events (project_id, event_id, ts, client_ts, received_at, name, distinct_id, platform)
				VALUES (?, ?, ?, ?, ?, '$pageview', ?, ?)`, pid, uuid.New(), now.Add(-time.Hour), now.Add(-time.Hour), now.Add(-time.Minute), id, platform); err != nil {
				t.Fatal(err)
			}
		}
	}
	insert(coco, "ios", "a", "b")
	insert(web, "web", "w_1", "w_2", "w_3")
	insert(lumina, "web", "w_9")
	insert(ivory, "web", "w_8")

	o := Options{PG: pool, CH: conn, DryRun: true}
	rep, err := Migrate(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Merges) != 1 || rep.Merges[0].From != "clipapp-web" || rep.Merges[0].To != "clipapp" {
		t.Fatalf("dry merges = %+v", rep.Merges)
	}
	m := rep.Merges[0]
	if m.Keys != 1 || m.Tokens != 1 || m.Profiles != 1 || m.Events != 3 || m.After != nil {
		t.Fatalf("dry merge = %+v", m)
	}
	if w := m.Before[0]; w.ToApp != 2 || w.FromWeb != 3 || w.ToWeb != 0 {
		t.Fatalf("before = %+v", w)
	}
	if len(rep.Sources) != 3 || rep.Sources[0].Project != "clipapp" || rep.Sources[1].Project != "ivory-web" ||
		rep.Sources[2].Project != "lumina" || len(rep.GeoOn) != 1 || rep.GeoOn[0] != "clipapp" ||
		len(rep.Renamed) != 1 || rep.Renamed[0] != "ivory-web → ivory" {
		t.Fatalf("dry sources %+v geo %v renamed %v", rep.Sources, rep.GeoOn, rep.Renamed)
	}
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM events WHERE project_id = ?`, web).Scan(&n); err != nil || n != 3 {
		t.Fatalf("dry run moved events: %d %v", n, err)
	}

	o.DryRun = false
	if rep, err = Migrate(ctx, o); err != nil {
		t.Fatal(err)
	}
	m = rep.Merges[0]
	if m.Events != 3 || m.Left != 0 {
		t.Fatalf("merge = %+v", m)
	}
	for i := range m.Before {
		b, a := m.Before[i], m.After[i]
		if a.ToApp != b.ToApp || a.ToWeb != b.FromWeb || a.FromApp+a.FromWeb != 0 {
			t.Fatalf("window %d: before %+v after %+v", b.Days, b, a)
		}
	}
	var keyProject int64
	var disabled bool
	if err := pool.QueryRow(ctx, `SELECT k.project_id, p.disabled_at IS NOT NULL FROM ingest_keys k, projects p
		WHERE k.key = '11111111-1111-4111-8111-111111111111' AND p.id = $1`, web).Scan(&keyProject, &disabled); err != nil {
		t.Fatal(err)
	}
	if keyProject != coco || !disabled {
		t.Fatalf("key project %d, clipapp-web disabled %v", keyProject, disabled)
	}
	var ids []int64
	if err := pool.QueryRow(ctx, `SELECT project_ids FROM tokens`).Scan(&ids); err != nil || len(ids) != 1 || ids[0] != coco {
		t.Fatalf("token projects %v %v", ids, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM profiles WHERE project_id = $1`, coco).Scan(&n); err != nil || n != 1 {
		t.Fatalf("profiles in clipapp: %d %v", n, err)
	}
	sources := func(pid int64) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, `SELECT coalesce(settings->'sources', 'null')::text FROM projects WHERE id = $1`, pid).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if a, b, c := sources(coco), sources(lumina), sources(ivory); a != `["app", "web"]` || b != `["web"]` || c != `["web"]` {
		t.Fatalf("sources: clipapp %s, lumina %s, ivory %s", a, b, c)
	}
	var slug string
	if err := pool.QueryRow(ctx, `SELECT slug FROM projects WHERE id = $1`, ivory).Scan(&slug); err != nil || slug != "ivory" {
		t.Fatalf("ivory-web renamed to %q %v", slug, err)
	}
	var geo bool
	if err := pool.QueryRow(ctx, `SELECT settings ? 'geo_enabled' FROM projects WHERE id = $1`, coco).Scan(&geo); err != nil || geo {
		t.Fatalf("clipapp geo key still set: %v %v", geo, err)
	}

	// Again: nothing left to do.
	if rep, err = Migrate(ctx, o); err != nil {
		t.Fatal(err)
	}
	if m := rep.Merges[0]; !m.Done || m.Events != 0 {
		t.Fatalf("rerun = %+v", m)
	}
	if len(rep.Sources) != 0 || len(rep.GeoOn) != 0 || len(rep.Renamed) != 0 {
		t.Fatalf("rerun sources %+v geo %v", rep.Sources, rep.GeoOn)
	}
}

func TestMigrateVariants(t *testing.T) {
	ctx := context.Background()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	conn := testutil.CH(t)
	dsn := os.Getenv("HACHI_TEST_CH_DSN")
	if dsn == "" {
		dsn = testutil.DefaultCHDSN
	}
	cred, err := ch.CredentialsFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.Migrate(ctx, conn, cred); err != nil {
		t.Fatal(err)
	}
	add := func(slug, prefix string) int64 {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ($1)`, prefix); err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name, settings) VALUES ($1, $2, $1, '{"sources": ["app", "web"]}') RETURNING id`,
			slug, prefix).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	notepad, ja, en := add("notepad", "NOTEPAD"), add("notepad-ja", "NOTEPADJA"), add("notepad-en", "NOTEPADEN")
	if _, err := pool.Exec(ctx, `INSERT INTO ingest_keys (key, project_id, kind) VALUES
		('hk_pub_00000000000000000000000000000011', $1, 'analytics'),
		('00000000000000000000000000000011', $1, 'sentry')`, ja); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	insert := func(pid int64, platform string, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := conn.Exec(ctx, `INSERT INTO events (project_id, event_id, ts, client_ts, received_at, name, distinct_id, platform)
				VALUES (?, ?, ?, ?, ?, 'app_open', ?, ?)`, pid, uuid.New(), now.Add(-time.Hour), now.Add(-time.Hour), now.Add(-time.Minute), id, platform); err != nil {
				t.Fatal(err)
			}
		}
	}
	insert(notepad, "web", "w_1", "w_2")
	insert(ja, "ios", "j1", "j2", "j3")
	insert(en, "android", "e1", "e2")

	o := Options{PG: pool, CH: conn, Maps: map[string]string{"notepad-ja": "notepad:ja", "notepad-en": "notepad:en"}}
	rep, err := Migrate(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Merges) != 2 {
		t.Fatalf("merges %+v", rep.Merges)
	}
	for _, m := range rep.Merges {
		want := map[string]uint64{"ja": 3, "en": 2}[m.Variant]
		for i := range m.Before {
			b, a := m.Before[i], m.After[i]
			if b.FromApp != want || b.ToVariant != 0 || a.ToVariant != want || a.FromApp != 0 || a.ToWeb != 2 {
				t.Fatalf("%s window %d: before %+v after %+v", m.From, b.Days, b, a)
			}
		}
	}
	if w := rep.Merges[1].After[0]; w.ToApp != 5 { // ja + en, de-duplicated (no overlap here)
		t.Fatalf("notepad app after both merges = %d", w.ToApp)
	}
	var key, keyVariant string
	var keyProject int64
	if err := pool.QueryRow(ctx, `SELECT key, variant, project_id FROM ingest_keys WHERE kind = 'analytics'`).Scan(&key, &keyVariant, &keyProject); err != nil {
		t.Fatal(err)
	}
	if keyProject != notepad || keyVariant != "ja" {
		t.Fatalf("analytics key %s on %d variant %q", key, keyProject, keyVariant)
	}
	var dsnProject int64
	if err := pool.QueryRow(ctx, `SELECT project_id FROM ingest_keys WHERE kind = 'sentry'`).Scan(&dsnProject); err != nil || dsnProject != ja {
		t.Fatalf("the DSN moved: %d %v", dsnProject, err)
	}
	var variants string
	if err := pool.QueryRow(ctx, `SELECT settings->'variants' FROM projects WHERE id = $1`, notepad).Scan(&variants); err != nil {
		t.Fatal(err)
	}
	if variants != `[{"key": "en", "label": "英文版"}, {"key": "ja", "label": "日文版"}]` {
		t.Fatalf("variants %s", variants)
	}
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM events WHERE project_id = ? AND variant = 'ja'`, notepad).Scan(&n); err != nil || n != 3 {
		t.Fatalf("ja events in notepad: %d %v", n, err)
	}
	if rep, err = Migrate(ctx, o); err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Merges {
		if !m.Done {
			t.Fatalf("rerun %+v", m)
		}
	}
}
