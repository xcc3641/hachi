package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/testutil"
)

func migratedCH(t *testing.T) driver.Conn {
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
		t.Fatal(err)
	}
	return conn
}

func addProject(t *testing.T, pool *pgxpool.Pool, slug, prefix, name string) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ($1)`, prefix); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name) VALUES ($1, $2, $3) RETURNING id`,
		slug, prefix, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// want is the expected export of a set of inserted rows: per Tokyo day, per
// event_id the earliest ts, ties → newest received_at; Mixpanel imports out.
func want(rows []ch.EventRow, names map[int64]string) map[string][]eventVals {
	best := map[string]map[string]ch.EventRow{}
	for _, r := range rows {
		if r.ImportSource == "mixpanel" {
			continue
		}
		d := DayOf(r.TS).String()
		if best[d] == nil {
			best[d] = map[string]ch.EventRow{}
		}
		cur, ok := best[d][r.EventID]
		if !ok || r.TS.Before(cur.TS) || (r.TS.Equal(cur.TS) && r.ReceivedAt.After(cur.ReceivedAt)) {
			best[d][r.EventID] = r
		}
	}
	out := map[string][]eventVals{}
	for d, m := range best {
		day, _ := ParseDay(d)
		for _, r := range m {
			props := normJSON(r.Props)
			out[d] = append(out[d], eventVals{date: day.Epoch(), time: r.TS.UnixMilli(), projectID: r.ProjectID,
				projectName: projectName(names, r.ProjectID), distinctID: r.DistinctID, name: r.Name, props: props,
				id: r.EventID, session: r.SessionID, plat: r.Platform, appVersion: r.AppVersion})
		}
		sort.Slice(out[d], func(i, j int) bool {
			a, b := out[d][i], out[d][j]
			return a.time < b.time || (a.time == b.time && a.id < b.id)
		})
	}
	return out
}

