package pg

import (
	"context"
	"errors"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/testutil"
)

// migrated returns a fresh database with every embedded migration applied.
func migrated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testutil.PG(t)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return pool
}

func newProject(t *testing.T, pool *pgxpool.Pool, slug, prefix string) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ($1)`, prefix); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name) VALUES ($1, $2, $1) RETURNING id`,
		slug, prefix).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestShortPrefixNeverReused(t *testing.T) {
	pool := migrated(t)
	newProject(t, pool, "clipapp", "CLIPAPP")
	_, err := pool.Exec(context.Background(), `INSERT INTO short_prefixes (prefix) VALUES ('CLIPAPP')`)
	if err == nil {
		t.Fatal("a used prefix must not be insertable again")
	}
}

// 50 concurrent issue creations, each taking its number in the same
// transaction as the issue insert: numbers are exactly 1..50.
func TestIssueNumbersConcurrent(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	pid := newProject(t, pool, "clipapp", "CLIPAPP")

	const n = 50
	nums := make([]int64, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var num int64
				if err := tx.QueryRow(ctx, `
					INSERT INTO issue_counters (project_id, last_number) VALUES ($1, 1)
					ON CONFLICT (project_id) DO UPDATE SET last_number = issue_counters.last_number + 1
					RETURNING last_number`, pid).Scan(&num); err != nil {
					return err
				}
				nums[i] = num
				_, err := tx.Exec(ctx, `
					INSERT INTO issues (project_id, short_number, title, first_seen, last_seen)
					VALUES ($1, $2, 'x', now(), now())`, pid, num)
				return err
			})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d: %v", i, err)
		}
	}
	sort.Slice(nums, func(i, j int) bool { return nums[i] < nums[j] })
	for i, v := range nums {
		if v != int64(i+1) {
			t.Fatalf("numbers not 1..%d without gaps: %v", n, nums)
		}
	}
	var last int64
	_ = pool.QueryRow(ctx, `SELECT last_number FROM issue_counters WHERE project_id = $1`, pid).Scan(&last)
	if last != n {
		t.Fatalf("last_number = %d", last)
	}
}

const redeemSQL = `
	UPDATE pair_codes SET used_at = now()
	WHERE code_hash = $1 AND used_at IS NULL AND expires_at > now()
	RETURNING id, role`

func TestPairCodeSingleUse(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	hash := "1111111111111111111111111111111111111111111111111111111111111111"
	if _, err := pool.Exec(ctx, `
		INSERT INTO pair_codes (code_hash, role, device_name, expires_at)
		VALUES ($1, 'admin', '小明的 MacBook', now() + interval '10 minutes')`, hash); err != nil {
		t.Fatal(err)
	}

	const n = 10
	ok := make([]bool, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var id int64
			var role string
			err := pool.QueryRow(ctx, redeemSQL, hash).Scan(&id, &role)
			switch {
			case err == nil:
				ok[i] = true
			case !errors.Is(err, pgx.ErrNoRows):
				errs[i] = err
			}
		}()
	}
	wg.Wait()
	wins := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if ok[i] {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("%d redemptions succeeded, want exactly 1", wins)
	}

	expired := "2222222222222222222222222222222222222222222222222222222222222222"
	if _, err := pool.Exec(ctx, `
		INSERT INTO pair_codes (code_hash, role, expires_at) VALUES ($1, 'viewer', now() - interval '1 second')`, expired); err != nil {
		t.Fatal(err)
	}
	var id int64
	var role string
	if err := pool.QueryRow(ctx, redeemSQL, expired).Scan(&id, &role); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expired code: want no rows, got %v", err)
	}
}

