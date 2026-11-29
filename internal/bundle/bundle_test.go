package bundle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/importer"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

type instance struct {
	pool *pgxpool.Pool
	conn driver.Conn
}

// newInstance is an empty, migrated hachi (temporary databases).
func newInstance(t *testing.T) instance {
	t.Helper()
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
	return instance{pool: pool, conn: conn}
}

func (in instance) project(t *testing.T, slug string) int64 {
	t.Helper()
	ctx := context.Background()
	prefix := fmt.Sprintf("P%d", time.Now().UnixNano()%1e6)
	if _, err := in.pool.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ($1)`, prefix); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := in.pool.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, name) VALUES ($1, $2, $1) RETURNING id`,
		slug, prefix).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (in instance) count(t *testing.T, q string, args ...any) uint64 {
	t.Helper()
	var n uint64
	if err := in.conn.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// pathTypes is "key:type → rows" of a project's props.
func (in instance) pathTypes(t *testing.T, project int64) map[string]uint64 {
	t.Helper()
	rows, err := in.conn.Query(context.Background(), `SELECT concat(kv.1, ':', kv.2) AS k, count() FROM events FINAL
		ARRAY JOIN JSONAllPathsWithTypes(props) AS kv WHERE project_id = ? GROUP BY k`, project)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]uint64{}
	for rows.Next() {
		var k string
		var n uint64
		if err := rows.Scan(&k, &n); err != nil {
			t.Fatal(err)
		}
		out[k] = n
	}
	return out
}

