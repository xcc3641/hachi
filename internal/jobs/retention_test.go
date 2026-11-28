package jobs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

func day(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func month(s string) time.Time { t, _ := time.Parse("200601", s); return t }

func proj(id int64, analyticsMonths, crashDays int) ProjectRetention {
	r := ParseRetention(id, "p", nil)
	r.AnalyticsMonths, r.CrashDays = analyticsMonths, crashDays
	return r
}

func TestParseRetention(t *testing.T) {
	d := ParseRetention(1, "a", []byte(`{}`))
	if d.AnalyticsMonths != 25 || d.CrashDays != 90 || d.AttachmentDays != 90 || d.DebugUnusedDays != 90 || d.DebugKeepLatest != 10 {
		t.Errorf("defaults %+v", d)
	}
	o := ParseRetention(1, "a", []byte(`{"retention_analytics_months": 3, "retention_crash_days": 30, "retention_attachment_days": 7,
		"retention_debug_unused_days": 0, "retention_debug_keep_latest": 2}`))
	if o.AnalyticsMonths != 3 || o.CrashDays != 30 || o.AttachmentDays != 7 || o.DebugUnusedDays != 0 || o.DebugKeepLatest != 2 {
		t.Errorf("overrides %+v", o)
	}
	bad := ParseRetention(1, "a", []byte(`{"retention_crash_days": 0, "retention_analytics_months": "x", "retention_attachment_days": 1.5}`))
	if bad.CrashDays != 90 || bad.AnalyticsMonths != 25 || bad.AttachmentDays != 90 {
		t.Errorf("invalid values not ignored %+v", bad)
	}
	if ParseRetention(1, "a", []byte(`not json`)).CrashDays != 90 {
		t.Error("bad json")
	}
}

func partNames(ps []CHPartition) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Table+":"+p.Partition)
	}
	return out
}

