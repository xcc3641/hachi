package crashlite

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
)

// --since: only recent issues / events / attachments and a symbol subset,
// counters whole; a re-run adds nothing, a wider run adds only the rest.
func TestImportScope(t *testing.T) {
	ctx, pool := setup(t)
	android := gz(t, "../../../third_party/dartsym/testdata/app.android-arm64.symbols.gz")
	ios := gz(t, "../../../third_party/dartsym/testdata/app.ios-arm64.symbols.gz")
	mapping := []byte("com.example.Foo -> a.a:\n    void bar() -> a\n")
	const (
		oldPG    = "aaaaaaaa-0000-4000-8000-000000000001" // upload batch 2 of 5, referenced only by an old event
		midPG    = "aaaaaaaa-0000-4000-8000-000000000002"
		newPG    = "aaaaaaaa-0000-4000-8000-000000000003"
		f1, f2   = "f0000000-0000-4000-8000-000000000001", "f0000000-0000-4000-8000-000000000002"
		attOld   = "attachments/" + clipappUUID + "/" + f1
		attNew   = "attachments/" + clipappUUID + "/" + f2
		symsPath = symbolsDir + "/" + clipappUUID + "/"
	)
	// clipapp: five upload batches (11-01 Android + its map, 11-02, 11-10, 11-15, 11-21 iOS); yak: one.
	if _, err := pool.Exec(ctx, `DELETE FROM legacy_crashlite.crashlite_debug_files`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO legacy_crashlite.crashlite_debug_files (project_id, debug_id, kind, size, sha1, created_at) VALUES
		($1, $3, 'dart_elf', $6, $7, '2026-11-01 00:00+00'), ($1, $3, 'dart_symbol_map', 9, $9, '2026-11-01 00:01+00'),
		($1, $10, 'proguard', $11, $12, '2026-11-02 00:00+00'), ($1, $13, 'proguard', $11, $12, '2026-11-10 00:00+00'),
		($1, $14, 'proguard', $11, $12, '2026-11-15 00:00+00'), ($1, $4, 'dsym', $8, $15, '2026-11-21 00:00+00'),
		($2, $5, 'dart_elf', $6, $7, '2026-11-02 00:00+00')`,
		clipappUUID, yanUUID, androidID, iosID, yanDartID, len(android), sha1hex(android), len(ios), sha1hex([]byte(`["A","b"]`)),
		oldPG, len(mapping), sha1hex(mapping), midPG, newPG, sha1hex(ios)); err != nil {
		t.Fatal(err)
	}
	// The in-scope event of CLIPAPP-2 references the Android build; an old one references oldPG.
	for id, img := range map[string]string{
		"e0000000-0000-4000-8000-000000000002": `{"type": "elf", "debug_id": "` + strings.ToUpper(strings.ReplaceAll(androidID, "-", "")) + `", "image_addr": "0x1000"}`,
		"e0000000-0000-4000-8000-000000000001": `{"type": "proguard", "uuid": "` + oldPG + `"}`,
	} {
		if _, err := pool.Exec(ctx, `UPDATE legacy_crashlite.events SET payload = payload || jsonb_build_object('debug_meta', jsonb_build_object('images', jsonb_build_array($2::jsonb)))
			WHERE id = $1`, id, img); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string][]byte{
		symsPath + androidID + ".dart_elf":                         android,
		symsPath + androidID + ".dart_symbol_map":                  []byte(`["A","b"]`),
		symsPath + oldPG + ".proguard":                             mapping,
		symsPath + midPG + ".proguard":                             mapping,
		symsPath + newPG + ".proguard":                             mapping,
		symsPath + iosID + ".dsym":                                 ios,
		symbolsDir + "/" + yanUUID + "/" + yanDartID + ".dart_elf": android,
		attOld: bytes.Repeat([]byte("o"), 1630),
		attNew: bytes.Repeat([]byte("n"), 15972),
	}
	tarPath := writeTar(t, files)
	filter := &debugfiles.Filter{IgnoreNames: debugfiles.DefaultIgnoreNames}
	dataDir := t.TempDir()
	scope := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	opt := Options{Events: true, Since: scope, Scope: scope, SymbolSubset: true, SymbolBatches: 3,
		DataDir: dataDir, SourceTar: tarPath, Filter: filter}

	// Dry run first: what a real run writes, the old issues counted out.
	dryOpt := opt
	dryOpt.DryRun = true
	dry, err := Import(ctx, pool, dryOpt)
	if err != nil {
		t.Fatal(err)
	}
	if dry.IssuesOutOfScope != 2 || dry.Events.Inserted != 3 || dry.Symbols.Subset == nil || dry.Symbols.Subset.Selected != 6 {
		t.Fatalf("dry run: out of scope %d events %+v subset %+v", dry.IssuesOutOfScope, dry.Events, dry.Symbols.Subset)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM issues`); n != 0 {
		t.Fatalf("dry run wrote %d issues", n)
	}

	rep, err := Import(ctx, pool, opt)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Events.Inserted != 3 || rep.Events.NoIssue != 0 || rep.IssuesOutOfScope != 2 || rep.FileIndex != 1 || rep.Files.Copied != 1 {
		t.Fatalf("scoped run: %+v files %+v", rep, rep.Files)
	}
	// Only the issues seen since the scope, with their own short numbers.
	ids := one[string](t, pool, `SELECT string_agg(p.short_prefix || '-' || i.short_number, ',' ORDER BY p.slug, i.short_number)
		FROM issues i JOIN projects p ON p.id = i.project_id`)
	if ids != "CLIPAPP-2,CLIPAPP-12,CLIPAPP-42" {
		t.Fatalf("short ids %s", ids)
	}
	// Counters and prefixes whole: a new crash never takes an old issue's number.
	for slug, want := range map[string]int64{"clipapp": 43, "yak": 5} {
		next := one[int64](t, pool, `INSERT INTO issue_counters (project_id, last_number) SELECT id, 1 FROM projects WHERE slug = $1
			ON CONFLICT (project_id) DO UPDATE SET last_number = issue_counters.last_number + 1 RETURNING last_number`, slug)
		if next != want {
			t.Fatalf("%s: next short number %d, want %d", slug, next, want)
		}
		if _, err := pool.Exec(ctx, `UPDATE issue_counters SET last_number = last_number - 1 WHERE project_id = (SELECT id FROM projects WHERE slug = $1)`, slug); err != nil {
			t.Fatal(err)
		}
	}
	if one[int64](t, pool, `SELECT count(*) FROM short_prefixes WHERE prefix IN ('CLIPAPP', 'YAK', 'CRASHDEMO')`) != 3 {
		t.Fatal("short prefixes not whole")
	}
	// Cumulative numbers stay crashlite's: event_count as is, users from every event (install-aaa is out of scope).
	var events, users int64
	var first time.Time
	if err := pool.QueryRow(ctx, `SELECT event_count, user_count, first_seen FROM issues WHERE legacy_id = 'b0000000-0000-4000-8000-000000000001'`).
		Scan(&events, &users, &first); err != nil {
		t.Fatal(err)
	}
	if events != 2 || users != 2 || !first.Equal(time.Date(2026, 11, 22, 1, 40, 0, 0, time.UTC)) {
		t.Fatalf("CLIPAPP-2 event_count %d user_count %d first_seen %v", events, users, first)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM issue_fingerprints WHERE source = 'migrated'`); n != 3 {
		t.Fatalf("migrated fingerprints %d, want 3 (in-scope issues only)", n)
	}
	// Symbols: the referenced build (both kinds) + the 3 newest batches; not the old batch an old event uses.
	s := rep.Symbols
	if s.Subset.Selected != 6 || s.Subset.ByReference != 2 || s.Stored != 6 || s.Missing != 0 || s.Index != 6 {
		t.Fatalf("symbols %+v subset %+v", s, s.Subset)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM debug_files WHERE debug_id = $1`, oldPG); n != 0 {
		t.Fatal("old unreferenced batch imported")
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM debug_files`); n != 6 {
		t.Fatalf("debug_files %d", n)
	}

	// Same scope again: nothing new.
	again, err := Import(ctx, pool, opt)
	if err != nil {
		t.Fatal(err)
	}
	if again.Written() != 0 || again.Symbols.Stored != 0 || again.Symbols.Existing != 6 {
		t.Fatalf("re-run wrote %d: %+v", again.Written(), again.Symbols)
	}

	// Verify the scope: every check equal, the old issues reported, replay over in-scope events.
	v, err := Verify(ctx, pool, dataDir, scope)
	if err != nil {
		t.Fatal(err)
	}
	outOfScope := 0
	for _, c := range v.Checks {
		if !c.OK {
			t.Errorf("check %+v", c)
		}
		if c.Item == "issues before --since (not imported)" && c.Project == "clipapp" && c.Legacy == "1" {
			outOfScope++
		}
	}
	if len(v.Diffs) != 0 || v.Replay.Events != 3 || outOfScope != 1 {
		t.Fatalf("verify diffs %+v replay %+v checks %+v", v.Diffs, v.Replay, v.Checks)
	}

	// Later, everything: only the difference, nothing already imported changes.
	full, err := Import(ctx, pool, Options{Events: true, DataDir: dataDir, SourceTar: tarPath, Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	if full.Events.Inserted != 1 || full.Events.Existing != 3 || full.Symbols.Stored != 1 || full.Symbols.Existing != 6 || full.Files.Copied != 1 {
		t.Fatalf("full run: events %+v symbols %+v files %+v", full.Events, full.Symbols, full.Files)
	}
	ids = one[string](t, pool, `SELECT string_agg(p.short_prefix || '-' || i.short_number, ',' ORDER BY p.slug, i.short_number)
		FROM issues i JOIN projects p ON p.id = i.project_id`)
	if ids != "CLIPAPP-2,CLIPAPP-7,CLIPAPP-12,CLIPAPP-42,YAK-3" {
		t.Fatalf("short ids after the full run %s", ids)
	}
	if n := one[int64](t, pool, `SELECT user_count FROM issues WHERE legacy_id = 'b0000000-0000-4000-8000-000000000001'`); n != 2 {
		t.Fatalf("CLIPAPP-2 user_count %d after the full run", n)
	}
}

func TestSymbolSubsetNeedsScope(t *testing.T) {
	ctx, pool := setup(t)
	if _, err := Import(ctx, pool, Options{SymbolSubset: true}); err == nil {
		t.Fatal("symbol subset without a scope accepted")
	}
}
