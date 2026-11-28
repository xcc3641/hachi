package people

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/testutil"
)

func setupCH(t *testing.T) driver.Conn {
	t.Helper()
	conn := testutil.CH(t)
	dsn := os.Getenv("HACHI_TEST_CH_DSN")
	if dsn == "" {
		dsn = testutil.DefaultCHDSN
	}
	cred, err := ch.CredentialsFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.Migrate(context.Background(), conn, cred); err != nil {
		t.Fatalf("ch migrate: %v", err)
	}
	return conn
}

func chString(t *testing.T, conn driver.Conn, q string, args ...any) string {
	t.Helper()
	var s string
	if err := conn.QueryRow(context.Background(), q, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return s
}

func chCount(t *testing.T, conn driver.Conn, q string, args ...any) uint64 {
	t.Helper()
	var n uint64
	if err := conn.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func pgProps(t *testing.T, pool *pgxpool.Pool, project int64, id string) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), `SELECT props::text FROM profiles WHERE project_id = $1 AND distinct_id = $2`, project, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return canon(t, s)
}

// canon re-encodes a JSON object with sorted keys and no spaces (what
// ClickHouse's toJSONString prints), so the two sides compare as text.
func canon(t *testing.T, s string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// countingSink wraps a Sink and counts rows; fail makes every insert error.
type countingSink struct {
	Sink
	profiles, aliases atomic.Int64
	fail              atomic.Bool
}

var errSinkDown = errors.New("clickhouse down (fake)")

func (s *countingSink) InsertProfiles(ctx context.Context, rows []ch.ProfileRow) error {
	if s.fail.Load() {
		return errSinkDown
	}
	s.profiles.Add(int64(len(rows)))
	return s.Sink.InsertProfiles(ctx, rows)
}

func (s *countingSink) InsertAliases(ctx context.Context, rows []ch.AliasRow) error {
	if s.fail.Load() {
		return errSinkDown
	}
	s.aliases.Add(int64(len(rows)))
	return s.Sink.InsertAliases(ctx, rows)
}

func TestProjector(t *testing.T) {
	ctx := context.Background()
	pool, project := setupPG(t)
	conn := setupCH(t)
	recs := fixture(project)
	a := NewApplier(ApplierOptions{PG: pool})
	if err := a.Apply(ctx, recs); err != nil {
		t.Fatal(err)
	}
	sink := &countingSink{Sink: CHSink(conn)}
	newProj := func(job string) *Projector {
		return NewProjector(ProjectorOptions{PG: pool, Sink: sink, JobName: job, Lookback: 300 * time.Millisecond, ReloadEvery: time.Nanosecond})
	}
	p := newProj("people-projector")

	// 1. First round projects every row; ClickHouse FINAL equals Postgres.
	st, err := p.Round(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nProfiles := count(t, pool, `SELECT count(*) FROM profiles`)
	nAliases := count(t, pool, `SELECT count(*) FROM aliases`)
	if st.Profiles != nProfiles || st.Aliases != nAliases || !st.Reloaded {
		t.Fatalf("round 1 = %+v, want %d profiles, %d aliases, reloaded", st, nProfiles, nAliases)
	}
	if n := chCount(t, conn, `SELECT count() FROM profiles FINAL WHERE project_id = ?`, project); int(n) != nProfiles {
		t.Fatalf("ch profiles = %d, want %d", n, nProfiles)
	}
	for _, id := range []string{"u1", "u2", "anon-1", "r0", "r3"} {
		got := canon(t, chString(t, conn, `SELECT toJSONString(props) FROM profiles FINAL WHERE project_id = ? AND distinct_id = ?`, project, id))
		if want := pgProps(t, pool, project, id); got != want {
			t.Fatalf("%s: ch %s, pg %s", id, got, want)
		}
	}
	for anon, want := range map[string]string{"anon-1": "u3", "anon-2": "u3", "anon-3": "u5", "anon-4": "u7"} {
		if got := chString(t, conn, `SELECT distinct_id FROM aliases FINAL WHERE project_id = ? AND anon_id = ?`, project, anon); got != want {
			t.Fatalf("aliases FINAL %s = %s, want %s", anon, got, want)
		}
		if got := chString(t, conn, `SELECT dictGet('dict_alias', 'distinct_id', (toInt64(?), ?))`, project, anon); got != want {
			t.Fatalf("dict_alias %s = %s, want %s", anon, got, want)
		}
	}

	// 2. A change in Postgres shows up after one round; nothing else is resent.
	if err := a.Apply(ctx, []analytics.Record{{V: 1, Kind: analytics.KindPeopleSet, ProjectID: project, ID: "f0000000-0000-4000-8000-000000000001",
		TS: base + 99_000, DistinctID: "u1", Props: props("plan", `"enterprise"`)}}); err != nil {
		t.Fatal(err)
	}
	if st, err = p.Round(ctx); err != nil || st.Profiles != 1 || st.Aliases != 0 {
		t.Fatalf("round 2 = %+v, %v; want exactly 1 profile", st, err)
	}
	if got := chString(t, conn, `SELECT props.plan.:String FROM profiles FINAL WHERE project_id = ? AND distinct_id = 'u1'`, project); got != "enterprise" {
		t.Fatalf("ch u1.plan = %s", got)
	}

	// 3. Alias winner changes (an earlier identify arrives late): the dictionary follows.
	if err := a.Apply(ctx, []analytics.Record{{V: 1, Kind: analytics.KindIdentify, ProjectID: project, ID: "f0000000-0000-4000-8000-000000000002",
		TS: base + 10, DistinctID: "u9", AnonID: "anon-3"}}); err != nil {
		t.Fatal(err)
	}
	if st, err = p.Round(ctx); err != nil || st.Aliases != 1 {
		t.Fatalf("round 3 = %+v, %v", st, err)
	}
	if got := chString(t, conn, `SELECT dictGet('dict_alias', 'distinct_id', (toInt64(?), 'anon-3'))`, project); got != "u9" {
		t.Fatalf("dict_alias anon-3 = %s after late identify, want u9", got)
	}

	// 4. Per-user delete projects as is_deleted: the row vanishes under FINAL.
	if _, err := pool.Exec(ctx, `UPDATE profiles SET props = '{}', props_ts = '{}', deleted_at = now(),
		updated_at = GREATEST(clock_timestamp(), updated_at + interval '1 millisecond') WHERE project_id = $1 AND distinct_id = 'u2'`, project); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Round(ctx); err != nil {
		t.Fatal(err)
	}
	if n := chCount(t, conn, `SELECT count() FROM profiles FINAL WHERE project_id = ? AND distinct_id = 'u2'`, project); n != 0 {
		t.Fatalf("deleted profile still visible under FINAL (%d)", n)
	}

	// 5. Idempotent: a projector with an empty cursor resends everything; FINAL is unchanged.
	before := chString(t, conn, `SELECT toString(groupArray((distinct_id, toJSONString(props)))) FROM (SELECT * FROM profiles FINAL WHERE project_id = ? ORDER BY distinct_id)`, project)
	if st, err := newProj("people-projector-fresh").Round(ctx); err != nil || st.Profiles != count(t, pool, `SELECT count(*) FROM profiles`) {
		t.Fatalf("fresh projector = %+v, %v", st, err)
	}
	after := chString(t, conn, `SELECT toString(groupArray((distinct_id, toJSONString(props)))) FROM (SELECT * FROM profiles FINAL WHERE project_id = ? ORDER BY distinct_id)`, project)
	if before != after {
		t.Fatalf("re-projection changed FINAL:\n%s\n%s", before, after)
	}

	// 6. Restart resumes from job_state: only the lookback window behind the
	// saved cursor is re-read (1 µs here: just the newest profile and alias).
	restarted := NewProjector(ProjectorOptions{PG: pool, Sink: sink, Lookback: time.Microsecond, ReloadEvery: time.Nanosecond})
	if st, err := restarted.Round(ctx); err != nil || st.Profiles > 1 || st.Aliases > 1 {
		t.Fatalf("restarted projector resent %+v, %v", st, err)
	}
	if err := a.Apply(ctx, []analytics.Record{{V: 1, Kind: analytics.KindPeopleUnset, ProjectID: project, ID: "f0000000-0000-4000-8000-000000000003",
		TS: base + 100_000, DistinctID: "u1", UnsetKeys: []string{"plan"}}}); err != nil {
		t.Fatal(err)
	}
	if st, err := restarted.Round(ctx); err != nil || st.Profiles != 1 {
		t.Fatalf("restarted projector after change = %+v, %v", st, err)
	}

	// 7. ClickHouse down: the round fails, the cursor stays; the applier does not care.
	var cursorBefore string
	_ = pool.QueryRow(ctx, `SELECT cursor::text FROM job_state WHERE name = 'people-projector'`).Scan(&cursorBefore)
	sink.fail.Store(true)
	if err := a.Apply(ctx, []analytics.Record{{V: 1, Kind: analytics.KindPeopleSet, ProjectID: project, ID: "f0000000-0000-4000-8000-000000000004",
		TS: base + 101_000, DistinctID: "u1", Props: props("plan", `"back"`)}}); err != nil {
		t.Fatalf("applier with ClickHouse down: %v", err)
	}
	if _, err := restarted.Round(ctx); !errors.Is(err, errSinkDown) {
		t.Fatalf("round with ClickHouse down = %v", err)
	}
	var cursorAfter string
	_ = pool.QueryRow(ctx, `SELECT cursor::text FROM job_state WHERE name = 'people-projector'`).Scan(&cursorAfter)
	if cursorAfter != cursorBefore {
		t.Fatalf("cursor moved while ClickHouse was down: %s → %s", cursorBefore, cursorAfter)
	}
	sink.fail.Store(false)
	if st, err := restarted.Round(ctx); err != nil || st.Profiles != 1 {
		t.Fatalf("round after ClickHouse came back = %+v, %v", st, err)
	}
	if got := chString(t, conn, `SELECT props.plan.:String FROM profiles FINAL WHERE project_id = ? AND distinct_id = 'u1'`, project); got != "back" {
		t.Fatalf("ch u1.plan = %s after recovery", got)
	}
}

// TestApplierIgnoresDeadClickHouse: the applier keeps committing while the
// projector runs against an unreachable ClickHouse.
func TestApplierIgnoresDeadClickHouse(t *testing.T) {
	pool, project := setupPG(t)
	dead, err := ch.Open("clickhouse://hachi:x@127.0.0.1:1/default?dial_timeout=200ms")
	if err != nil {
		t.Fatal(err)
	}
	sp := openSpool(t)
	last, err := sp.Append(context.Background(), encodeAll(t, fixture(project))...)
	if err != nil {
		t.Fatal(err)
	}
	c := sp.Consumer("people")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proj := NewProjector(ProjectorOptions{PG: pool, Sink: CHSink(dead), Interval: 50 * time.Millisecond})
	go func() { _ = proj.Run(ctx) }()
	go func() {
		_ = NewApplier(ApplierOptions{PG: pool, Consumer: c, BatchWait: 20 * time.Millisecond}).Run(ctx)
	}()
	waitFor(t, "applier checkpoint", func() bool { return c.Committed().Seq == last.Seq })
	waitFor(t, "projector error recorded", func() bool {
		return count(t, pool, `SELECT count(*) FROM job_state WHERE name = 'people-projector' AND last_error IS NOT NULL`) == 1
	})
	t.Logf("applier committed seq %d with ClickHouse unreachable; profiles=%d", last.Seq, count(t, pool, `SELECT count(*) FROM profiles`))
}
