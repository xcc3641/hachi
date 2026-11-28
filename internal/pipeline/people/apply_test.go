package people

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/privacy"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

// setupPG returns a migrated throwaway database and one project in it.
func setupPG(t *testing.T) (*pgxpool.Pool, int64) {
	t.Helper()
	ctx := context.Background()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ('PPL')`); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name) VALUES ('ppl', 'PPL', 'ppl') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return pool, id
}

type recGen struct {
	project int64
	n       int
	recs    []analytics.Record
}

// id makes a lower-case UUID; prefix controls ordering among equal ts.
func (g *recGen) id(prefix uint32) string {
	g.n++
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", prefix, g.n)
}

func (g *recGen) add(r analytics.Record) {
	r.V, r.ProjectID = analytics.Version, g.project
	if r.ID == "" {
		r.ID = g.id(uint32(g.n * 7919))
	}
	r.ClientTS, r.ReceivedAt, r.BatchID = r.TS, r.TS+500, "00000000-0000-4000-8000-000000000001"
	g.recs = append(g.recs, r)
}

func props(kv ...string) map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = json.RawMessage(kv[i+1])
	}
	return m
}

const base = int64(1795748400000) // 2026-11-27T03:00:00Z

// fixture: the scripted interleavings the card asks for plus random filler.
func fixture(project int64) []analytics.Record {
	g := &recGen{project: project}
	set := analytics.KindPeopleSet
	// Same key: set → unset → set.
	g.add(analytics.Record{Kind: set, TS: base + 1000, DistinctID: "u1", Props: props("plan", `"free"`)})
	g.add(analytics.Record{Kind: analytics.KindPeopleUnset, TS: base + 2000, DistinctID: "u1", UnsetKeys: []string{"plan"}})
	g.add(analytics.Record{Kind: set, TS: base + 3000, DistinctID: "u1", Props: props("plan", `"pro"`)})
	// setOnce: the earlier ts wins whatever arrives first.
	g.add(analytics.Record{Kind: analytics.KindPeopleSetOnce, TS: base + 2500, DistinctID: "u1", Props: props("first_seen_at", `"B"`)})
	g.add(analytics.Record{Kind: analytics.KindPeopleSetOnce, TS: base + 1500, DistinctID: "u1", Props: props("first_seen_at", `"A"`)})
	// setOnce never overrides a set; a tombstone is not refilled by setOnce.
	g.add(analytics.Record{Kind: set, TS: base + 100, DistinctID: "u1", Props: props("lang", `"ja"`)})
	g.add(analytics.Record{Kind: analytics.KindPeopleSetOnce, TS: base + 50, DistinctID: "u1", Props: props("lang", `"en"`, "vip", `true`)})
	g.add(analytics.Record{Kind: analytics.KindPeopleUnset, TS: base + 60, DistinctID: "u1", UnsetKeys: []string{"vip"}})
	// Same ts: record id decides (larger id for set, smaller for setOnce).
	g.add(analytics.Record{Kind: set, TS: base + 5000, DistinctID: "u2", ID: g.id(0xaaaaaaaa), Props: props("color", `"red"`)})
	g.add(analytics.Record{Kind: set, TS: base + 5000, DistinctID: "u2", ID: g.id(0xbbbbbbbb), Props: props("color", `"blue"`)})
	g.add(analytics.Record{Kind: analytics.KindPeopleSetOnce, TS: base + 5000, DistinctID: "u2", ID: g.id(0xcccccccc), Props: props("src", `"c"`)})
	g.add(analytics.Record{Kind: analytics.KindPeopleSetOnce, TS: base + 5000, DistinctID: "u2", ID: g.id(0x11111111), Props: props("src", `"1"`)})
	// Anonymous props stay on the anonymous id; two anon ids → one person.
	g.add(analytics.Record{Kind: set, TS: base + 400, DistinctID: "anon-1", Props: props("theme", `"dark"`)})
	g.add(analytics.Record{Kind: analytics.KindIdentify, TS: base + 900, DistinctID: "u3", AnonID: "anon-1"})
	g.add(analytics.Record{Kind: analytics.KindIdentify, TS: base + 950, DistinctID: "u3", AnonID: "anon-2"})
	// One anon id identified as two people: the smaller (ts, id) wins.
	g.add(analytics.Record{Kind: analytics.KindIdentify, TS: base + 7000, DistinctID: "u4", AnonID: "anon-3"})
	g.add(analytics.Record{Kind: analytics.KindIdentify, TS: base + 6000, DistinctID: "u5", AnonID: "anon-3"})
	g.add(analytics.Record{Kind: analytics.KindIdentify, TS: base + 6000, DistinctID: "u6", AnonID: "anon-4", ID: g.id(0xffffffff)})
	g.add(analytics.Record{Kind: analytics.KindIdentify, TS: base + 6000, DistinctID: "u7", AnonID: "anon-4", ID: g.id(0x00000001)})
	// identify of an id to itself: nothing.
	g.add(analytics.Record{Kind: analytics.KindIdentify, TS: base + 6000, DistinctID: "u8", AnonID: "u8"})
	// sdk_stats, accumulated once per record id.
	for i := 0; i < 6; i++ {
		g.add(analytics.Record{Kind: analytics.KindSDKStats, TS: base + int64(i)*3_600_000*5, Dropped: map[string]int64{"queue_full": 3, "too_large": int64(i)}})
	}
	// Events: skipped by this consumer.
	for i := 0; i < 20; i++ {
		g.add(analytics.Record{Kind: analytics.KindTrack, TS: base + int64(i), Name: "open", DistinctID: "u1", Props: props("x", `1`)})
	}
	// Random filler: 5 users, 6 keys, a 10 ms ts range so ties are common.
	r := rand.New(rand.NewPCG(7, 7))
	keys := []string{"k0", "k1", "k2", "k3", "k4", "k5"}
	kinds := []analytics.Kind{set, analytics.KindPeopleSetOnce, analytics.KindPeopleUnset, analytics.KindIdentify}
	for i := 0; i < 200; i++ {
		rec := analytics.Record{Kind: kinds[r.IntN(len(kinds))], TS: base + 10_000 + r.Int64N(10), DistinctID: fmt.Sprintf("r%d", r.IntN(5)), ID: g.id(r.Uint32())}
		switch rec.Kind {
		case analytics.KindPeopleUnset:
			rec.UnsetKeys = []string{keys[r.IntN(len(keys))]}
		case analytics.KindIdentify:
			rec.AnonID = fmt.Sprintf("ranon-%d", r.IntN(4))
		default:
			p := map[string]json.RawMessage{}
			for _, k := range keys[:1+r.IntN(3)] {
				p[k] = json.RawMessage(fmt.Sprintf(`{"n":%d,"s":"v%d"}`, i, i))
			}
			rec.Props = p
		}
		g.add(rec)
	}
	return g.recs
}

func truncate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE profiles, aliases, ingest_counters, sdk_stats_seen`); err != nil {
		t.Fatal(err)
	}
}

