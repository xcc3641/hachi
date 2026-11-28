package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

func writeFile(path string, b []byte) error { return os.WriteFile(path, b, 0o644) }

func writeParquet(t *testing.T, path string, rows []RawRow) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := parquet.NewGenericWriter[RawRow](f)
	if _, err := w.Write(rows); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

type env struct {
	pool  *pgxpool.Pool
	conn  driver.Conn
	coco  int64
	ivory int64
	dir   string
	files []File
	m     *Mapper
}

func setup(t *testing.T) *env {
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
	e := &env{pool: pool, conn: conn, dir: t.TempDir()}
	add := func(slug, prefix, name string) int64 {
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
	e.coco = add("clipapp", "CLIPAPP", "ClipApp")
	e.ivory = add("ivory", "IVORY", "Ivory")
	e.m = &Mapper{Targets: map[string]Target{"1000001": {ID: e.coco, Slug: "clipapp"}, "Ivory": {ID: e.ivory, Slug: "ivory"}}}
	return e
}

// JST day D 12:00 as Unix ms.
func noon(day string) int64 {
	d, _ := time.ParseInLocation(time.DateOnly, day, tokyo)
	return d.Add(12 * time.Hour).UnixMilli()
}

func coco(ts int64, distinct, name, props string) RawRow {
	return RawRow{Time: ip(ts), ProjectID: ip(1000001), ProjectName: sp("ClipApp"), DistinctID: sp(distinct),
		EventName: sp(name), Properties: sp(props)}
}

func ivory(ts int64, distinct, name, props string) RawRow {
	return RawRow{Time: ip(ts), ProjectID: ip(1000002), ProjectName: sp("Ivory"), DistinctID: sp(distinct),
		EventName: sp(name), Properties: sp(props)}
}

func (e *env) writeDays(t *testing.T) {
	d1, d2 := noon("2026-11-24"), noon("2026-11-25")
	writeParquet(t, filepath.Join(e.dir, "raw_2026-11-24.parquet"), []RawRow{
		coco(d1, "inst-1", "app_open", `{"$insert_id":"i1","$os":"iOS","$os_version":"18.1","$app_version_string":"1.1.1","$app_build_number":"7","$model":"iPhone15,2","$lib_version":"3.2.0","mp_lib":"flutter","$device_id":"d-coco-1","$user_id":"inst-1","vip_active":false,"big":123456789012345678901234}`),
		coco(d1+1000, "inst-2", "app_open", `{"$insert_id":"i2","$os":"Android","$os_version":"14","$model":"Pixel 8","mp_country_code":"JP"}`),
		coco(d1+1000, "inst-2", "app_open", `{"$insert_id":"i2","$os":"Android","$os_version":"14","$model":"Pixel 8","mp_country_code":"JP"}`), // duplicate $insert_id
		coco(d1+1000, "inst-2", "studio_open", `{"$insert_id":"i2","$os":"Android"}`),                                                           // same $insert_id, other event
		coco(d1+2000, "inst-3", "export_finish", `{"duration_ms":1200,"nested":{"a":{"b":"x"}}}`),                                               // no $insert_id
		coco(d1+3000, "inst-3", "broken", `{"a":`), // bad JSON
		{Time: ip(d1), ProjectID: ip(1000003), ProjectName: sp("Yak Demo"), DistinctID: sp("$device:y"), EventName: sp("app_open"), Properties: sp(`{"$insert_id":"y1"}`)},
		ivory(d1, "$device:dev-1", "$ae_first_open", `{"$insert_id":"j1","$device_id":"dev-1","$os":"iPadOS"}`),
		ivory(d1+500, "$device:dev-1", "page_view", `{"$insert_id":"j2","$device_id":"dev-1","$os":"iPadOS","name":"/"}`),
	})
	writeParquet(t, filepath.Join(e.dir, "raw_2026-11-25.parquet"), []RawRow{
		ivory(d2, "user-1", "page_view", `{"$insert_id":"j3","$device_id":"dev-1","$user_id":"user-1","$os":"macOS"}`),
		coco(d2, "inst-1", "app_open", `{"$insert_id":"i9","$os":"iOS"}`),
		coco(d2+1, "inst-1", "app_open", `{"$insert_id":"i10","$os":"iOS"}`),
	})
	fs, err := ListFiles(e.dir, "", "")
	if err != nil || len(fs) != 2 {
		t.Fatal(err, fs)
	}
	e.files = fs
}

func (e *env) run(t *testing.T, force bool) *Report {
	t.Helper()
	rep, err := Run(context.Background(), Options{CH: e.conn, PG: e.pool, Mapper: e.m, Files: e.files, Force: force,
		BatchRows: 2, Pause: -1})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func (e *env) count(t *testing.T, final bool) uint64 {
	t.Helper()
	q := "SELECT count() FROM events WHERE import_source = 'mixpanel'"
	if final {
		q = "SELECT count() FROM events FINAL WHERE import_source = 'mixpanel'"
	}
	var n uint64
	if err := e.conn.QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestImportMixpanel(t *testing.T) {
	e := setup(t)
	e.writeDays(t)
	ctx := context.Background()

	// Dry-run writes nothing.
	dry, err := Run(ctx, Options{Mapper: e.m, Files: e.files, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if dry.Imported != 9 || dry.Aliases != 1 || e.count(t, false) != 0 {
		t.Fatalf("dry-run imported %d aliases %d, ch %d", dry.Imported, dry.Aliases, e.count(t, false))
	}

	rep := e.run(t, false)
	want := map[string]int64{SkipDuplicate: 1, SkipBadJSON: 1, SkipUnmapped: 1}
	for k, v := range want {
		if rep.Skipped[k] != v {
			t.Errorf("skipped[%s] = %d, want %d (%v)", k, rep.Skipped[k], v, rep.Skipped)
		}
	}
	if rep.Rows != 12 || rep.Imported != 9 || rep.Days["2026-11-24"] != 6 || rep.Days["2026-11-25"] != 3 ||
		rep.Projects["clipapp"] != 6 || rep.Projects["ivory"] != 3 || rep.Unmapped["Yak Demo"] != 1 {
		t.Fatalf("report %+v", rep)
	}
	if rep.Aliases != 1 || rep.AnonEvents != 2 || rep.AnonMerged != 2 {
		t.Errorf("aliases %d anon %d merged %d", rep.Aliases, rep.AnonEvents, rep.AnonMerged)
	}
	if n := e.count(t, true); n != 9 {
		t.Fatalf("count FINAL = %d, want 9", n)
	}

	// Column values of the first ClipApp row.
	var platform, os_, osv, appv, build, model, sdk, env_, country, props, src string
	var recv, ts time.Time
	if err := e.conn.QueryRow(ctx, `SELECT toString(platform), toString(os), toString(os_version), toString(app_version),
	   toString(build), toString(device_model), toString(sdk), toString(environment), toString(country),
	   toJSONString(props), toString(import_source), received_at, ts
	   FROM events FINAL WHERE distinct_id = 'inst-1' AND name = 'app_open' ORDER BY ts LIMIT 1`).Scan(
		&platform, &os_, &osv, &appv, &build, &model, &sdk, &env_, &country, &props, &src, &recv, &ts); err != nil {
		t.Fatal(err)
	}
	got := []string{platform, os_, osv, appv, build, model, sdk, env_, country, props, src}
	exp := []string{"ios", "iOS", "18.1", "1.1.1", "7", "iPhone15,2", "mixpanel_flutter/3.2.0", "production", "",
		`{"big":"123456789012345678901234","vip_active":false}`, "mixpanel"}
	for i := range exp {
		if got[i] != exp[i] {
			t.Errorf("column %d = %q, want %q", i, got[i], exp[i])
		}
	}
	if !recv.Equal(ts) || ts.UnixMilli() != noon("2026-11-24") {
		t.Errorf("ts %v received_at %v", ts, recv)
	}
	var nested string
	if err := e.conn.QueryRow(ctx, `SELECT toString(props.nested.a.b) FROM events WHERE name = 'export_finish'`).Scan(&nested); err != nil || nested != "x" {
		t.Errorf("nested path: %q %v", nested, err)
	}

	// Alias: Postgres and ClickHouse; PersonOf merges the device's events into the person.
	var to string
	if err := e.pool.QueryRow(ctx, `SELECT distinct_id FROM aliases WHERE project_id = $1 AND anon_id = '$device:dev-1'`, e.ivory).Scan(&to); err != nil || to != "user-1" {
		t.Fatalf("pg alias: %q %v", to, err)
	}
	var person uint64
	if err := e.conn.QueryRow(ctx, `SELECT count() FROM events FINAL WHERE project_id = {p:Int64} AND `+ch.PersonOf("project_id", "distinct_id")+` = 'user-1'`,
		clickhouse.Named("p", e.ivory)).Scan(&person); err != nil || person != 3 {
		t.Fatalf("events of user-1 through PersonOf = %d (%v), want 3", person, err)
	}

	// Re-run: every file unchanged, nothing written.
	again := e.run(t, false)
	if again.Unchanged != 2 || again.Imported != 0 || e.count(t, true) != 9 {
		t.Fatalf("re-run unchanged %d imported %d final %d", again.Unchanged, again.Imported, e.count(t, true))
	}
	// --force: re-imported, same result.
	forced := e.run(t, true)
	if forced.Imported != 9 || e.count(t, true) != 9 {
		t.Fatalf("force imported %d final %d", forced.Imported, e.count(t, true))
	}
	if err := e.conn.Exec(ctx, "OPTIMIZE TABLE events FINAL"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, false); n != 9 {
		t.Fatalf("count after OPTIMIZE FINAL = %d", n)
	}

	// Resume: lose the second file's checkpoint (a crash before it was saved) → only it is imported.
	if _, err := e.pool.Exec(ctx, `UPDATE job_state SET cursor = cursor #- '{files,raw_2026-11-25.parquet}' WHERE name = $1`, JobName); err != nil {
		t.Fatal(err)
	}
	resumed := e.run(t, false)
	if resumed.Unchanged != 1 || resumed.Imported != 3 || e.count(t, true) != 9 {
		t.Fatalf("resume unchanged %d imported %d final %d", resumed.Unchanged, resumed.Imported, e.count(t, true))
	}
	// A changed file (the lake re-pulled the day) is imported again.
	d2 := noon("2026-11-25")
	writeParquet(t, filepath.Join(e.dir, "raw_2026-11-25.parquet"), []RawRow{
		ivory(d2, "user-1", "page_view", `{"$insert_id":"j3","$device_id":"dev-1","$user_id":"user-1","$os":"macOS"}`),
		coco(d2, "inst-1", "app_open", `{"$insert_id":"i9","$os":"iOS"}`),
		coco(d2+1, "inst-1", "app_open", `{"$insert_id":"i10","$os":"iOS"}`),
		coco(d2+2, "inst-1", "app_open", `{"$insert_id":"i11","$os":"iOS"}`), // late arrival
	})
	changed := e.run(t, false)
	if changed.Unchanged != 1 || changed.Imported != 4 || e.count(t, true) != 10 {
		t.Fatalf("changed file: unchanged %d imported %d final %d", changed.Unchanged, changed.Imported, e.count(t, true))
	}

	// Verify: equal, then one extra row makes a +1 on its day.
	vr, err := Verify(ctx, VerifyOptions{CH: e.conn, PG: e.pool, Mapper: e.m, Files: e.files})
	if err != nil {
		t.Fatal(err)
	}
	if !vr.OK || vr.Expected != 10 || vr.InCH != 10 || vr.FileRows != 13 || len(vr.Days) != 2 || vr.Days[0].Skipped != 3 {
		t.Fatalf("verify %+v", vr)
	}
	vr2, err := Verify(ctx, VerifyOptions{CH: e.conn, PG: e.pool, Mapper: e.m, Files: e.files, Recount: true})
	if err != nil || !vr2.OK || vr2.Expected != 10 || vr2.Days[0].Source != "file" {
		t.Fatalf("verify --recount %+v %v", vr2, err)
	}
	extra := ch.EventRow{ProjectID: e.coco, EventID: uuid.NewString(), TS: time.UnixMilli(noon("2026-11-24")).UTC(),
		ReceivedAt: time.Now(), Name: "app_open", ImportSource: SourceMixpanel}
	if err := ch.InsertEvents(ctx, e.conn, []ch.EventRow{extra}); err != nil {
		t.Fatal(err)
	}
	bad, err := Verify(ctx, VerifyOptions{CH: e.conn, PG: e.pool, Mapper: e.m, Files: e.files})
	if err != nil {
		t.Fatal(err)
	}
	if bad.OK || bad.Days[0].Day != "2026-11-24" || bad.Days[0].Diff != 1 || bad.Days[1].Diff != 0 {
		t.Fatalf("verify after a stray row: %+v", bad)
	}
}

func TestImportLeaseHeld(t *testing.T) {
	e := setup(t)
	e.writeDays(t)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `INSERT INTO job_state (name, locked_by, locked_until) VALUES ($1, 'other', now() + interval '1 minute')`, JobName); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, Options{CH: e.conn, PG: e.pool, Mapper: e.m, Files: e.files, Pause: -1}); err == nil {
		t.Fatal("import ran while another process held the lease")
	}
}
