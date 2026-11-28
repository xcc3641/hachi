package crash

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/internal/symbolicate/symtest"
)

const e2eDebugID = "bd2d69fa-9445-5b64-cf77-969c7f60f110"

// TestConcurrentNewIssue: many events of one new fingerprint at once create
// one issue; many new fingerprints at once get contiguous short numbers.
func TestConcurrentNewIssue(t *testing.T) {
	r := newRig(t)
	proj, err := loadProject(t.Context(), r.pool, r.projectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.p.ensurePartition(t.Context(), r.now); err != nil {
		t.Fatal(err)
	}
	in := func(i int, fp string) eventInput {
		return eventInput{
			Project: proj, EventID: fmt.Sprintf("%032x", i+1), TS: r.now, ReceivedAt: r.now, Payload: []byte(`{}`),
			Promoted: Promoted{Level: "error", DistinctID: fmt.Sprintf("u%d", i%5)},
			Group:    grouping.Result{Fingerprint: fp, Title: "t"}, Type: "error", Now: r.now,
		}
	}
	const n = 24
	run := func(fp func(i int) string, offset int) {
		var wg sync.WaitGroup
		errs := make(chan error, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if _, err := storeEvent(t.Context(), r.pool, in(offset+i, fp(i))); err != nil {
					errs <- err
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	}
	run(func(int) string { return "same" }, 0)
	var issues, events, users int64
	if err := r.pool.QueryRow(t.Context(), `SELECT count(*), sum(event_count), sum(user_count) FROM issues`).Scan(&issues, &events, &users); err != nil {
		t.Fatal(err)
	}
	if issues != 1 || events != n || users != 5 {
		t.Fatalf("same fingerprint: %d issues, %d events, %d users", issues, events, users)
	}
	run(func(i int) string { return fmt.Sprintf("fp-%d", i) }, n)
	rows, err := r.pool.Query(t.Context(), `SELECT short_number FROM issues ORDER BY short_number`)
	if err != nil {
		t.Fatal(err)
	}
	nums, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range nums {
		if v != int64(i+1) {
			t.Fatalf("short numbers %v not contiguous", nums)
		}
	}
	if len(nums) != n+1 || r.count(`SELECT last_number FROM issue_counters`) != n+1 {
		t.Fatalf("%d issues, counter %d", len(nums), r.count(`SELECT last_number FROM issue_counters`))
	}
}

// TestRegression walks the main lifecycle paths (details are grouping's).
func TestRegression(t *testing.T) {
	ev := func(id int, release string) []byte {
		eid := fmt.Sprintf("%032x", id)
		return envelope(`{"event_id":"`+eid+`"}`, `{"type":"event"}`,
			`{"event_id":"`+eid+`","timestamp":"2026-11-27T11:00:00Z","release":"`+release+`",`+
				`"exception":{"values":[{"type":"StateError","value":"boom"}]}}`)
	}
	for _, c := range []struct {
		name      string
		resolve   string // SQL SET clause applied after the first event
		release   string // second event
		regressed bool
	}{
		{"plain resolve, any event", "status = 'resolved', resolved_at = now()", "app@1.0.0+1", true},
		{"in release 1.1.0, older event", "status = 'resolved', resolved_at = now(), resolved_in_release = 'app@1.1.0+5'", "app@1.0.0+1", false},
		{"in release 1.1.0, no release", "status = 'resolved', resolved_at = now(), resolved_in_release = 'app@1.1.0+5'", "", false},
		{"in release 1.1.0, same release", "status = 'resolved', resolved_at = now(), resolved_in_release = 'app@1.1.0+5'", "app@1.1.0+5", true},
		{"next release after 1.0.0, same", "status = 'resolved', resolved_at = now(), resolved_in_release = 'app@1.0.0+1', resolved_in_next_release = true", "app@1.0.0+1", false},
		{"next release after 1.0.0, newer", "status = 'resolved', resolved_at = now(), resolved_in_release = 'app@1.0.0+1', resolved_in_next_release = true", "app@1.0.1+2", true},
		{"unresolved stays", "status = 'unresolved'", "app@2.0.0+1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.handle(r.record(ev(1, "app@1.0.0+1")))
			if _, err := r.pool.Exec(t.Context(), `UPDATE issues SET `+c.resolve); err != nil {
				t.Fatal(err)
			}
			r.handle(r.record(ev(2, c.release)))
			var status string
			var sub *string
			var regCount int64
			if err := r.pool.QueryRow(t.Context(), `SELECT status, substatus, regression_count FROM issues`).Scan(&status, &sub, &regCount); err != nil {
				t.Fatal(err)
			}
			hist := r.count(`SELECT count(*) FROM issue_history WHERE kind = 'regressed' AND from_status = 'resolved' AND to_status = 'unresolved'`)
			got := status == "unresolved" && sub != nil && *sub == "regressed"
			if got != c.regressed || (hist == 1) != c.regressed || (regCount == 1) != c.regressed || (len(r.notes.regressions) == 1) != c.regressed {
				t.Fatalf("status=%s sub=%v count=%d history=%d notifications=%d; want regressed=%v", status, sub, regCount, hist, len(r.notes.regressions), c.regressed)
			}
			if !c.regressed && c.resolve != "status = 'unresolved'" && status != "resolved" {
				t.Fatalf("status %s, want resolved", status)
			}
			if r.count(`SELECT event_count FROM issues`) != 2 {
				t.Fatal("event not counted")
			}
		})
	}
}

func TestEventTimeAndLevels(t *testing.T) {
	recv := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		ts      string
		want    time.Time
		clamped bool
	}{
		{`"2026-11-26T10:00:00Z"`, time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC), false},
		{`null`, recv, false},
		{`"2026-12-30T00:00:00Z"`, recv, true}, // device clock in the future
		{`"2020-01-01T00:00:00Z"`, recv, true}, // before retention
		{`1795700000.5`, time.Unix(1795700000, 5e8).UTC(), false},
	} {
		ev := symtest.MustParse(t, []byte(`{"timestamp":`+c.ts+`}`))
		got, clamped := EventTime(ev, recv, DefaultRetention)
		if !got.Equal(c.want) || clamped != c.clamped {
			t.Errorf("%s → %v %v, want %v %v", c.ts, got, clamped, c.want, c.clamped)
		}
	}
	if MoreSevere("error", "fatal") != "fatal" || MoreSevere("fatal", "warning") != "fatal" || MoreSevere("info", "bogus") != "error" ||
		NormalizeLevel("WARN") != "warning" || NormalizeLevel("") != "error" {
		t.Error("level rules")
	}
}