// dump returns the full content of the four tables (minus updated_at /
// created_at, which are wall-clock) as text, and its SHA-256.
func dump(t *testing.T, pool *pgxpool.Pool) (string, string) {
	t.Helper()
	var s string
	err := pool.QueryRow(context.Background(), `
SELECT coalesce((SELECT string_agg(format('P|%s|%s|%s|%s|%s|%s', project_id, distinct_id, props::text, props_ts::text,
                    (extract(epoch FROM first_seen) * 1000)::bigint, (extract(epoch FROM last_seen) * 1000)::bigint), E'\n'
                    ORDER BY project_id, distinct_id COLLATE "C") FROM profiles), '')
 || E'\n' || coalesce((SELECT string_agg(format('A|%s|%s|%s|%s|%s', project_id, anon_id, distinct_id,
                    (extract(epoch FROM ts) * 1000)::bigint, record_id), E'\n'
                    ORDER BY project_id, anon_id COLLATE "C") FROM aliases), '')
 || E'\n' || coalesce((SELECT string_agg(format('C|%s|%s|%s|%s|%s', project_id, day, kind, reason, n), E'\n'
                    ORDER BY project_id, day, kind, reason COLLATE "C") FROM ingest_counters), '')`).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte(s))
	return s, hex.EncodeToString(h[:])
}