func TestExportImport(t *testing.T) {
	ctx := context.Background()
	src, dst := newInstance(t), newInstance(t)
	// Different ids on the two sides: the slug maps them.
	_ = src.project(t, "other")
	sid := src.project(t, "clipapp")
	did := dst.project(t, "clipapp")
	if sid == did {
		t.Fatalf("want different project ids, both %d", sid)
	}

	tz := 540
	base := time.Date(2026, 11, 8, 14, 30, 0, 0, time.UTC) // Sunday 23:30 JST
	var rows []ch.EventRow
	for i := 0; i < 30; i++ {
		ts := base.Add(time.Duration(i)*13*time.Hour + time.Duration(i)*time.Millisecond) // ms matter at the range ends
		rows = append(rows, ch.EventRow{ProjectID: sid, EventID: fmt.Sprintf("0193a1b2-0000-7000-8000-%012x", i),
			TS: ts, ClientTS: ts.Add(-time.Second), ReceivedAt: ts.Add(time.Minute), Name: "app_open",
			DistinctID: fmt.Sprintf("u%d", i%4), SessionID: "s1", Platform: "ios", OS: "iOS", AppVersion: "1.2.0", Build: "7",
			TZOffset: &tz, Country: "JP",
			Props:        fmt.Sprintf(`{"n":%d,"f":%d.5,"big":9007199254740993,"b":true,"s":"2026-11-27","o":{"k":"v"},"a":[1,2]}`, i, i),
			ImportSource: "mixpanel"})
	}
	// Not exported: live rows, web rows, another project, outside the range.
	rows = append(rows,
		ch.EventRow{ProjectID: sid, EventID: "0193a1b2-0000-7000-8000-00000000f001", TS: base, ReceivedAt: base, Name: "live", DistinctID: "u1", Platform: "ios"},
		ch.EventRow{ProjectID: sid, EventID: "0193a1b2-0000-7000-8000-00000000f002", TS: base, ReceivedAt: base, Name: "pageview", DistinctID: "v1", Platform: "web", ImportSource: "umami"},
		ch.EventRow{ProjectID: sid + 100, EventID: "0193a1b2-0000-7000-8000-00000000f003", TS: base, ReceivedAt: base, Name: "x", DistinctID: "u", ImportSource: "mixpanel"},
		ch.EventRow{ProjectID: sid, EventID: "0193a1b2-0000-7000-8000-00000000f004", TS: base.AddDate(0, 1, 0), ReceivedAt: base, Name: "late", DistinctID: "u", ImportSource: "mixpanel"},
	)
	if err := ch.InsertEvents(ctx, src.conn, rows); err != nil {
		t.Fatal(err)
	}
	// A re-delivered copy: FINAL keeps one, the export must too.
	dup := rows[3]
	dup.ReceivedAt = dup.ReceivedAt.Add(time.Hour)
	if err := ch.InsertEvents(ctx, src.conn, []ch.EventRow{dup}); err != nil {
		t.Fatal(err)
	}
	if err := importer.WriteAliases(ctx, src.pool, src.conn, []importer.Alias{
		{ProjectID: sid, AnonID: "dev-1", DistinctID: "u1", TS: base, RecordID: "0193a1b2-0000-7000-8000-0000000000aa"}}); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "clipapp.hachi.tar")
	f := Filter{From: "2026-11-01", To: "2026-11-30", ImportSource: "mixpanel", Source: "app"}
	exp, err := Export(ctx, ExportOptions{CH: src.conn, PG: src.pool, Slug: "clipapp", Filter: f, Out: out, Aliases: true})
	if err != nil {
		t.Fatal(err)
	}
	m := exp.Manifest
	if m.Events.Rows != 30 || m.Aliases.Rows != 1 || m.Project.ID != sid || m.ImportSources["mixpanel"] != 30 || m.Sources["app"] != 30 {
		t.Fatalf("manifest %+v", m)
	}
	// Week borders follow JST: the first row is Sunday 23:30 JST (week of 11-02).
	if m.Weeks[0].Week != "2026-11-02" || m.Weeks[0].Rows != 1 {
		t.Errorf("weeks %+v", m.Weeks)
	}
	chWeeks := map[string]int64{}
	r2, err := src.conn.Query(ctx, `SELECT toString(toMonday(ts, 'Asia/Tokyo')), count() FROM events FINAL
		WHERE project_id = ? AND import_source = 'mixpanel' AND ts < ? GROUP BY 1`, sid, base.AddDate(0, 0, 20))
	if err != nil {
		t.Fatal(err)
	}
	for r2.Next() {
		var w string
		var n uint64
		_ = r2.Scan(&w, &n)
		chWeeks[w] = int64(n)
	}
	r2.Close()
	for _, w := range m.Weeks {
		if chWeeks[w.Week] != w.Rows {
			t.Errorf("week %s: manifest %d, ClickHouse toMonday %d", w.Week, w.Rows, chWeeks[w.Week])
		}
	}

	b, err := Open(out)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := TargetSlug(&b.Manifest, "")
	dry, err := Import(ctx, ImportOptions{CH: dst.conn, PG: dst.pool, File: b, Target: target, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if dry.New != 30 || dry.Inserted != 0 || dst.count(t, `SELECT count() FROM events`) != 0 {
		t.Fatalf("dry run: %+v", dry)
	}

	// The target already has one of the rows (an earlier partial import).
	pre := rows[0]
	pre.ProjectID = did
	pre.Country = "XX" // the target's copy differs: it must survive
	if err := ch.InsertEvents(ctx, dst.conn, []ch.EventRow{pre}); err != nil {
		t.Fatal(err)
	}
	rep, err := Import(ctx, ImportOptions{CH: dst.conn, PG: dst.pool, File: b, Target: target, Pause: -1, BatchRows: 7})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || rep.New != 29 || rep.Inserted != 29 || rep.Skipped != 1 || rep.Aliases != 1 || rep.To.ID != did {
		t.Fatalf("import: %+v", rep)
	}
	if n := dst.count(t, `SELECT count() FROM events FINAL WHERE project_id = ?`, did); n != 30 {
		t.Errorf("target has %d rows, want 30", n)
	}
	if n := dst.count(t, `SELECT count() FROM events FINAL WHERE project_id = ? AND country = 'XX'`, did); n != 1 {
		t.Errorf("the target's own copy was replaced (%d rows with its country)", n)
	}
	// distinct_key is materialized from the target's project id.
	if n := dst.count(t, `SELECT count() FROM events WHERE project_id = ? AND distinct_key != cityHash64(project_id, distinct_id)`, did); n != 0 {
		t.Errorf("%d rows with a stale distinct_key", n)
	}
	// Props keep their types (Int64 stays Int64, a date-looking string stays String, …).
	sp, dp := src.pathTypes(t, sid), dst.pathTypes(t, did)
	if sp["big"+":Int64"] != 30 || sp["s:String"] != 30 {
		t.Fatalf("source prop types %v", sp)
	}
	if fmt.Sprint(sortedKeys(sp)) != fmt.Sprint(sortedKeys(dp)) {
		t.Errorf("prop types differ:\n src %v\n dst %v", sp, dp)
	}
	// Rollups filled by the materialized views.
	if n := dst.count(t, `SELECT sum(events) FROM event_names WHERE project_id = ?`, did); n < 30 {
		t.Errorf("event_names %d", n)
	}
	if n := dst.count(t, `SELECT uniqMerge(users) FROM daily_users WHERE project_id = ?`, did); n != 4 {
		t.Errorf("daily_users people %d, want 4", n)
	}
	var alias string
	if err := dst.pool.QueryRow(ctx, `SELECT distinct_id FROM aliases WHERE project_id = $1 AND anon_id = 'dev-1'`, did).Scan(&alias); err != nil || alias != "u1" {
		t.Errorf("alias: %q %v", alias, err)
	}

	// Again: nothing new, nothing written.
	again, err := Import(ctx, ImportOptions{CH: dst.conn, PG: dst.pool, File: b, Target: target, Pause: -1})
	if err != nil {
		t.Fatal(err)
	}
	if !again.OK || again.New != 0 || again.Inserted != 0 || again.Skipped != 30 {
		t.Errorf("second import: %+v", again)
	}
	// --overwrite replaces the target's copies; the variant can be set on the way in.
	over, err := Import(ctx, ImportOptions{CH: dst.conn, PG: dst.pool, File: b, Overwrite: true,
		Target: Target{Slug: "clipapp", Variant: "ja", Override: true}, Pause: -1})
	if err != nil {
		t.Fatal(err)
	}
	if !over.OK || over.Inserted != 30 || over.Skipped != 0 {
		t.Errorf("overwrite: %+v", over)
	}
	if n := dst.count(t, `SELECT count() FROM events FINAL WHERE project_id = ? AND country = 'XX'`, did); n != 0 {
		t.Errorf("overwrite kept the target's copy")
	}
	if n := dst.count(t, `SELECT count() FROM events FINAL WHERE project_id = ? AND variant = 'ja'`, did); n != 30 {
		t.Errorf("variant ja on %d rows, want 30", n)
	}

	if _, err := Import(ctx, ImportOptions{CH: dst.conn, PG: dst.pool, File: b, Target: Target{Slug: "nope"}, DryRun: true}); err == nil {
		t.Error("unknown target slug accepted")
	}
	// Without a filter the comparison range is the first … last event,
	// to the millisecond: against its own source every week matches.
	all, err := Export(ctx, ExportOptions{CH: src.conn, PG: src.pool, Slug: "clipapp", Out: out + "2"})
	if err != nil {
		t.Fatalf("export without a filter: %v", err)
	}
	if all.Manifest.Events.Rows != 33 {
		t.Errorf("unfiltered export: %d rows, want 33", all.Manifest.Events.Rows)
	}
	ab, err := Open(out + "2")
	if err != nil {
		t.Fatal(err)
	}
	self, err := Import(ctx, ImportOptions{CH: src.conn, PG: src.pool, File: ab, Target: Target{Slug: "clipapp"}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range self.Weeks {
		if w.Before != w.Bundle || w.Present != w.Bundle {
			t.Errorf("against its source, week %+v", w)
		}
	}
}

func sortedKeys(m map[string]uint64) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(out)
	return out
}
