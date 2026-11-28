package privacy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/pipeline/people"
	"github.com/xcc3641/hachi/internal/privacy"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

type rig struct {
	pool    *pgxpool.Pool
	conn    driver.Conn
	pid     int64
	dataDir string
	issue   int64
	attPath string
}

var t0 = time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC)

func setup(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	r := &rig{pool: testutil.PG(t), conn: testutil.CH(t), dataDir: t.TempDir()}
	if err := pg.Migrate(ctx, r.pool); err != nil {
		t.Fatal(err)
	}
	dsn := os.Getenv("HACHI_TEST_CH_DSN")
	if dsn == "" {
		dsn = testutil.DefaultCHDSN
	}
	cred, err := ch.CredentialsFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.Migrate(ctx, r.conn, cred); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.EnsureCrashEventPartitions(ctx, r.pool, t0, t0); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO short_prefixes (prefix) VALUES ('DEMO')`)
	if err := r.pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name, sentry_project)
VALUES ('demo', 'DEMO', 'Demo', '11111111-2222-4333-8444-555555555555') RETURNING id`).Scan(&r.pid); err != nil {
		t.Fatal(err)
	}
	// Profiles + aliases: user-a (with anon-a), user-b (with anon-b).
	for _, id := range []string{"user-a", "anon-a", "user-b"} {
		exec(`INSERT INTO profiles (project_id, distinct_id, props, first_seen, last_seen) VALUES ($1, $2, '{"plan":"pro"}', $3, $3)`, r.pid, id, t0)
	}
	exec(`INSERT INTO aliases (project_id, anon_id, distinct_id, ts, record_id) VALUES
($1, 'anon-a', 'user-a', $2, '00000000-0000-4000-8000-00000000000a'), ($1, 'anon-b', 'user-b', $2, '00000000-0000-4000-8000-00000000000b')`, r.pid, t0)
	// Crashes: one issue, user-a has 2 events (one with an attachment), user-b 1.
	if err := r.pool.QueryRow(ctx, `INSERT INTO issues (project_id, short_number, title, first_seen, last_seen, event_count, user_count)
VALUES ($1, 1, 'boom', $2, $2, 3, 2) RETURNING id`, r.pid, t0).Scan(&r.issue); err != nil {
		t.Fatal(err)
	}
	for i, who := range []string{"user-a", "user-a", "user-b"} {
		exec(`INSERT INTO crash_events (project_id, event_id, ts, issue_id, distinct_id, payload) VALUES ($1, $2, $3, $4, $5, $6)`,
			r.pid, fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012d", i), t0.Add(time.Duration(i)*time.Minute), r.issue, who,
			fmt.Sprintf(`{"user":{"id":%q}}`, who))
	}
	exec(`INSERT INTO issue_users (issue_id, distinct_id, first_seen) VALUES ($1, 'user-a', $2), ($1, 'user-b', $2)`, r.issue, t0)
	rel := "attachments/11111111-2222-4333-8444-555555555555/att-0"
	r.attPath = filepath.Join(r.dataDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(r.attPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.attPath, []byte("log"), 0o644); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO attachments (project_id, event_id, filename, size, rel_path) VALUES ($1, 'aaaaaaaa-0000-4000-8000-000000000000', 'log.txt', 3, $2)`, r.pid, rel)

	// ClickHouse: events (incl. a $exception and anon-period events), profiles, aliases.
	var evs []ch.EventRow
	add := func(who, name string, n int) {
		for i := 0; i < n; i++ {
			ts := t0.Add(time.Duration(len(evs)) * time.Second)
			evs = append(evs, ch.EventRow{ProjectID: r.pid, EventID: fmt.Sprintf("bbbbbbbb-0000-4000-8000-%012d", len(evs)), TS: ts, ClientTS: ts, ReceivedAt: ts,
				Name: name, DistinctID: who, Props: "{}"})
		}
	}
	add("anon-a", "open", 3)
	add("user-a", "open", 5)
	add("user-a", "$exception", 2)
	add("user-b", "open", 4)
	if err := ch.InsertEvents(ctx, r.conn, evs); err != nil {
		t.Fatal(err)
	}
	var profs []ch.ProfileRow
	for _, id := range []string{"user-a", "anon-a", "user-b"} {
		profs = append(profs, ch.ProfileRow{ProjectID: r.pid, DistinctID: id, Props: `{"plan":"pro"}`, FirstSeen: t0, LastSeen: t0, UpdatedAt: t0})
	}
	if err := ch.InsertProfiles(ctx, r.conn, profs); err != nil {
		t.Fatal(err)
	}
	if err := ch.InsertAliases(ctx, r.conn, []ch.AliasRow{{ProjectID: r.pid, AnonID: "anon-a", DistinctID: "user-a", UpdatedAt: t0},
		{ProjectID: r.pid, AnonID: "anon-b", DistinctID: "user-b", UpdatedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) pgN(t *testing.T, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := r.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func (r *rig) chN(t *testing.T, q string) uint64 {
	t.Helper()
	var n uint64
	if err := r.conn.QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// counts is everything the test checks, for user-a's ids and for user-b.
func (r *rig) counts(t *testing.T, ids []string) map[string]int64 {
	p := r.pid
	in := "('" + strings.Join(ids, "','") + "')"
	return map[string]int64{
		"ch.events":       int64(r.chN(t, fmt.Sprintf(`SELECT count() FROM events WHERE project_id = %d AND distinct_id IN %s`, p, in))),
		"ch.profiles":     int64(r.chN(t, fmt.Sprintf(`SELECT count() FROM profiles WHERE project_id = %d AND distinct_id IN %s`, p, in))),
		"ch.aliases":      int64(r.chN(t, fmt.Sprintf(`SELECT count() FROM aliases WHERE project_id = %d AND (anon_id IN %s OR distinct_id IN %s)`, p, in, in))),
		"pg.profiles":     r.pgN(t, `SELECT count(*) FROM profiles WHERE project_id = $1 AND distinct_id = ANY($2)`, p, ids),
		"pg.aliases":      r.pgN(t, `SELECT count(*) FROM aliases WHERE project_id = $1 AND (anon_id = ANY($2) OR distinct_id = ANY($2))`, p, ids),
		"pg.crash_events": r.pgN(t, `SELECT count(*) FROM crash_events WHERE project_id = $1 AND distinct_id = ANY($2)`, p, ids),
		"pg.issue_users":  r.pgN(t, `SELECT count(*) FROM issue_users WHERE distinct_id = ANY($1)`, ids),
	}
}

func TestDeleteUser(t *testing.T) {
	r := setup(t)
	ctx := context.Background()
	d := privacy.Deps{PG: r.pool, CH: r.conn, DataDir: r.dataDir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	userA := []string{"anon-a", "user-a"}
	bBefore := r.counts(t, []string{"user-b", "anon-b"})

	plan, err := privacy.DeleteUser(ctx, d, "demo", "user-a", privacy.Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(plan.IDs) != "[anon-a user-a]" || plan.ClickHouse.Events != 10 || plan.ClickHouse.ProfileRows != 2 || plan.ClickHouse.AliasRows != 1 ||
		plan.Postgres.Profiles != 2 || plan.Postgres.Aliases != 1 || plan.Postgres.CrashEvents != 2 || plan.Postgres.IssueUsers != 1 ||
		plan.Postgres.Attachments != 1 || len(plan.EventDays) != 1 || plan.EventDays[0] != "2026-11-20" {
		t.Fatalf("plan %+v", plan)
	}
	if got := r.counts(t, userA); got["ch.events"] != 10 || got["pg.profiles"] != 2 {
		t.Fatalf("dry run deleted something: %v", got)
	}

	rep, err := privacy.DeleteUser(ctx, d, "demo", "user-a", privacy.Options{})
	if err != nil {
		t.Fatalf("delete: %v (%+v)", err, rep)
	}
	for k, n := range r.counts(t, userA) {
		if n != 0 {
			t.Errorf("%s: %d rows of user-a left", k, n)
		}
	}
	if _, err := os.Stat(r.attPath); !os.IsNotExist(err) {
		t.Errorf("attachment file still there: %v", err)
	}
	if n := r.pgN(t, `SELECT count(*) FROM attachments`); n != 0 {
		t.Errorf("attachment rows %d", n)
	}
	if got := r.counts(t, []string{"user-b", "anon-b"}); fmt.Sprint(got) != fmt.Sprint(bBefore) {
		t.Errorf("user-b changed: %v → %v", bBefore, got)
	}
	if uc, ec := r.pgN(t, `SELECT user_count FROM issues WHERE id = $1`, r.issue), r.pgN(t, `SELECT event_count FROM issues WHERE id = $1`, r.issue); uc != 1 || ec != 3 {
		t.Errorf("issue user_count %d (want 1) event_count %d (want 3, cumulative)", uc, ec)
	}

	// Audit: one row, hashes only.
	var actor, object, details string
	if err := r.pool.QueryRow(ctx, `SELECT actor, object_id, details::text FROM audit_log WHERE action = 'delete_user'`).Scan(&actor, &object, &details); err != nil {
		t.Fatal(err)
	}
	if actor != "cli:server" || object != privacy.IDHash("user-a") || strings.Contains(details, "user-a") || strings.Contains(details, "anon-a") ||
		!strings.Contains(details, privacy.IDHash("anon-a")) {
		t.Errorf("audit actor %s object %s details %s", actor, object, details)
	}
	var det struct {
		Postgres   privacy.PGCounts `json:"postgres"`
		ClickHouse privacy.CHCounts `json:"clickhouse"`
	}
	_ = json.Unmarshal([]byte(details), &det)
	if det.Postgres.CrashEvents != 2 || det.ClickHouse.Events != 10 {
		t.Errorf("audit counts %s", details)
	}

	// A queued profile operation older than the deletion does not bring
	// user-a back; a newer one starts a fresh profile.
	a := people.NewApplier(people.ApplierOptions{PG: r.pool})
	old := analytics.Record{V: analytics.Version, Kind: analytics.KindPeopleSet, ID: "cccccccc-0000-4000-8000-000000000001",
		ProjectID: r.pid, DistinctID: "user-a", TS: t0.UnixMilli(), Props: map[string]json.RawMessage{"plan": json.RawMessage(`"pro"`)}}
	oldIdentify := analytics.Record{V: analytics.Version, Kind: analytics.KindIdentify, ID: "cccccccc-0000-4000-8000-000000000002",
		ProjectID: r.pid, DistinctID: "user-a", AnonID: "anon-a", TS: t0.UnixMilli()}
	if err := a.Apply(ctx, []analytics.Record{old, oldIdentify}); err != nil {
		t.Fatal(err)
	}
	if got := r.counts(t, userA); got["pg.profiles"] != 0 || got["pg.aliases"] != 0 {
		t.Fatalf("old operations revived user-a: %v", got)
	}
	back := time.Now().Add(time.Minute)
	fresh := old
	fresh.ID, fresh.TS = "cccccccc-0000-4000-8000-000000000003", back.UnixMilli()
	if err := a.Apply(ctx, []analytics.Record{fresh}); err != nil {
		t.Fatal(err)
	}
	if first := r.pgN(t, `SELECT (extract(epoch FROM first_seen) * 1000)::bigint FROM profiles WHERE project_id = $1 AND distinct_id = 'user-a'`, r.pid); first != back.UnixMilli() {
		t.Errorf("returning user first_seen %d, want %d (reset)", first, back.UnixMilli())
	}
}