func applyChunks(t *testing.T, a *Applier, r *rand.Rand, seq []analytics.Record) int {
	t.Helper()
	batches := 0
	for len(seq) > 0 {
		n := 1 + r.IntN(min(len(seq), 80))
		if err := a.Apply(context.Background(), seq[:n]); err != nil {
			t.Fatalf("apply: %v", err)
		}
		seq = seq[n:]
		batches++
	}
	return batches
}

// TestReplayOrderIndependent is the M1-3 acceptance test: the same records,
// shuffled with 30 % duplicated and cut into random batches, give the same
// profiles / aliases / ingest_counters byte for byte, 100 times.
func TestReplayOrderIndependent(t *testing.T) {
	pool, project := setupPG(t)
	recs := fixture(project)
	a := NewApplier(ApplierOptions{PG: pool})
	r := rand.New(rand.NewPCG(20261127, 13))

	// Reference run: records in their natural order, once.
	if err := a.Apply(context.Background(), recs); err != nil {
		t.Fatal(err)
	}
	wantText, want := dump(t, pool)
	checkFixture(t, pool, project, recs)

	const rounds = 100
	totalBatches, totalApplied := 0, 0
	for round := 0; round < rounds; round++ {
		truncate(t, pool)
		seq := append([]analytics.Record(nil), recs...)
		for _, rec := range recs {
			if r.IntN(10) < 3 {
				seq = append(seq, rec)
			}
		}
		r.Shuffle(len(seq), func(i, j int) { seq[i], seq[j] = seq[j], seq[i] })
		totalApplied += len(seq)
		totalBatches += applyChunks(t, a, r, seq)
		gotText, got := dump(t, pool)
		if got != want {
			t.Fatalf("round %d: dump differs\n got:\n%s\nwant:\n%s", round, gotText, wantText)
		}
		// Replaying everything once more (a crash before Commit) changes nothing,
		// sdk_stats included.
		if err := a.Apply(context.Background(), recs); err != nil {
			t.Fatal(err)
		}
		if _, again := dump(t, pool); again != want {
			t.Fatalf("round %d: full replay changed the tables", round)
		}
	}
	t.Logf("records=%d rounds=%d applied=%d (incl. 30%% dups) batches=%d; every round sha256(profiles|aliases|ingest_counters)=%s (%d bytes)",
		len(recs), rounds, totalApplied, totalBatches, want[:16], len(wantText))
}