func TestApplyEvent(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	cur := issueRow{Title: "old", Level: "warning", FirstSeen: t0, LastSeen: t0.Add(time.Hour), FirstRelease: "a@1.0", LastRelease: "a@1.1",
		EventCount: 3, Status: "unresolved"}
	d := grouping.Decision{Next: cur.state()}
	in := eventInput{TS: t0.Add(-time.Hour), Promoted: Promoted{Release: "a@0.9", Level: "fatal"}, Group: grouping.Result{Title: "new"}, Sym: SymOK}
	next := applyEvent(cur, in, d)
	if next.EventCount != 4 || !next.FirstSeen.Equal(in.TS) || next.FirstRelease != "a@0.9" || next.LastRelease != "a@1.1" ||
		next.Level != "fatal" || next.Title != "old" {
		t.Fatalf("older event: %+v", next)
	}
	in = eventInput{TS: t0.Add(2 * time.Hour), Promoted: Promoted{Release: "a@1.2", Level: "info"}, Group: grouping.Result{Title: "new"}, Sym: SymMissing}
	next = applyEvent(cur, in, d)
	if !next.LastSeen.Equal(in.TS) || next.LastRelease != "a@1.2" || next.Level != "warning" || next.Title != "old" {
		t.Fatalf("newer unreadable event: %+v", next)
	}
	in.Sym = ""
	if next = applyEvent(cur, in, d); next.Title != "new" || next.Metadata == nil {
		t.Fatalf("newer readable event keeps title %q", next.Title)
	}
}