func eq(a, b []string) bool {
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

func TestPlanAnalytics(t *testing.T) {
	parts := func(ids ...string) []CHPartition {
		var out []CHPartition
		for _, id := range ids {
			out = append(out, CHPartition{Table: "events", Partition: id})
		}
		return out
	}
	cases := []struct {
		name       string
		now        string
		projects   []ProjectRetention
		parts      []CHPartition
		dropBefore string
		drop       []string
		deletes    map[int64]string // project → before
	}{
		{"default 25 months", "2026-11-27T10:00:00Z", nil, parts("202409", "202410", "202611"),
			"2024-10-01T00:00:00Z", []string{"events:202409"}, nil},
		{"longest wins, shorter deletes", "2026-11-27T10:00:00Z", []ProjectRetention{proj(1, 25, 90), proj(2, 3, 90)}, parts("202409", "202410", "202607", "202608"),
			"2024-10-01T00:00:00Z", []string{"events:202409"}, map[int64]string{2: "2026-08-01T00:00:00Z"}},
		{"across the year", "2026-01-15T00:00:00Z", []ProjectRetention{proj(1, 1, 90)}, parts("202511", "202512", "202601"),
			"2025-12-01T00:00:00Z", []string{"events:202511"}, nil},
		{"month end", "2026-03-31T23:59:59Z", []ProjectRetention{proj(1, 1, 90)}, parts("202601", "202602", "202603"),
			"2026-02-01T00:00:00Z", []string{"events:202601"}, nil},
		{"non-monthly partition untouched", "2026-11-27T00:00:00Z", []ProjectRetention{proj(1, 1, 90)}, parts("tuple()", "202609"),
			"2026-10-01T00:00:00Z", []string{"events:202609"}, nil},
	}
	for _, tc := range cases {
		p := PlanAnalytics(day(tc.now), tc.projects, tc.parts)
		if !p.DropBefore.Equal(day(tc.dropBefore)) {
			t.Errorf("%s: drop before %v, want %s", tc.name, p.DropBefore, tc.dropBefore)
		}
		if got := partNames(p.Drop); !eq(got, tc.drop) {
			t.Errorf("%s: drop %v, want %v", tc.name, got, tc.drop)
		}
		if len(p.ProjectDeletes) != len(tc.deletes) {
			t.Errorf("%s: deletes %+v, want %v", tc.name, p.ProjectDeletes, tc.deletes)
		}
		for _, d := range p.ProjectDeletes {
			if w, ok := tc.deletes[d.ProjectID]; !ok || !d.Before.Equal(day(w)) {
				t.Errorf("%s: delete %+v, want %v", tc.name, d, tc.deletes)
			}
		}
	}
}

func TestPlanCrash(t *testing.T) {
	parts := func(ids ...string) []PGPartition {
		var out []PGPartition
		for _, id := range ids {
			out = append(out, PGPartition{Name: "crash_events_p" + id, Month: month(id)})
		}
		return out
	}
	cases := []struct {
		name       string
		now        string
		projects   []ProjectRetention
		parts      []PGPartition
		dropBefore string
		drop       []string
		deletes    map[int64]string
	}{
		{"default 90 days", "2026-11-27T00:00:00Z", nil, parts("202607", "202608", "202611"),
			"2026-08-29T00:00:00Z", []string{"crash_events_p202607"}, map[int64]string{}},
		{"longest wins, every project deletes to its own cutoff", "2026-11-27T00:00:00Z", []ProjectRetention{proj(1, 25, 90), proj(2, 25, 30)},
			parts("202607", "202608", "202610"), "2026-08-29T00:00:00Z", []string{"crash_events_p202607"},
			map[int64]string{1: "2026-08-29T00:00:00Z", 2: "2026-10-28T00:00:00Z"}},
		{"month end: a partition ending exactly at the cutoff goes", "2026-03-31T00:00:00Z", []ProjectRetention{proj(1, 25, 30)},
			parts("202601", "202602", "202603"), "2026-03-01T00:00:00Z", []string{"crash_events_p202601", "crash_events_p202602"},
			map[int64]string{1: "2026-03-01T00:00:00Z"}},
		{"across the year", "2026-01-10T00:00:00Z", []ProjectRetention{proj(1, 25, 10)}, parts("202511", "202512", "202601"),
			"2025-12-31T00:00:00Z", []string{"crash_events_p202511"}, map[int64]string{1: "2025-12-31T00:00:00Z"}},
	}
	for _, tc := range cases {
		p := PlanCrash(day(tc.now), tc.projects, tc.parts)
		if !p.DropBefore.Equal(day(tc.dropBefore)) {
			t.Errorf("%s: drop before %v", tc.name, p.DropBefore)
		}
		var got []string
		for _, d := range p.Drop {
			got = append(got, d.Name)
		}
		if !eq(got, tc.drop) {
			t.Errorf("%s: drop %v, want %v", tc.name, got, tc.drop)
		}
		if len(p.ProjectDeletes) != len(tc.deletes) {
			t.Errorf("%s: deletes %+v", tc.name, p.ProjectDeletes)
		}
		for _, d := range p.ProjectDeletes {
			if w := tc.deletes[d.ProjectID]; !d.Before.Equal(day(w)) {
				t.Errorf("%s: delete %+v, want %s", tc.name, d, w)
			}
		}
	}
	if _, ok := PartitionMonth("crash_events_p2026"); ok {
		t.Error("bad partition name parsed")
	}
	if m, ok := PartitionMonth("crash_events_p202612"); !ok || !m.Equal(month("202612")) {
		t.Error("partition name")
	}
}

func TestPlanAttachmentsAndOrphans(t *testing.T) {
	now := day("2026-11-27T00:00:00Z")
	p := proj(1, 25, 30)
	p.AttachmentDays = 90
	q := proj(2, 25, 90)
	q.AttachmentDays = 7
	cs := PlanAttachmentCutoffs(now, []ProjectRetention{p, q})
	if !cs[0].Before.Equal(day("2026-10-28T00:00:00Z")) || !cs[1].Before.Equal(day("2026-11-20T00:00:00Z")) {
		t.Errorf("cutoffs %+v (attachments never outlive their events)", cs)
	}
	files := []DiskFile{
		{RelPath: "attachments/p/a", ModTime: now.Add(-48 * time.Hour)},
		{RelPath: "attachments/p/b", ModTime: now.Add(-48 * time.Hour)},
		{RelPath: "attachments/p/c", ModTime: now.Add(-time.Hour)},
	}
	got := OrphanFiles(now, files, map[string]bool{"attachments/p/a": true})
	if len(got) != 1 || got[0].RelPath != "attachments/p/b" {
		t.Errorf("orphans %+v", got)
	}
}

func TestPlanDebugFiles(t *testing.T) {
	now := day("2026-11-27T00:00:00Z")
	old := now.AddDate(0, 0, -200)
	var files []debugfiles.Info
	for i := range 5 {
		files = append(files,
			// One upload a day: five upload batches per project.
			debugfiles.Info{ProjectID: 1, DebugID: uuid.NewString(), Kind: "dart_elf", CreatedAt: old.Add(time.Duration(i) * 24 * time.Hour)},
			debugfiles.Info{ProjectID: 2, DebugID: uuid.NewString(), Kind: "dart_elf", CreatedAt: old.Add(time.Duration(i) * 24 * time.Hour)})
	}
	used := now.AddDate(0, 0, -1)
	files[0].LastUsedAt = &used // project 1's oldest, but used yesterday
	p1 := proj(1, 25, 90)
	p1.DebugKeepLatest = 2
	p2 := proj(2, 25, 90) // default: keep the latest 10 batches → nothing goes
	got := PlanDebugFiles(now, []ProjectRetention{p1, p2}, files)
	if len(got) != 2 {
		t.Fatalf("got %d candidates, want 2 (5 batches − 2 latest − 1 used)", len(got))
	}
	for _, f := range got {
		if f.ProjectID != 1 || f.DebugID == files[0].DebugID || f.DebugID == files[8].DebugID {
			t.Errorf("wrong candidate %+v", f)
		}
	}
	// Unknown project (deleted settings row): default policy.
	if n := len(PlanDebugFiles(now, nil, files)); n != 0 {
		t.Errorf("default policy took %d", n)
	}
}

// Integration: Postgres + ClickHouse temp databases, a few rows in different
// months; a dry run changes nothing, a real pass removes exactly the expired.
func TestRetentionPass(t *testing.T) {
	pool := testutil.PG(t)
	conn := migratedCH(t)
	ctx := context.Background()
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	a := addProject(t, pool, "a", "A", "A") // defaults
	b := addProject(t, pool, "b", "B", "B") // short retention
	if _, err := pool.Exec(ctx, `UPDATE projects SET settings = '{"retention_crash_days": 10, "retention_analytics_months": 2, "retention_debug_keep_latest": 1}' WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.EnsureCrashEventPartitions(ctx, pool, now.AddDate(0, -6, 0), now); err != nil {
		t.Fatal(err)
	}
	type ev struct {
		project int64
		age     time.Duration
		attach  bool
		keep    bool
	}
	evs := []ev{
		{a, 150 * 24 * time.Hour, true, false}, // in a dropped month (longest = 90 days)
		{a, 60 * 24 * time.Hour, false, true},
		{b, 20 * 24 * time.Hour, true, false}, // past b's 10 days
		{b, 2 * 24 * time.Hour, true, true},
	}
	attachFile := map[int]string{}
	for i, e := range evs {
		id := uuid.New()
		ts := now.Add(-e.age)
		if _, err := pool.Exec(ctx, `INSERT INTO crash_events (project_id, event_id, ts, received_at, payload) VALUES ($1, $2, $3, $3, '{}')`, e.project, id, ts); err != nil {
			t.Fatal(err)
		}
		if !e.attach {
			continue
		}
		rel := "attachments/p/" + id.String()
		if err := os.MkdirAll(filepath.Join(dataDir, "attachments/p"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dataDir, rel), []byte("log"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO attachments (project_id, event_id, filename, content_type, attachment_type, size, rel_path, created_at)
			VALUES ($1, $2, 'log.txt', 'text/plain', 'event.attachment', 3, $3, $4)`, e.project, id, rel, ts); err != nil {
			t.Fatal(err)
		}
		attachFile[i] = rel
	}
	// A file with no row, old enough to be an orphan.
	orphan := filepath.Join(dataDir, "attachments/p/stray")
	if err := os.WriteFile(orphan, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(orphan, now.Add(-72*time.Hour), now.Add(-72*time.Hour))
	// Debug files of b: 3 old unused upload batches (a day apart), keep the
	// latest 1 → 2 go.
	for i := range 3 {
		id := uuid.NewString()
		rel := "debugfiles/b/" + id + ".dart_elf"
		_ = os.MkdirAll(filepath.Join(dataDir, "debugfiles/b"), 0o755)
		if err := os.WriteFile(filepath.Join(dataDir, rel), []byte("elf"), 0o644); err != nil {
			t.Fatal(err)
		}
		old := now.AddDate(0, 0, -200).Add(time.Duration(i) * 24 * time.Hour)
		_ = os.Chtimes(filepath.Join(dataDir, rel), old, old)
		if _, err := pool.Exec(ctx, `INSERT INTO debug_files (project_id, debug_id, kind, size, checksum, rel_path, created_at)
			VALUES ($1, $2, 'dart_elf', 3, repeat('a', 40), $3, $4)`, b, id, rel, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO audit_log (at, actor, action) VALUES (now() - interval '400 days', 'system', 'old'), (now(), 'system', 'new')`); err != nil {
		t.Fatal(err)
	}
	// ClickHouse: a 30 months ago (partition dropped), a and b 4 months ago
	// (b's 2 months → deleted), b now.
	chRows := []ch.EventRow{
		{ProjectID: a, TS: now.AddDate(0, -30, 0)},
		{ProjectID: a, TS: now.AddDate(0, -4, 0)},
		{ProjectID: b, TS: now.AddDate(0, -4, 0)},
		{ProjectID: b, TS: now},
	}
	for i := range chRows {
		chRows[i].EventID, chRows[i].Name, chRows[i].DistinctID = uuid.NewString(), "open", "u"
		chRows[i].ClientTS, chRows[i].ReceivedAt = chRows[i].TS, now
	}
	if err := ch.InsertEvents(ctx, conn, chRows); err != nil {
		t.Fatal(err)
	}

	counts := func() (pgRows, attachRows, chEvents, debug, audit int64) {
		t.Helper()
		_ = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM crash_events), (SELECT count(*) FROM attachments),
			(SELECT count(*) FROM debug_files), (SELECT count(*) FROM audit_log)`).Scan(&pgRows, &attachRows, &debug, &audit)
		var n uint64
		_ = conn.QueryRow(ctx, `SELECT count() FROM events`).Scan(&n)
		return pgRows, attachRows, int64(n), debug, audit
	}
	r := NewRetention(RetentionOptions{PG: pool, CH: conn, DataDir: dataDir})

	dry, err := r.Pass(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if p, at, c, d, au := counts(); p != 4 || at != 3 || c != 4 || d != 3 || au != 2 {
		t.Fatalf("dry run changed data: %d %d %d %d %d", p, at, c, d, au)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatal("dry run removed the orphan")
	}
	if len(dry.Crash.Drop) == 0 || dry.Crash.DroppedRows != 1 {
		t.Errorf("dry crash drop %+v", dry.Crash)
	}
	var bDel ProjectDelete
	for _, d := range dry.Crash.ProjectDeletes {
		if d.ProjectID == b {
			bDel = d
		}
	}
	if bDel.Rows != 1 {
		t.Errorf("dry b crash delete %+v", dry.Crash.ProjectDeletes)
	}
	if len(dry.Analytics.Drop) == 0 || dry.Analytics.DroppedRows < 1 || len(dry.Analytics.ProjectDeletes) != 1 || dry.Analytics.ProjectDeletes[0].Rows != 1 {
		t.Errorf("dry analytics %+v", dry.Analytics)
	}
	if len(dry.DebugFiles.Candidates) != 2 || len(dry.Attachments.OrphanFiles) != 1 || dry.AuditLog.Rows != 1 {
		t.Errorf("dry debug %d orphans %d audit %d", len(dry.DebugFiles.Candidates), len(dry.Attachments.OrphanFiles), dry.AuditLog.Rows)
	}

	rep, err := r.Pass(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	p, at, c, d, au := counts()
	if p != 2 || at != 1 || c != 2 || d != 1 || au != 1 {
		t.Fatalf("after pass: crash %d attachments %d ch %d debug %d audit %d (report %+v)", p, at, c, d, au, rep.Summary())
	}
	for i, rel := range attachFile {
		_, err := os.Stat(filepath.Join(dataDir, rel))
		if evs[i].keep && err != nil {
			t.Errorf("kept event %d lost its attachment", i)
		}
		if !evs[i].keep && err == nil {
			t.Errorf("deleted event %d kept its attachment file", i)
		}
	}
	if _, err := os.Stat(orphan); err == nil {
		t.Error("orphan file kept")
	}
	// Survivors are the right ones.
	var aLeft, bLeft int
	_ = pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE project_id = $1), count(*) FILTER (WHERE project_id = $2) FROM crash_events`, a, b).Scan(&aLeft, &bLeft)
	if aLeft != 1 || bLeft != 1 {
		t.Errorf("survivors a %d b %d", aLeft, bLeft)
	}
	// Second pass: nothing left to do.
	again, err := r.Pass(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if again.Crash.DeletedRows != 0 || len(again.Crash.Drop) != 0 || len(again.Analytics.Drop) != 0 || again.DebugFiles.Deleted != 0 {
		t.Errorf("second pass did work: %+v", again.Summary())
	}
}

func TestPlanExportFiles(t *testing.T) {
	names := []string{"raw_2026-09-30.parquet", "raw_2026-10-01.parquet", "raw_2026-10-02.parquet",
		"_manifest.json", "issues.parquet", ".raw_2026-01-01.parquet.tmp-1", "raw_bad.parquet"}
	got := PlanExportFiles(month("202610"), names)
	if !eq(got, []string{"raw_2026-09-30.parquet"}) {
		t.Fatalf("got %v", got)
	}
}

// TestRetentionPrivacyParts: issue_users past the crash retention, stale
// profiles (Postgres and ClickHouse) and export files past the event
// retention go; rows still backed by data stay.
func TestRetentionPrivacyParts(t *testing.T) {
	pool := testutil.PG(t)
	conn := migratedCH(t)
	ctx := context.Background()
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	b := addProject(t, pool, "b", "B", "B")
	if _, err := pool.Exec(ctx, `UPDATE projects SET settings = '{"retention_crash_days": 10, "retention_analytics_months": 2}' WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.EnsureCrashEventPartitions(ctx, pool, now.AddDate(0, -1, 0), now); err != nil {
		t.Fatal(err)
	}
	old := now.AddDate(0, 0, -30)
	var issue int64
	if err := pool.QueryRow(ctx, `INSERT INTO issues (project_id, short_number, title, first_seen, last_seen, user_count)
		VALUES ($1, 1, 't', $2, $3, 3) RETURNING id`, b, old, now).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	// gone: old, no crash left; still: old but crashed again inside 10 days; new: recent.
	for _, u := range []struct {
		id    string
		first time.Time
	}{{"gone", old}, {"still", old}, {"new", now.AddDate(0, 0, -1)}} {
		if _, err := pool.Exec(ctx, `INSERT INTO issue_users (issue_id, distinct_id, first_seen) VALUES ($1, $2, $3)`, issue, u.id, u.first); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO crash_events (project_id, event_id, ts, received_at, payload, issue_id, distinct_id)
		VALUES ($1, $2, $3, $3, '{}', $4, 'still')`, b, uuid.New(), now.AddDate(0, 0, -2), issue); err != nil {
		t.Fatal(err)
	}

	// Profiles: stale (old, no events), active (old, event now), aliased
	// (old, event under an anonymous id aliased to it), fresh (recent).
	stale := now.AddDate(0, -5, 0)
	var chProfiles []ch.ProfileRow
	for _, p := range []struct {
		id string
		at time.Time
	}{{"p-stale", stale}, {"p-active", stale}, {"p-aliased", stale}, {"p-fresh", now}} {
		if _, err := pool.Exec(ctx, `INSERT INTO profiles (project_id, distinct_id, props, first_seen, last_seen, updated_at)
			VALUES ($1, $2, '{"plan":"pro"}', $3, $3, $3)`, b, p.id, p.at); err != nil {
			t.Fatal(err)
		}
		chProfiles = append(chProfiles, ch.ProfileRow{ProjectID: b, DistinctID: p.id, Props: `{"plan":"pro"}`, FirstSeen: p.at, LastSeen: p.at, UpdatedAt: p.at})
	}
	if err := ch.InsertProfiles(ctx, conn, chProfiles); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO aliases (project_id, anon_id, distinct_id, ts, record_id) VALUES ($1, 'anon-1', 'p-aliased', $2, $3)`,
		b, stale, uuid.New()); err != nil {
		t.Fatal(err)
	}
	evs := []ch.EventRow{{ProjectID: b, TS: now, DistinctID: "p-active"}, {ProjectID: b, TS: now, DistinctID: "anon-1"}}
	for i := range evs {
		evs[i].EventID, evs[i].Name, evs[i].ClientTS, evs[i].ReceivedAt = uuid.NewString(), "open", now, now
	}
	if err := ch.InsertEvents(ctx, conn, evs); err != nil {
		t.Fatal(err)
	}

	// Export files: b is the only project, so its 2 months set the cutoff.
	exportDir := filepath.Join(t.TempDir(), "events")
	if err := os.MkdirAll(exportDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile := "raw_" + now.AddDate(0, -4, 0).Format(time.DateOnly) + ".parquet"
	newFile := "raw_" + now.Format(time.DateOnly) + ".parquet"
	for _, n := range []string{oldFile, newFile} {
		if err := os.WriteFile(filepath.Join(exportDir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := updateManifest(exportDir, []FileResult{{File: oldFile}, {File: newFile}}, now); err != nil {
		t.Fatal(err)
	}

	r := NewRetention(RetentionOptions{PG: pool, CH: conn, DataDir: t.TempDir(), ExportDirs: []string{exportDir}})
	dry, err := r.Pass(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if dry.IssueUsers != 1 || dry.Profiles.Rows != 1 || len(dry.Exports.Files) != 1 {
		t.Fatalf("dry run: issue_users %d profiles %d exports %v", dry.IssueUsers, dry.Profiles.Rows, dry.Exports.Files)
	}
	if _, err := os.Stat(filepath.Join(exportDir, oldFile)); err != nil {
		t.Fatal("dry run removed an export file")
	}
	rep, err := r.Pass(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.IssueUsers != 1 || rep.Profiles.Rows != 1 || len(rep.Exports.Files) != 1 {
		t.Fatalf("pass: %+v", rep.Summary())
	}
	ids := func(q string, args ...any) []string {
		t.Helper()
		rows, err := pool.Query(ctx, q, args...)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := ids(`SELECT distinct_id FROM issue_users ORDER BY 1`); !eq(got, []string{"new", "still"}) {
		t.Errorf("issue_users %v", got)
	}
	if got := ids(`SELECT distinct_id FROM profiles ORDER BY 1`); !eq(got, []string{"p-active", "p-aliased", "p-fresh"}) {
		t.Errorf("profiles %v", got)
	}
	var chLeft uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM profiles WHERE distinct_id = 'p-stale'`).Scan(&chLeft); err != nil {
		t.Fatal(err)
	}
	if chLeft != 0 {
		t.Errorf("ClickHouse kept %d p-stale rows", chLeft)
	}
	if _, err := os.Stat(filepath.Join(exportDir, oldFile)); err == nil {
		t.Error("old export file kept")
	}
	if _, err := os.Stat(filepath.Join(exportDir, newFile)); err != nil {
		t.Error("new export file removed")
	}
	m, err := ReadManifest(exportDir)
	if err != nil || len(m.Files) != 1 || m.Files[newFile].File != newFile {
		t.Errorf("manifest %+v %v", m, err)
	}
	var users int64
	_ = pool.QueryRow(ctx, `SELECT user_count FROM issues WHERE id = $1`, issue).Scan(&users)
	if users != 3 {
		t.Errorf("user_count changed to %d", users)
	}
}