func TestDeviceTokenIssuedFromPairCode(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	var codeID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO pair_codes (code_hash, role, expires_at) VALUES (repeat('3', 64), 'member', now() + interval '10 minutes')
		RETURNING id`).Scan(&codeID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO tokens (token_hash, kind, role, name, prefix_hint, device_platform, pair_code_id)
		VALUES (repeat('4', 64), 'device', 'member', 'iPad', 'hk_dev_4444', 'ipados', $1)`, codeID); err != nil {
		t.Fatal(err)
	}
	// upload tokens carry no role; device-only columns are rejected elsewhere
	for _, bad := range []string{
		`INSERT INTO tokens (token_hash, kind, role) VALUES (repeat('5', 64), 'upload', 'admin')`,
		`INSERT INTO tokens (token_hash, kind) VALUES (repeat('6', 64), 'cli')`,
		`INSERT INTO tokens (token_hash, kind, role, device_platform) VALUES (repeat('7', 64), 'cli', 'viewer', 'macos')`,
		`INSERT INTO tokens (token_hash, kind, role, project_ids) VALUES (repeat('8', 64), 'cli', 'viewer', '{}')`,
	} {
		if _, err := pool.Exec(ctx, bad); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
}

func TestCrashEventsDedupAndPartitions(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	utc := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	// One connection in a non-UTC session: month boundaries must still be UTC.
	c, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	conn := c.Conn()
	if _, err := conn.Exec(ctx, `SET TIME ZONE 'Asia/Tokyo'`); err != nil {
		t.Fatal(err)
	}

	got, err := EnsureCrashEventPartitions(ctx, conn, utc("2026-11-15T00:00:00Z"), utc("2027-01-31T23:59:59Z"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"crash_events_p202611", "crash_events_p202612", "crash_events_p202701"}
	if !equal(got, want) {
		t.Fatalf("created %v, want %v", got, want)
	}
	if again, err := EnsureCrashEventPartitions(ctx, conn, utc("2026-11-01T00:00:00Z"), utc("2027-01-01T00:00:00Z")); err != nil || len(again) != 0 {
		t.Fatalf("second ensure: %v %v", again, err)
	}

	insert := `INSERT INTO crash_events (project_id, event_id, ts, payload)
		VALUES (1, '0f1e2d3c4b5a69788796a5b4c3d2e1f0', $1, '{}') ON CONFLICT DO NOTHING`
	ts := utc("2026-11-30T23:30:00Z") // already 12-01 in Tokyo
	for range 2 {
		if _, err := conn.Exec(ctx, insert, ts); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var part string
	if err := conn.QueryRow(ctx, `SELECT count(*), min(tableoid::regclass::text) FROM crash_events`).Scan(&n, &part); err != nil {
		t.Fatal(err)
	}
	if n != 1 || part != "crash_events_p202611" {
		t.Fatalf("rows=%d partition=%s, want 1 row in crash_events_p202611", n, part)
	}

	// A month with no partition is a distinct, recognisable error.
	_, err = conn.Exec(ctx, insert, utc("2030-01-01T00:00:00Z"))
	if !IsNoPartition(err) {
		t.Fatalf("want IsNoPartition, got %v", err)
	}

	dropped, err := DropCrashEventPartitionsBefore(ctx, conn, utc("2027-01-01T00:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	if !equal(dropped, []string{"crash_events_p202611", "crash_events_p202612"}) {
		t.Fatalf("dropped %v", dropped)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM crash_events`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows after drop = %d, %v", n, err)
	}
	// 2027-01 is not over before 2027-01-31: kept.
	if again, _ := DropCrashEventPartitionsBefore(ctx, conn, utc("2027-01-31T00:00:00Z")); len(again) != 0 {
		t.Fatalf("dropped a month that is not over: %v", again)
	}
}

// The crashlite → hachi mapping (testdata/crashlite_mapping.sql) type-checks
// against sample rows shaped like production (inventory appendix A) and is
// idempotent.
func TestCrashliteMappingFits(t *testing.T) {
	pool := migrated(t)
	ctx := context.Background()
	execFile(t, pool, "testdata/crashlite_legacy.sql")
	execFile(t, pool, "testdata/crashlite_mapping.sql")
	first := snapshot(t, pool)
	execFile(t, pool, "testdata/crashlite_mapping.sql")
	if again := snapshot(t, pool); again != first {
		t.Fatalf("mapping is not idempotent:\n%v\n%v", first, again)
	}

	counts := map[string]int{
		"short_prefixes": 3, "projects": 2, "ingest_keys": 2, "tokens": 2, "issue_counters": 2, "issues": 4,
		"issue_fingerprints": 4, "issue_history": 3, "releases": 3, "crash_events": 3, "issue_users": 3,
		"debug_files": 2, "attachments": 2,
	}
	for table, want := range counts {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{table}.Sanitize()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s: %d rows, want %d", table, n, want)
		}
	}

	type row struct {
		short    string
		status   string
		substat  *string
		rir      *string
		users    int64
		legacy   string
		regCount int
	}
	rows, err := pool.Query(ctx, `
		SELECT p.short_prefix || '-' || i.short_number, i.status, i.substatus, i.resolved_in_release,
		       i.user_count, i.legacy_id::text, i.regression_count
		FROM issues i JOIN projects p ON p.id = i.project_id ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]row{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.short, &r.status, &r.substat, &r.rir, &r.users, &r.legacy, &r.regCount); err != nil {
			t.Fatal(err)
		}
		got[r.short] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if r := got["CLIPAPP-2"]; r.status != "unresolved" || r.users != 2 || r.legacy != "b0000000-0000-4000-8000-000000000001" {
		t.Errorf("CLIPAPP-2: %+v", r)
	}
	if r := got["CLIPAPP-12"]; r.status != "resolved" || r.rir == nil || *r.rir != "com.acme.tide@1.5.0+27" {
		t.Errorf("CLIPAPP-12 resolve-in-release lost: %+v", r)
	}
	if r := got["CLIPAPP-42"]; r.status != "unresolved" || r.substat == nil || *r.substat != "regressed" || r.regCount != 1 {
		t.Errorf("CLIPAPP-42 regression lost: %+v", r)
	}
	if r := got["YAK-3"]; r.status != "ignored" {
		t.Errorf("YAK-3: %+v", r)
	}

	var last int64
	if err := pool.QueryRow(ctx, `
		SELECT c.last_number FROM issue_counters c JOIN projects p ON p.id = c.project_id WHERE p.slug = 'clipapp'`).Scan(&last); err != nil || last != 42 {
		t.Errorf("clipapp counter = %d (%v), want 42 copied, not max()", last, err)
	}

	var ip, sess, dist, osv *string
	if err := pool.QueryRow(ctx, `
		SELECT payload -> 'user' ->> 'ip_address', session_id, distinct_id, os_version
		FROM crash_events WHERE event_id = '0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0'`).Scan(&ip, &sess, &dist, &osv); err != nil {
		t.Fatal(err)
	}
	if ip != nil || sess == nil || *sess != "5d6c7b8a-0000-4000-8000-000000000001" || dist == nil || *dist != "install-aaa" || osv == nil || *osv != "18.1" {
		t.Errorf("event promotion: ip=%v session=%v distinct=%v os_version=%v", ip, sess, dist, osv)
	}
	if err := pool.QueryRow(ctx, `
		SELECT session_id FROM crash_events WHERE event_id = 'aaaabbbb-cccc-dddd-eeee-ffff00001111'`).Scan(&sess); err != nil || sess == nil {
		t.Errorf("array-form tags: session=%v err=%v", sess, err)
	}

	var path string
	if err := pool.QueryRow(ctx, `SELECT rel_path FROM debug_files WHERE kind = 'dart_elf'`).Scan(&path); err != nil ||
		path != "debugfiles/071a55d7-1bbb-425b-92b1-e128e53da411/aee3b3ce-4ef8-5745-4e46-22561ee7caf8.dart_elf" {
		t.Errorf("debug file path %q (%v)", path, err)
	}
}

func execFile(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), string(b))
		return err
	}); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func snapshot(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), `
		SELECT concat_ws(',',
		  (SELECT count(*) FROM projects), (SELECT count(*) FROM tokens), (SELECT count(*) FROM issues),
		  (SELECT count(*) FROM issue_history), (SELECT count(*) FROM crash_events), (SELECT count(*) FROM issue_users),
		  (SELECT sum(user_count) FROM issues), (SELECT sum(last_number) FROM issue_counters),
		  (SELECT count(*) FROM attachments), (SELECT count(*) FROM debug_files), (SELECT count(*) FROM releases))`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
