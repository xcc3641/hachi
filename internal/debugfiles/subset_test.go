package debugfiles_test

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/debugfiles/elftest"
)

func TestSelectSubset(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	at := func(day int, hour float64) time.Time {
		return t0.AddDate(0, 0, day).Add(time.Duration(hour * float64(time.Hour)))
	}
	row := func(project int64, id string, kind debugfiles.Kind, ts time.Time) debugfiles.Info {
		return debugfiles.Info{ProjectID: project, DebugID: id, Kind: kind, CreatedAt: ts}
	}
	const (
		elf  = debugfiles.KindDartELF
		dsym = debugfiles.KindDSYM
		smap = debugfiles.KindDartSymbolMap
		pg   = debugfiles.KindProguard
	)
	// Project 1: five upload batches (days 1, 5, 10, 15, 20); the day-10
	// batch is iOS + Android 4 hours apart (one batch). Project 2: two batches.
	rows := []debugfiles.Info{
		row(1, "00000000-0000-0000-0000-000000000b01", dsym, at(1, 0)),   // batch 5 (oldest), referenced
		row(1, "00000000-0000-0000-0000-000000000b02", dsym, at(1, 0.1)), // batch 5, not referenced
		row(1, "00000000-0000-0000-0000-000000000b11", elf, at(5, 0)),    // batch 4, referenced by elf + map
		row(1, "00000000-0000-0000-0000-000000000b11", smap, at(5, 0.1)), // same id, other kind
		row(1, "00000000-0000-0000-0000-000000000b12", pg, at(5, 0.2)),   // batch 4, not referenced
		row(1, "00000000-0000-0000-0000-000000000b21", dsym, at(10, 0)),  // batch 3
		row(1, "00000000-0000-0000-0000-000000000b22", elf, at(10, 4)),   // batch 3 (4h later)
		row(1, "00000000-0000-0000-0000-000000000b31", dsym, at(15, 0)),  // batch 2
		row(1, "00000000-0000-0000-0000-000000000b41", pg, at(20, 0)),    // batch 1 (newest)
		row(2, "00000000-0000-0000-0000-000000000b02", dsym, at(1, 0)),   // project 2 batch 2; same id as project 1's unreferenced one
		row(2, "00000000-0000-0000-0000-000000000c01", dsym, at(12, 0)),  // project 2 batch 1
		row(3, "00000000-0000-0000-0000-000000000d01", dsym, at(1, 0)),   // project 3: 4 batches, only the oldest
		row(3, "00000000-0000-0000-0000-000000000d02", dsym, at(3, 0)),   // referenced in project 1, not here
		row(3, "00000000-0000-0000-0000-000000000d03", dsym, at(5, 0)),   //
		row(3, "00000000-0000-0000-0000-000000000d04", dsym, at(7, 0)),   //
	}
	ref := func(p int64, id string) debugfiles.SymbolRef { return debugfiles.SymbolRef{ProjectID: p, DebugID: id} }
	referenced := map[debugfiles.SymbolRef]bool{
		ref(1, "00000000-0000-0000-0000-000000000b01"): true,
		ref(1, "00000000000000000000000000000B11"):     true, // unnormalized form of b11
		ref(1, "00000000-0000-0000-0000-000000000d01"): true, // project 3's id, referenced by a project 1 event
		ref(1, "00000000-0000-0000-0000-0000000000ff"): true, // no such file
	}
	key := func(r debugfiles.Info) string {
		return string(rune('0'+r.ProjectID)) + ":" + r.DebugID[len(r.DebugID)-3:] + "." + string(r.Kind)
	}
	pick := func(batches int) string {
		var out []string
		for _, r := range debugfiles.SelectSubset(rows, referenced, batches) {
			out = append(out, key(r))
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		name    string
		batches int
		want    string
	}{
		{"3 batches + referenced", 3,
			"1:b01.dsym 1:b11.dart_elf 1:b11.dart_symbol_map 1:b21.dsym 1:b22.dart_elf 1:b31.dsym 1:b41.proguard " +
				"2:b02.dsym 2:c01.dsym 3:d02.dsym 3:d03.dsym 3:d04.dsym"},
		{"referenced only", 0, "1:b01.dsym 1:b11.dart_elf 1:b11.dart_symbol_map"},
		{"1 batch", 1, "1:b01.dsym 1:b11.dart_elf 1:b11.dart_symbol_map 1:b41.proguard 2:c01.dsym 3:d04.dsym"},
		{"more batches than exist", 10,
			"1:b01.dsym 1:b02.dsym 1:b11.dart_elf 1:b11.dart_symbol_map 1:b12.proguard 1:b21.dsym 1:b22.dart_elf 1:b31.dsym 1:b41.proguard " +
				"2:b02.dsym 2:c01.dsym 3:d01.dsym 3:d02.dsym 3:d03.dsym 3:d04.dsym"},
	} {
		if got := pick(c.batches); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
	if got := debugfiles.SelectSubset(nil, referenced, 3); len(got) != 0 {
		t.Fatalf("empty index selected %v", got)
	}
}

func TestPlanFiles(t *testing.T) {
	root := t.TempDir()
	engine := elftest.Build(elftest.Spec{SONAME: "libflutter.so", Dynsym: []string{"JNI_OnLoad"}, DebugBytes: 1 << 20})
	mapping := []byte(strings.Repeat("com.example.Foo -> a.a:\n    void bar() -> a\n", 2000))
	files := map[string][]byte{
		"debugfiles/p/00000000-0000-0000-0000-000000000001.proguard": mapping,
		"debugfiles/p/00000000-0000-0000-0000-000000000002.proguard": mapping, // same content: listed too
		"debugfiles/p/00000000-0000-0000-0000-000000000003.dart_elf": engine,
	}
	for rel, b := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var in []debugfiles.PlanInput
	for rel := range files {
		in = append(in, debugfiles.PlanInput{Rel: rel, Kind: debugfiles.Kind(strings.TrimPrefix(filepath.Ext(rel), "."))})
	}
	sort.Slice(in, func(i, j int) bool { return in[i].Rel < in[j].Rel })
	in = append(in, debugfiles.PlanInput{Rel: "debugfiles/p/missing.dsym", Kind: debugfiles.KindDSYM})
	p, kept, gz := debugfiles.PlanFiles(root, in, debugfiles.Filter{IgnoreNames: debugfiles.DefaultIgnoreNames}, nil)
	if len(kept) != 2 || kept[0] != in[0].Rel || kept[1] != in[1].Rel {
		t.Fatalf("kept %v", kept)
	}
	if p.KeptFiles != 1 || p.DuplicateFiles != 1 || p.IgnoredFiles != 1 || len(p.Errors) != 1 ||
		p.KeptBytes != int64(len(mapping)) || p.StoredBytes <= 0 || p.StoredBytes >= p.KeptBytes {
		t.Fatalf("plan %+v", p)
	}
	if gz <= 0 || gz >= 2*int64(len(mapping)) {
		t.Fatalf("gzip bytes %d for 2 × %d", gz, len(mapping))
	}
}