// TestAttachments: a small attachment is stored byte for byte, an oversized
// one is dropped and counted while the event stays, a hostile file name is
// cleaned.
func TestAttachments(t *testing.T) {
	r := newRig(t)
	small := bytes.Repeat([]byte("log line\n"), 228) // ~2 KB
	big := bytes.Repeat([]byte{'x'}, 2<<20)
	const eid = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	env := envelope(`{"event_id":"`+eid+`"}`,
		`{"type":"event"}`, `{"event_id":"`+eid+`","timestamp":"2026-11-27T11:00:00Z","message":"export failed"}`,
		fmt.Sprintf(`{"type":"attachment","length":%d,"filename":"../../etc/passwd","content_type":"text/plain"}`, len(small)), string(small),
		fmt.Sprintf(`{"type":"attachment","length":%d,"filename":"big.bin"}`, len(big)), string(big))
	e := r.record(env)
	r.handle(e)
	r.handle(e) // replay: same file, same row, not counted again

	if n := r.count(`SELECT count(*) FROM crash_events WHERE event_id = $1::uuid`, eid); n != 1 {
		t.Fatalf("event rows %d", n)
	}
	list, err := r.att.ListForEvent(t.Context(), r.projectID, eid)
	if err != nil || len(list) != 1 {
		t.Fatalf("attachments %+v %v", list, err)
	}
	a := list[0]
	if a.Filename != "passwd" || a.Size != int64(len(small)) || a.ContentType != "text/plain" {
		t.Fatalf("row %+v", a)
	}
	got, err := os.ReadFile(filepath.Join(r.dir, a.RelPath))
	if err != nil || !bytes.Equal(got, small) {
		t.Fatalf("file differs (%d bytes, %v)", len(got), err)
	}
	if !strings.HasPrefix(a.RelPath, "attachments/"+testSentryProject+"/") {
		t.Fatalf("rel_path %s", a.RelPath)
	}
	if n := r.count(`SELECT n FROM ingest_counters WHERE kind = 'crash_dropped' AND reason = 'attachment_too_large'`); n != 1 {
		t.Fatalf("too large counter = %d", n)
	}
	if s := r.p.Snapshot(); s.Attachments != 2 || s.AttachmentsDropped != 2 {
		t.Fatalf("snapshot %+v", s)
	}
}

// downDB fails like an unreachable Postgres.
type downDB struct{}

func (downDB) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("dial tcp: connection refused")
}
func (downDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("dial tcp: connection refused")
}
func (downDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("dial tcp: connection refused")
}
func (downDB) QueryRow(context.Context, string, ...any) pgx.Row { return errRow{} }

type errRow struct{}

type noSym struct{}

func (noSym) Process(context.Context, debugfiles.Project, *sentryevent.Event) (symbolicate.Result, error) {
	return symbolicate.Result{}, nil
}

func (errRow) Scan(...any) error { return errors.New("dial tcp: connection refused") }

// TestPostgresDownDoesNotCommit: with Postgres unreachable the record is
// retried and the checkpoint never moves.
func TestPostgresDownDoesNotCommit(t *testing.T) {
	src := &memSource{}
	p := New(Options{DB: downDB{}, Symbolicator: noSym{}, Source: src, BackoffMin: 5 * time.Millisecond, BackoffMax: 10 * time.Millisecond})
	env := envelope(`{"event_id":"dddddddddddddddddddddddddddddddd"}`, `{"type":"event"}`, `{"event_id":"dddddddddddddddddddddddddddddddd"}`)
	r := &rig{t: t, projectID: 1, now: time.Now()}
	src.batches = [][]spool.Entry{{r.record(env)}}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := p.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if c := src.committed(); len(c) != 0 {
		t.Fatalf("committed %v while Postgres was down", c)
	}
	if s := p.Snapshot(); s.Failures < 3 || s.Poison != 0 || s.Processed != 0 {
		t.Fatalf("snapshot %+v", s)
	}
}