// TestTombstonesOrderIndependent (M6-1): with deleted_users rows present,
// any shuffle / duplication / batching of the fixture gives exactly what
// applying only the records after each deletion gives with no tombstones
// at all: older operations and identifies are dropped, later ones start a
// fresh profile (first_seen after the deletion).
func TestTombstonesOrderIndependent(t *testing.T) {
	pool, project := setupPG(t)
	ctx := context.Background()
	recs := fixture(project)
	deleted := map[string]int64{"u1": base + 2000, "anon-1": base + 2000, "u4": base + 9000, "r1": base + 10_005}
	tomb := privacy.Tombstones{}
	for id, at := range deleted {
		tomb[privacy.Key{Project: project, ID: id}] = at
	}
	var kept []analytics.Record
	for _, r := range recs {
		people := r.Kind != analytics.KindTrack && r.Kind != analytics.KindSDKStats
		if people && (tomb.Suppressed(privacy.Key{Project: project, ID: r.DistinctID}, r.TS) ||
			r.Kind == analytics.KindIdentify && tomb.Suppressed(privacy.Key{Project: project, ID: r.AnonID}, r.TS)) {
			continue
		}
		kept = append(kept, r)
	}
	if len(kept) == len(recs) {
		t.Fatal("fixture: nothing suppressed")
	}
	a := NewApplier(ApplierOptions{PG: pool})
	if err := a.Apply(ctx, kept); err != nil {
		t.Fatal(err)
	}
	wantText, want := dump(t, pool)
	var u1First time.Time
	if err := pool.QueryRow(ctx, `SELECT first_seen FROM profiles WHERE project_id = $1 AND distinct_id = 'u1'`, project).Scan(&u1First); err != nil {
		t.Fatal(err)
	}
	if u1First.UnixMilli() <= deleted["u1"] {
		t.Fatalf("u1 first_seen %d not after the deletion", u1First.UnixMilli())
	}

	for id, at := range deleted {
		if _, err := pool.Exec(ctx, `INSERT INTO deleted_users (project_id, id_sha256, deleted_at) VALUES ($1, $2, $3)`,
			project, privacy.IDHash(id), time.UnixMilli(at)); err != nil {
			t.Fatal(err)
		}
	}
	r := rand.New(rand.NewPCG(20261128, 6))
	for round := 0; round < 20; round++ {
		truncate(t, pool)
		seq := append([]analytics.Record(nil), recs...)
		for _, rec := range recs {
			if r.IntN(10) < 3 {
				seq = append(seq, rec)
			}
		}
		r.Shuffle(len(seq), func(i, j int) { seq[i], seq[j] = seq[j], seq[i] })
		applyChunks(t, a, r, seq)
		if gotText, got := dump(t, pool); got != want {
			t.Fatalf("round %d: dump differs\n got:\n%s\nwant:\n%s", round, gotText, wantText)
		}
	}
}

// checkFixture asserts the scripted outcomes and that the database equals
// the pure Merge of every record.
func checkFixture(t *testing.T, pool *pgxpool.Pool, project int64, recs []analytics.Record) {
	t.Helper()
	ctx := context.Background()
	byID := map[string][]Op{}
	for _, rec := range recs {
		if ops := Ops(rec); len(ops) > 0 {
			byID[rec.DistinctID] = append(byID[rec.DistinctID], ops...)
		}
	}
	rows, err := pool.Query(ctx, `SELECT distinct_id, props::text, props_ts::text, first_seen, last_seen FROM profiles WHERE project_id = $1`, project)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]State{}
	for rows.Next() {
		var (
			id, p, ts string
			f, l      time.Time
			s         State
		)
		if err := rows.Scan(&id, &p, &ts, &f, &l); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(p), &s.Props)
		_ = json.Unmarshal([]byte(ts), &s.Stamps)
		s.FirstSeen, s.LastSeen = f.UnixMilli(), l.UnixMilli()
		got[id] = s
	}
	if len(got) != len(byID) {
		t.Fatalf("profiles rows = %d, want %d (one per id with people ops or identify target)", len(got), len(byID))
	}
	for id, ops := range byID {
		want, _ := Merge(State{}, ops...)
		g := got[id]
		if g.FirstSeen != want.FirstSeen || g.LastSeen != want.LastSeen || !jsonEqual(g.Props, want.Props) || fmt.Sprint(g.Stamps) != fmt.Sprint(want.Stamps) {
			t.Fatalf("profile %s:\n db   %+v\n pure %+v", id, g, want)
		}
	}
	str := func(id, key string) string { return string(got[id].Props[key]) }
	for _, c := range [][3]string{
		{"u1", "plan", `"pro"`}, {"u1", "first_seen_at", `"A"`}, {"u1", "lang", `"ja"`}, {"u1", "vip", ``},
		{"u2", "color", `"blue"`}, {"u2", "src", `"1"`}, {"anon-1", "theme", `"dark"`},
	} {
		if got := str(c[0], c[1]); got != c[2] {
			t.Errorf("%s.%s = %s, want %s", c[0], c[1], got, c[2])
		}
	}
	if st := got["u1"].Stamps["vip"]; st.K != OpUnset {
		t.Errorf("u1.vip tombstone = %+v", st)
	}
	for _, c := range [][2]string{{"anon-1", "u3"}, {"anon-2", "u3"}, {"anon-3", "u5"}, {"anon-4", "u7"}} {
		var d string
		if err := pool.QueryRow(ctx, `SELECT distinct_id FROM aliases WHERE project_id = $1 AND anon_id = $2`, project, c[0]).Scan(&d); err != nil || d != c[1] {
			t.Errorf("alias %s = %q (%v), want %s", c[0], d, err, c[1])
		}
	}
	var n int64
	if err := pool.QueryRow(ctx, `SELECT sum(n) FROM ingest_counters WHERE kind = 'sdk_dropped'`).Scan(&n); err != nil || n != 6*3+(0+1+2+3+4+5) {
		t.Errorf("sdk_dropped total = %d (%v), want 33", n, err)
	}
	if _, ok := got["u8"]; ok {
		t.Error("identify of an id to itself created a profile")
	}
}

