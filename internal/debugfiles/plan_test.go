package debugfiles_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/debugfiles/elftest"
)

func TestPlanDir(t *testing.T) {
	dart := gunzip(t, filepath.Join("..", "..", "third_party", "dartsym", "testdata", "app.android-arm64.symbols.gz"))
	engine := elftest.Build(elftest.Spec{SONAME: "libflutter.so", Dynsym: []string{"JNI_OnLoad"}, DebugBytes: 1 << 30})
	dir := t.TempDir()
	for rel, b := range map[string][]byte{
		"p1/aaaaaaaa-0000-0000-0000-000000000001.dart_elf":        dart,
		"p2/aaaaaaaa-0000-0000-0000-000000000002.dart_elf":        dart, // same content, other project
		"p1/bbbbbbbb-0000-0000-0000-000000000001.dart_elf":        engine,
		"p1/cccccccc-0000-0000-0000-000000000001.dart_symbol_map": []byte(`["A","b"]`),
		"p1/README":                                               []byte("x"),
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := debugfiles.PlanDir(dir, debugfiles.Filter{IgnoreNames: debugfiles.DefaultIgnoreNames}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files != 4 || p.KeptFiles != 2 || p.DuplicateFiles != 1 || p.IgnoredFiles != 1 || len(p.Errors) != 1 {
		t.Fatalf("plan %+v", p)
	}
	if p.Bytes != int64(2*len(dart)+len(engine)+9) || p.DuplicateBytes != int64(len(dart)) || p.StoredBytes <= 0 || p.StoredBytes >= p.KeptBytes {
		t.Fatalf("bytes %+v", p)
	}
	if ig := p.Ignored[0]; ig.Reason != debugfiles.NotDartELF || ig.SONAME != "libflutter.so" || ig.DebugID != "bbbbbbbb-0000-0000-0000-000000000001" {
		t.Fatalf("ignored %+v", ig)
	}
	if g := p.Groups[0]; g.Decision != debugfiles.PlanKeep || g.Kind != "dart_elf" || g.Files != 1 {
		t.Fatalf("groups %+v", p.Groups)
	}
}
