package analytics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeDB records upserts; err decides the error per project.
type fakeDB struct {
	mu   sync.Mutex
	rows map[string]int64
	err  func(project int64) error
}

func (f *fakeDB) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	if f.err != nil {
		if err := f.err(args[0].(int64)); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rows == nil {
		f.rows = map[string]int64{}
	}
	f.rows[fmt.Sprint(args[0], "/", args[1], "/", args[2])] += args[3].(int64)
	return pgconn.CommandTag{}, nil
}

func TestRejectedCountedOnlyOn200(t *testing.T) {
	e := newEnv(t, func(so *spool.Options, _ *Options) { so.MaxBytes = 2048; so.SegmentSize = 2048 })
	bad := `{"t":"nope"}`
	body := ndjson(track(1, ""), bad, bad, `{"t":"track","id":"x","ts":1,"n":"a","d":"b"}`)
	if w := e.post(t, req{body: body}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	for i := 0; i < 30; i++ { // fill the queue; the 503 retries must not count
		if w := e.post(t, req{body: body}); w.Code == 503 {
			break
		}
	}
	got := e.h.Rejected()
	var unknown, badID int64
	for _, c := range got {
		if c.ProjectID != projectID {
			t.Errorf("project %d", c.ProjectID)
		}
		switch c.Reason {
		case api.RejectUnknownType:
			unknown = c.N
		case api.RejectBadID:
			badID = c.N
		}
	}
	ok := e.sp.Stats().LastSeq // one stored record per 200
	if unknown != 2*int64(ok) || badID != int64(ok) {
		t.Fatalf("unknown %d bad_id %d after %d accepted batches", unknown, badID, ok)
	}
}

// TestAcceptedCounted: every record a 200 batch put into the queue counts
// once under batch_accepted; refused batches (503) count nothing.
func TestAcceptedCounted(t *testing.T) {
	e := newEnv(t, func(so *spool.Options, _ *Options) { so.MaxBytes = 2048; so.SegmentSize = 2048 })
	body := ndjson(track(1, ""), track(2, ""), `{"t":"nope"}`)
	var oks int64
	for i := 0; i < 30; i++ {
		w := e.post(t, req{body: body})
		if w.Code == 503 {
			break
		}
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		oks++
	}
	day := utcDay(testNow.UnixMilli())
	e.h.counters.mu.Lock()
	got := e.h.counters.pending[dayKey{projectID, day, kindAccepted, "records"}]
	e.h.counters.mu.Unlock()
	if want := int64(e.sp.Stats().LastSeq); got != want || got != 2*oks {
		t.Fatalf("accepted %d, queue has %d records after %d batches", got, want, oks)
	}
	db := &fakeDB{}
	if err := e.h.counters.flush(context.Background(), db, discard); err != nil {
		t.Fatal(err)
	}
	if db.rows[fmt.Sprint(projectID, "/", day, "/records")] != got {
		t.Fatalf("rows %v", db.rows)
	}
}

func TestCountersFlush(t *testing.T) {
	day := utcDay(testNow.UnixMilli())
	c := newCounters()
	c.add(1, day, []api.Rejection{{Reason: api.RejectBadID}, {Reason: api.RejectBadID}, {Reason: api.RejectTooLarge}})
	c.add(2, day, []api.Rejection{{Reason: api.RejectBadID}})
	c.add(99, day, []api.Rejection{{Reason: api.RejectBadID}}) // project not in Postgres

	down := true
	db := &fakeDB{err: func(p int64) error {
		if down {
			return errors.New("dial tcp: connection refused")
		}
		if p == 99 {
			return &pgconn.PgError{Code: "23503"}
		}
		return nil
	}}
	if err := c.flush(context.Background(), db, discard); err == nil {
		t.Fatal("want error while down")
	}
	if len(db.rows) != 0 || len(c.pending) != 4 {
		t.Fatalf("down: rows %v pending %v", db.rows, c.pending)
	}
	c.add(1, day, []api.Rejection{{Reason: api.RejectBadID}}) // more arrives meanwhile
	down = false
	if err := c.flush(context.Background(), db, discard); err != nil {
		t.Fatalf("FK-dropped row must not fail the flush: %v", err)
	}
	want := map[string]int64{
		fmt.Sprint(1, "/", day, "/", "bad_id"): 3, fmt.Sprint(1, "/", day, "/", "too_large"): 1, fmt.Sprint(2, "/", day, "/", "bad_id"): 1,
	}
	if fmt.Sprint(db.rows) != fmt.Sprint(want) {
		t.Fatalf("rows %v, want %v", db.rows, want)
	}
	if len(c.pending) != 0 {
		t.Fatalf("pending %v (FK-refused row must be dropped)", c.pending)
	}
	if snap := c.snapshot(); fmt.Sprint(snap) != "[{1 bad_id 3} {1 too_large 1} {2 bad_id 1} {99 bad_id 1}]" {
		t.Fatalf("snapshot %v", snap)
	}
}

func TestCountersPostgres(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ('DEMO')`); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name) VALUES ('demo', 'DEMO', 'demo') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	day := utcDay(testNow.UnixMilli())
	c := newCounters()
	for i := 0; i < 2; i++ {
		c.add(id, day, []api.Rejection{{Reason: api.RejectBadID}, {Reason: api.RejectBadID}})
		c.add(id+1000, day, []api.Rejection{{Reason: api.RejectBadID}}) // FK violation → dropped
		_ = c.flush(ctx, pool, discard)
	}
	var n int64
	if err := pool.QueryRow(ctx, `SELECT n FROM ingest_counters WHERE project_id = $1 AND day = $2 AND kind = 'rejected' AND reason = 'bad_id'`,
		id, day).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 4 || len(c.pending) != 0 {
		t.Fatalf("n %d pending %v", n, c.pending)
	}
}

func TestRunFinalFlush(t *testing.T) {
	db := &fakeDB{}
	h := New(Options{Keys: fakeKeys{}, PG: db, Log: discard, FlushEvery: time.Hour, RatePerSec: -1})
	h.counters.add(5, "2026-11-27", []api.Rejection{{Reason: api.RejectBadID}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- h.Run(ctx) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if db.rows["5/2026-11-27/bad_id"] != 1 {
		t.Fatalf("rows %v", db.rows)
	}
}