func jsonEqual(a, b map[string]json.RawMessage) bool {
	norm := func(m map[string]json.RawMessage) string {
		var v any
		raw, _ := json.Marshal(m)
		_ = json.Unmarshal(raw, &v)
		out, _ := json.Marshal(v)
		return string(out)
	}
	return norm(a) == norm(b)
}

// TestConcurrentAppliers: two appliers hammer the same people at once; no
// update is lost (rows locked in key order, no deadlock).
func TestConcurrentAppliers(t *testing.T) {
	pool, project := setupPG(t)
	r := rand.New(rand.NewPCG(1, 2))
	g := &recGen{project: project}
	for i := 0; i < 400; i++ {
		k := analytics.KindPeopleSet
		if i%4 == 0 {
			k = analytics.KindPeopleSetOnce
		}
		who := []string{"c1", "c2"}[r.IntN(2)]
		g.add(analytics.Record{Kind: k, TS: base + r.Int64N(50), DistinctID: who, ID: g.id(r.Uint32()),
			Props: props(fmt.Sprintf("k%d", r.IntN(40)), fmt.Sprintf("%d", i))})
	}
	byID := map[string][]Op{}
	for _, rec := range g.recs {
		byID[rec.DistinctID] = append(byID[rec.DistinctID], Ops(rec)...)
	}
	a1, a2 := NewApplier(ApplierOptions{PG: pool}), NewApplier(ApplierOptions{PG: pool})
	for round := 0; round < 5; round++ {
		truncate(t, pool)
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for w, a := range []*Applier{a1, a2} {
			var mine []analytics.Record
			for i, rec := range g.recs {
				if i%2 == w {
					mine = append(mine, rec)
				}
			}
			rr := rand.New(rand.NewPCG(uint64(round), uint64(w)))
			rr.Shuffle(len(mine), func(i, j int) { mine[i], mine[j] = mine[j], mine[i] })
			wg.Add(1)
			go func() {
				defer wg.Done()
				for len(mine) > 0 {
					n := min(len(mine), 1+rr.IntN(4))
					if err := a.Apply(context.Background(), mine[:n]); err != nil {
						errs <- err
						return
					}
					mine = mine[n:]
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("round %d: %v", round, err)
		}
		for id, ops := range byID {
			want, _ := Merge(State{}, ops...)
			var p, ts string
			if err := pool.QueryRow(context.Background(), `SELECT props::text, props_ts::text FROM profiles WHERE project_id = $1 AND distinct_id = $2`, project, id).Scan(&p, &ts); err != nil {
				t.Fatal(err)
			}
			var gp map[string]json.RawMessage
			var gs map[string]Stamp
			_ = json.Unmarshal([]byte(p), &gp)
			_ = json.Unmarshal([]byte(ts), &gs)
			if !jsonEqual(gp, want.Props) || fmt.Sprint(gs) != fmt.Sprint(want.Stamps) {
				t.Fatalf("round %d %s: lost update\n db   %s\n pure %v", round, id, p, want.Props)
			}
		}
	}
}

func encodeAll(t *testing.T, recs []analytics.Record) [][]byte {
	t.Helper()
	out := make([][]byte, len(recs))
	for i, r := range recs {
		b, err := analytics.Encode(r)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = b
	}
	return out
}

func openSpool(t *testing.T) *spool.Spool {
	t.Helper()
	opts := spool.DefaultOptions()
	opts.Consumers = []string{"people"}
	opts.CleanupInterval = 0
	opts.Sync = spool.SyncPlain
	sp, err := spool.Open(t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sp.Close() })
	return sp
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, q string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestFailedTxKeepsCheckpoint: while the transaction fails, nothing is
// committed in Postgres and the checkpoint does not move; once it succeeds
// the checkpoint jumps to the end. Records of an unknown project and track
// records don't stall the consumer.
func TestFailedTxKeepsCheckpoint(t *testing.T) {
	pool, project := setupPG(t)
	sp := openSpool(t)
	recs := fixture(project)
	recs = append(recs, analytics.Record{V: 1, Kind: analytics.KindPeopleSet, ProjectID: 999999, ID: "99999999-0000-4000-8000-000000000000",
		TS: base, DistinctID: "ghost", Props: props("a", `1`)})
	last, err := sp.Append(context.Background(), encodeAll(t, recs)...)
	if err != nil {
		t.Fatal(err)
	}
	c := sp.Consumer("people")
	a := NewApplier(ApplierOptions{PG: pool, Consumer: c, BatchWait: 20 * time.Millisecond, MaxBackoff: 20 * time.Millisecond})
	var failing atomic.Bool
	var attempts atomic.Int32
	failing.Store(true)
	a.beforeCommit = func(context.Context, pgx.Tx) error {
		attempts.Add(1)
		if failing.Load() {
			return errors.New("injected failure")
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	waitFor(t, "3 failed attempts", func() bool { return attempts.Load() >= 3 })
	if got := c.Committed().Seq; got != 0 {
		t.Fatalf("checkpoint moved to %d while the transaction fails", got)
	}
	if n := count(t, pool, `SELECT count(*) FROM profiles`); n != 0 {
		t.Fatalf("%d profiles visible from a failed transaction", n)
	}
	failing.Store(false)
	waitFor(t, "checkpoint at the end", func() bool { return c.Committed().Seq == last.Seq })
	if n := count(t, pool, `SELECT count(*) FROM profiles`); n == 0 {
		t.Fatal("no profiles after the transaction succeeded")
	}
	if n := count(t, pool, `SELECT count(*) FROM profiles WHERE distinct_id = 'ghost'`); n != 0 {
		t.Fatal("record of an unknown project was written")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v", err)
	}
	t.Logf("failed attempts=%d checkpoint stayed 0, then committed seq %d", attempts.Load()-1, last.Seq)
}

func TestPruneSeen(t *testing.T) {
	pool, project := setupPG(t)
	a := NewApplier(ApplierOptions{PG: pool, SeenRetention: time.Hour})
	rec := analytics.Record{V: 1, Kind: analytics.KindSDKStats, ProjectID: project, ID: "12345678-0000-4000-8000-000000000000", TS: base, Dropped: map[string]int64{"queue_full": 2}}
	if err := a.Apply(context.Background(), []analytics.Record{rec}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE sdk_stats_seen SET seen_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	if err := a.PruneSeen(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM sdk_stats_seen`); n != 0 {
		t.Fatalf("%d seen ids left after prune", n)
	}
}