// normJSON re-encodes a JSON object with sorted keys (ClickHouse's
// toJSONString sorts them too), so props compare by content.
func normJSON(s string) string {
	if s == "" {
		return "{}"
	}
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return "invalid:" + s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func readEvents(t *testing.T, path string) []eventVals {
	t.Helper()
	rows, err := parquet.ReadFile[eventRow](path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	out := make([]eventVals, len(rows))
	for i, r := range rows {
		for _, p := range []any{r.Date, r.Time, r.ProjectID, r.ProjectName, r.DistinctID, r.EventName, r.Properties,
			r.EventID, r.SessionID, r.Platform, r.AppVersion} {
			if reflect.ValueOf(p).IsNil() {
				t.Fatalf("%s row %d: null column", path, i)
			}
		}
		out[i] = eventVals{*r.Date, *r.Time, *r.ProjectID, *r.ProjectName, *r.DistinctID, *r.EventName, normJSON(*r.Properties),
			*r.EventID, *r.SessionID, *r.Platform, *r.AppVersion}
	}
	return out
}

func TestEventsExport(t *testing.T) {
	ctx := context.Background()
	conn := migratedCH(t)
	pool := migratedPG(t)
	coco := addProject(t, pool, "clipapp", "CLIPAPP", "ClipApp")
	tide := addProject(t, pool, "tide", "TIDE", "Tide")
	names := map[int64]string{coco: "ClipApp", tide: "Tide"}

	jst := func(s string) time.Time { return at(t, s+"+09:00") }
	recv := jst("2026-11-27T01:00:00")
	var rows []ch.EventRow
	ev := func(id, ts string, pid int64, props string) ch.EventRow {
		return ch.EventRow{ProjectID: pid, EventID: id, TS: jst(ts), ClientTS: jst(ts), ReceivedAt: recv,
			Name: "app_open", DistinctID: "u-" + id[:4], SessionID: "s1", Platform: "ios", AppVersion: "1.5.1", Props: props}
	}
	// 4 Tokyo days (23–26), 40 events each, spread over the day, both projects.
	for d := 23; d <= 26; d++ {
		for i := 0; i < 40; i++ {
			ts := fmt.Sprintf("2026-11-%02dT%02d:%02d:%02d.%03d", d, i*24/40, i%60, i%60, i)
			pid := coco
			if i%3 == 0 {
				pid = tide
			}
			rows = append(rows, ev(uuid.NewString(), ts, pid, fmt.Sprintf(`{"i":%d,"screen":"home","nested":{"a":true}}`, i)))
		}
	}
	// Day edges: 23:59:59.999 JST belongs to the 24th, 00:00:00.000 to the 25th.
	edgeA, edgeB := uuid.NewString(), uuid.NewString()
	rows = append(rows, ev(edgeA, "2026-11-24T23:59:59.999", coco, `{"edge":"late"}`))
	rows = append(rows, ev(edgeB, "2026-11-25T00:00:00.000", coco, `{"edge":"early"}`))
	// Resend: same id and ts, newer delivery with different props wins.
	dup := uuid.NewString()
	r1 := ev(dup, "2026-11-25T12:00:00", coco, `{"v":1}`)
	r2 := r1
	r2.ReceivedAt, r2.Props = recv.Add(time.Minute), `{"v":2}`
	// Same id, different ts in the same day (other end of the day): earliest kept.
	cross := uuid.NewString()
	c1 := ev(cross, "2026-11-26T01:00:00", coco, `{"c":1}`)
	c2 := ev(cross, "2026-11-26T22:00:00", coco, `{"c":2}`)
	// Mixpanel history import: excluded.
	mp := ev(uuid.NewString(), "2026-11-25T08:00:00", coco, `{"mp":true}`)
	mp.ImportSource = "mixpanel"
	// Insert originals and duplicates in separate parts so they are not merged.
	if err := ch.InsertEvents(ctx, conn, append(rows, r1, c1, mp)); err != nil {
		t.Fatal(err)
	}
	if err := ch.InsertEvents(ctx, conn, []ch.EventRow{r2, c2}); err != nil {
		t.Fatal(err)
	}
	all := append(append([]ch.EventRow{}, rows...), r1, r2, c1, c2, mp)

	dir := t.TempDir()
	now := jst("2026-11-27T10:00:00")
	x := NewEventsExporter(EventsOptions{CH: conn, PG: pool, Dir: dir, ShardRows: 7, RowGroupRows: 16,
		Now: func() time.Time { return now }})

	res, err := x.Export(ctx, DaysEnding(Day{2026, 11, 26}, 4))
	if err != nil {
		t.Fatal(err)
	}
	exp := want(all, names)
	for _, r := range res {
		got := readEvents(t, r.File)
		if !reflect.DeepEqual(got, exp[r.Day]) {
			t.Errorf("%s: %d rows, want %d\n got %+v\nwant %+v", r.Day, len(got), len(exp[r.Day]), got, exp[r.Day])
		}
		if r.Rows != int64(len(got)) || r.Shards < 2 {
			t.Errorf("%s: result %+v", r.Day, r)
		}
		// Row count = ClickHouse count(DISTINCT event_id) of the same Tokyo day.
		var n uint64
		qctx := clickhouse.Context(ctx, clickhouse.WithParameters(clickhouse.Parameters{"d": r.Day}))
		if err := conn.QueryRow(qctx, `SELECT count(DISTINCT event_id) FROM events
WHERE toDate(ts, 'Asia/Tokyo') = toDate({d:String}) AND import_source != 'mixpanel'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if int64(n) != r.Rows {
			t.Errorf("%s: file %d rows, ClickHouse distinct %d", r.Day, r.Rows, n)
		}
	}
	if len(exp["2026-11-24"]) != 41 || len(exp["2026-11-25"]) != 42 || len(exp["2026-11-26"]) != 41 {
		t.Fatalf("fixture: %d %d %d", len(exp["2026-11-24"]), len(exp["2026-11-25"]), len(exp["2026-11-26"]))
	}
	// Spot checks on the rules themselves.
	for _, v := range readEvents(t, filepath.Join(dir, "raw_2026-11-25.parquet")) {
		if v.id == dup && v.props != `{"v":2}` {
			t.Errorf("resend: kept %s", v.props)
		}
		if strings.Contains(v.props, "mp") {
			t.Error("mixpanel import exported")
		}
		if v.id == edgeA {
			t.Error("23:59:59.999 landed in the next day")
		}
	}
	for _, v := range readEvents(t, filepath.Join(dir, "raw_2026-11-26.parquet")) {
		if v.id == cross && v.props != `{"c":1}` {
			t.Errorf("cross-slice duplicate: kept %s", v.props)
		}
	}

	// Rerun: content equal.
	before := map[string][]eventVals{}
	for _, r := range res {
		before[r.Day] = readEvents(t, r.File)
	}
	if _, err := x.Export(ctx, DaysEnding(Day{2026, 11, 26}, 4)); err != nil {
		t.Fatal(err)
	}
	for d, b := range before {
		if got := readEvents(t, filepath.Join(dir, "raw_"+d+".parquet")); !reflect.DeepEqual(got, b) {
			t.Errorf("%s changed on rerun", d)
		}
	}

	// Late event for the 25th; the job window (24–26) picks it up, the 23rd is untouched.
	old := filepath.Join(dir, "raw_2026-11-23.parquet")
	st0, err := os.Stat(old)
	if err != nil {
		t.Fatal(err)
	}
	late := ev(uuid.NewString(), "2026-11-25T18:00:00", coco, `{"late":true}`)
	if err := ch.InsertEvents(ctx, conn, []ch.EventRow{late}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := x.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readEvents(t, filepath.Join(dir, "raw_2026-11-25.parquet")); len(got) != len(before["2026-11-25"])+1 {
		t.Errorf("late event: %d rows, want %d", len(got), len(before["2026-11-25"])+1)
	}
	if st1, _ := os.Stat(old); !st1.ModTime().Equal(st0.ModTime()) {
		t.Error("day outside the window rewritten")
	}
	if _, err := os.Stat(filepath.Join(dir, "raw_2026-11-27.parquet")); !errors.Is(err, os.ErrNotExist) {
		t.Error("today exported without Today")
	}

	// Manifest lists every file with its row count.
	m, err := ReadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 4 || m.Files["raw_2026-11-25.parquet"].Rows != int64(len(before["2026-11-25"])+1) || m.UpdatedMs != now.UnixMilli() {
		t.Errorf("manifest %+v", m)
	}

	// An empty day still gets a (zero-row) file, like the lake's Mixpanel files.
	r, err := x.ExportDay(ctx, Day{2026, 10, 1}, names)
	if err != nil || r.Rows != 0 {
		t.Fatalf("empty day: %+v %v", r, err)
	}
	if got := readEvents(t, r.File); len(got) != 0 {
		t.Errorf("empty day: %d rows", len(got))
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), tmpMarker) {
			t.Errorf("leftover %s", e.Name())
		}
	}
}

// Cancelling mid-export leaves the previous complete file (or none) and no
// temporary file; a reader of the old file is unaffected.
func TestEventsExportCancel(t *testing.T) {
	ctx := context.Background()
	conn := migratedCH(t)
	pool := migratedPG(t)
	addProject(t, pool, "clipapp", "CLIPAPP", "ClipApp")
	day := Day{2026, 11, 25}
	var rows []ch.EventRow
	for i := 0; i < 3000; i++ {
		ts := day.Start().Add(time.Duration(i) * 28 * time.Second)
		rows = append(rows, ch.EventRow{ProjectID: 1, EventID: uuid.NewString(), TS: ts, ClientTS: ts, ReceivedAt: ts,
			Name: "e", DistinctID: "u", Props: `{"k":"` + strings.Repeat("x", 200) + `"}`})
	}
	if err := ch.InsertEvents(ctx, conn, rows); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	x := NewEventsExporter(EventsOptions{CH: conn, PG: pool, Dir: dir, ShardRows: 100, RowGroupRows: 50})
	first, err := x.Export(ctx, []Day{day})
	if err != nil {
		t.Fatal(err)
	}
	path := first[0].File
	oldRows := readEvents(t, path)

	// A reader holds the old file open across the rewrites.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()

	// Cancel after the first slice has been read.
	for _, after := range []int32{1, 5, 20} {
		cctx, cancel := context.WithCancel(ctx)
		var calls atomic.Int32
		x2 := NewEventsExporter(EventsOptions{CH: &cancelAfter{Conn: conn, n: after, calls: &calls, cancel: cancel}, PG: pool,
			Dir: dir, ShardRows: 100, RowGroupRows: 50})
		_, err := x2.Export(cctx, []Day{day})
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d queries: err %v", after, err)
		}
		if got := readEvents(t, path); !reflect.DeepEqual(got, oldRows) {
			t.Fatalf("after %d queries: target changed", after)
		}
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if strings.Contains(e.Name(), tmpMarker) {
				t.Fatalf("after %d queries: leftover %s", after, e.Name())
			}
		}
	}
	held, err := parquet.OpenFile(f, st.Size())
	if err != nil || held.NumRows() != int64(len(oldRows)) {
		t.Fatalf("open reader: %v", err)
	}

	// A leftover from a killed process is swept by the next run.
	stale := filepath.Join(dir, ".raw_2026-11-25.parquet"+tmpMarker+"dead")
	if err := os.WriteFile(stale, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := x.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Error("stale temp file not swept")
	}

	// Concurrent readers during a rewrite never see a broken file.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var readErr atomic.Value
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := parquet.ReadFile[eventRow](path); err != nil {
				readErr.Store(err)
				return
			}
		}
	}()
	for i := 0; i < 3; i++ {
		if _, err := x.Export(ctx, []Day{day}); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	if e := readErr.Load(); e != nil {
		t.Fatalf("concurrent reader: %v", e)
	}
}

// cancelAfter cancels the export's context once the export has issued n
// queries, so the cut lands in the middle of writing the file.
type cancelAfter struct {
	driver.Conn
	n      int32
	calls  *atomic.Int32
	cancel func()
}

func (c *cancelAfter) Query(ctx context.Context, q string, args ...any) (driver.Rows, error) {
	if c.calls.Add(1) > c.n {
		c.cancel()
	}
	return c.Conn.Query(ctx, q, args...)
}
