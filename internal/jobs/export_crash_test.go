package jobs

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/parquet-go/parquet-go"

	"github.com/xcc3641/hachi/internal/store/pg"
)

func TestCrashExport(t *testing.T) {
	ctx := context.Background()
	pool := migratedPG(t)
	coco := addProject(t, pool, "clipapp", "CLIPAPP", "ClipApp")
	jst := func(s string) time.Time { return at(t, s+"+09:00") }
	if _, err := pg.EnsureCrashEventPartitions(ctx, pool, jst("2026-11-01T00:00:00"), jst("2026-12-31T00:00:00")); err != nil {
		t.Fatal(err)
	}
	var i1, i2 int64
	if err := pool.QueryRow(ctx, `INSERT INTO issues (project_id, short_number, title, culprit, level, status, first_seen, last_seen,
  first_release, last_release, event_count, user_count)
VALUES ($1, 12, 'StateError: Bad state', 'lib/main.dart in run', 'fatal', 'resolved', $2, $3, 'com.acme.clipapp@1.5.0+25', 'com.acme.clipapp@1.5.1+27', 7, 3)
RETURNING id`, coco, jst("2026-11-20T10:00:00"), jst("2026-11-26T09:00:00")).Scan(&i1); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO issues (project_id, short_number, title, status, substatus, first_seen, last_seen)
VALUES ($1, 3, 'NullPointerException', 'unresolved', 'regressed', $2, $2) RETURNING id`, coco, jst("2026-11-25T23:59:59.999")).Scan(&i2); err != nil {
		t.Fatal(err)
	}
	type ce struct {
		id    string
		ts    time.Time
		issue *int64
		dist  *string
	}
	u := "user-1"
	evs := []ce{
		{uuid.NewString(), jst("2026-11-24T08:00:00"), &i1, &u},
		{uuid.NewString(), jst("2026-11-25T23:59:59.999"), &i2, nil}, // last ms of the 25th
		{uuid.NewString(), jst("2026-11-26T00:00:00"), &i1, &u},      // first ms of the 26th
		{uuid.NewString(), jst("2026-11-26T12:00:00"), nil, nil},     // not grouped yet
		{uuid.NewString(), jst("2026-11-23T12:00:00"), &i1, nil},     // outside the window
	}
	for _, e := range evs {
		if _, err := pool.Exec(ctx, `INSERT INTO crash_events (project_id, event_id, ts, issue_id, release, environment, platform,
  level, distinct_id, os, device_model, symbolication, payload)
VALUES ($1, $2, $3, $4, 'com.acme.clipapp@1.5.1+27', 'production', 'flutter', 'fatal', $5, 'iOS', 'iPhone15,2', 'ok', '{"secret":"payload"}')`,
			coco, e.id, e.ts, e.issue, e.dist); err != nil {
			t.Fatal(err)
		}
	}

	root := t.TempDir()
	now := jst("2026-11-27T00:25:00")
	x := NewCrashExporter(CrashOptions{PG: pool, IssuesDir: filepath.Join(root, "issues"), EventsDir: filepath.Join(root, "crash_events"),
		Now: func() time.Time { return now }})
	if err := x.Run(ctx); err != nil {
		t.Fatal(err)
	}

	issues, err := parquet.ReadFile[issueRow](filepath.Join(root, "issues", IssuesFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 2 {
		t.Fatalf("issues %d", len(issues))
	}
	// Ordered by short number: CLIPAPP-3 then CLIPAPP-12.
	a, b := issues[0], issues[1]
	if *a.ShortID != "CLIPAPP-3" || *a.Status != "regressed" || a.Culprit != nil || a.FirstRelease != nil || *a.Level != "error" {
		t.Errorf("issue 3: %s %s culprit=%v", *a.ShortID, *a.Status, a.Culprit)
	}
	if *b.ShortID != "CLIPAPP-12" || *b.Status != "resolved" || *b.Culprit != "lib/main.dart in run" || *b.EventCount != 7 ||
		*b.UserCount != 3 || *b.LastRelease != "com.acme.clipapp@1.5.1+27" || *b.ProjectName != "ClipApp" ||
		*b.FirstSeen != jst("2026-11-20T10:00:00").UnixMilli() {
		t.Errorf("issue 12: %+v", b)
	}

	day := func(d string) []crashEventRow {
		rows, err := parquet.ReadFile[crashEventRow](filepath.Join(root, "crash_events", "raw_"+d+".parquet"))
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	ids := func(rows []crashEventRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, *r.EventID)
		}
		return out
	}
	if got := ids(day("2026-11-24")); !reflect.DeepEqual(got, []string{evs[0].id}) {
		t.Errorf("24th: %v", got)
	}
	if got := ids(day("2026-11-25")); !reflect.DeepEqual(got, []string{evs[1].id}) {
		t.Errorf("25th: %v", got)
	}
	d26 := day("2026-11-26")
	if got := ids(d26); !reflect.DeepEqual(got, []string{evs[2].id, evs[3].id}) {
		t.Errorf("26th: %v", got)
	}
	r := d26[0]
	if *r.IssueShortID != "CLIPAPP-12" || *r.DistinctID != "user-1" || *r.Symbolication != "ok" || *r.Release != "com.acme.clipapp@1.5.1+27" ||
		*r.Time != evs[2].ts.UnixMilli() || *r.Date != (Day{2026, 11, 26}).Epoch() || *r.OS != "iOS" || *r.DeviceModel != "iPhone15,2" {
		t.Errorf("row %+v", r)
	}
	if d26[1].IssueShortID != nil || d26[1].DistinctID != nil {
		t.Error("ungrouped event: want null issue_short_id and distinct_id")
	}
	if _, err := os.Stat(filepath.Join(root, "crash_events", "raw_2026-11-23.parquet")); !os.IsNotExist(err) {
		t.Error("day outside the window written")
	}
	// The schema has no payload column.
	f, err := os.Open(filepath.Join(root, "crash_events", "raw_2026-11-26.parquet"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	pf, err := parquet.OpenFile(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range pf.Schema().Columns() {
		if c[0] == "payload" {
			t.Error("payload exported")
		}
	}

	// Rerun: same content.
	before := day("2026-11-26")
	if err := x.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(day("2026-11-26"), before) {
		t.Error("rerun changed the 26th")
	}
}
