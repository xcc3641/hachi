package crashlite

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/debugfiles/elftest"
)

const (
	yanUUID    = "f5294562-4b48-40e2-97ba-a3f84d68ab05"
	androidID  = "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"
	iosID      = "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea"
	engineID   = "9fd62fad-0000-4000-8000-000000000001"
	yanDartID  = "7cf63dae-0000-4000-8000-000000000002"
	symbolsDir = "debugfiles"
)

func gz(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sha1hex(b []byte) string { s := sha1.Sum(b); return hex.EncodeToString(s[:]) }

func TestImportSymbols(t *testing.T) {
	ctx, pool := setup(t)
	android := gz(t, "../../../third_party/dartsym/testdata/app.android-arm64.symbols.gz")
	ios := gz(t, "../../../third_party/dartsym/testdata/app.ios-arm64.symbols.gz")
	engine := elftest.Build(elftest.Spec{SONAME: "libflutter.so", Dynsym: []string{"JNI_OnLoad"}, DebugBytes: 200 << 20})
	files := map[string][]byte{
		symbolsDir + "/" + clipappUUID + "/" + androidID + ".dart_elf": android,
		symbolsDir + "/" + clipappUUID + "/" + iosID + ".dsym":         ios,
		symbolsDir + "/" + clipappUUID + "/" + engineID + ".dart_elf":  engine,
		symbolsDir + "/" + yanUUID + "/" + yanDartID + ".dart_elf":     android, // same content, other project
	}
	for id, b := range map[string][]byte{androidID: android, iosID: ios} {
		if _, err := pool.Exec(ctx, `UPDATE legacy_crashlite.crashlite_debug_files SET sha1 = $1, size = $2 WHERE debug_id = $3`,
			sha1hex(b), len(b), id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO legacy_crashlite.crashlite_debug_files (project_id, debug_id, kind, size, sha1, created_at) VALUES
		($1, $2, 'dart_elf', $3, $4, '2026-11-20 00:00+00'), ($5, $6, 'dart_elf', $7, $8, '2026-11-21 00:00+00'),
		($1, 'aaaaaaaa-0000-4000-8000-00000000000f', 'proguard', 10, repeat('f', 40), '2026-11-21 00:00+00')`,
		clipappUUID, engineID, len(engine), sha1hex(engine), yanUUID, yanDartID, len(android), sha1hex(android)); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	for rel, b := range files {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tarPath := writeTar(t, files)
	filter := &debugfiles.Filter{IgnoreNames: debugfiles.DefaultIgnoreNames}
	dataDir := t.TempDir()

	// Dry run from the tar: the plan, nothing written.
	dry, err := Import(ctx, pool, Options{DryRun: true, DataDir: dataDir, SourceTar: tarPath, Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	s := dry.Symbols
	if s == nil || s.Stored != 3 || s.Ignored != 1 || s.Missing != 1 || s.Plan.DuplicateFiles != 1 ||
		s.Plan.KeptFiles != 2 || s.Plan.StoredBytes <= 0 || s.Plan.StoredBytes >= s.Plan.KeptBytes ||
		len(s.Plan.Ignored) != 1 || s.Plan.Ignored[0].Reason != debugfiles.NotDartELF || s.Plan.Ignored[0].SONAME != "libflutter.so" {
		t.Fatalf("dry run symbols %+v plan %+v", s, s.Plan)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM debug_files`); n != 0 {
		t.Fatalf("dry run wrote %d debug_files rows", n)
	}
	if n := blobFiles(t, dataDir); n != 0 {
		t.Fatalf("dry run left %d blobs", n)
	}

	// Real run from the directory.
	rep, err := Import(ctx, pool, Options{DataDir: dataDir, SourceDir: src, Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	if s := rep.Symbols; s.Stored != 3 || s.Ignored != 1 || s.Existing != 0 || s.ChecksumMismatch != 0 {
		t.Fatalf("import symbols %+v", s)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM debug_files`); n != 3 {
		t.Fatalf("debug_files rows %d, want 3 (engine dropped, proguard not in source)", n)
	}
	if n := blobFiles(t, dataDir); n != 2 {
		t.Fatalf("blobs %d, want 2 (clipapp and yak share the Dart symbols)", n)
	}
	if n := one[int64](t, pool, `SELECT count(*) FROM debug_files WHERE debug_id = $1`, engineID); n != 0 {
		t.Fatal("engine library imported")
	}
	// crashlite's history comes along.
	created := one[time.Time](t, pool, `SELECT created_at FROM debug_files WHERE debug_id = $1`, androidID)
	used := one[*time.Time](t, pool, `SELECT last_used_at FROM debug_files WHERE debug_id = $1`, androidID)
	if !created.Equal(time.Date(2026, 11, 21, 10, 6, 0, 0, time.UTC)) || used == nil || !used.Equal(time.Date(2026, 11, 22, 1, 41, 0, 0, time.UTC)) {
		t.Fatalf("created %v used %v", created, used)
	}
	st := debugfiles.New(dataDir, pool)
	pid := one[int64](t, pool, `SELECT id FROM projects WHERE sentry_project = $1`, yanUUID)
	f, err := st.Open(ctx, debugfiles.Project{ID: pid, SentryProject: yanUUID}, yanDartID, debugfiles.KindDartELF)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(got, android) {
		t.Fatal("yak's symbols differ")
	}

	// Re-run (from the tar this time): nothing new.
	again, err := Import(ctx, pool, Options{DataDir: dataDir, SourceTar: tarPath, Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	if s := again.Symbols; s.Stored != 0 || s.Existing != 3 || again.Written() != 0 {
		t.Fatalf("re-run symbols %+v written %d", s, again.Written())
	}
	if n := blobFiles(t, dataDir); n != 2 {
		t.Fatalf("blobs after re-run %d", n)
	}

	// Verify: every imported row has its blob; the dropped ones are reported.
	v, err := Verify(ctx, pool, dataDir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var seen int
	for _, c := range v.Checks {
		switch c.Item {
		case "debug files imported: file on disk":
			seen++
			if !c.OK || c.Hachi != "3" {
				t.Errorf("check %+v", c)
			}
		case "debug files not imported (ignored / not in source)":
			seen++
			if !c.OK || c.Legacy != "5" {
				t.Errorf("check %+v", c)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("symbol checks missing: %+v", v.Checks)
	}

	// Without a source no symbol is imported, and the report says so.
	ctx2, pool2 := setup(t)
	none, err := Import(ctx2, pool2, Options{})
	if err != nil || none.Symbols == nil || !none.Symbols.NotImported || none.Symbols.Index != 2 {
		t.Fatalf("no source: %+v %v", none.Symbols, err)
	}
	if n := one[int64](t, pool2, `SELECT count(*) FROM debug_files`); n != 0 {
		t.Fatalf("no source wrote %d debug_files rows", n)
	}
}

func writeTar(t *testing.T, files map[string][]byte) string {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for rel, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: "./" + rel, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		_, _ = tw.Write(body)
	}
	_ = tw.Close()
	_ = zw.Close()
	p := filepath.Join(t.TempDir(), "crashlite-data.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func blobFiles(t *testing.T, dataDir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(filepath.Join(dataDir, "debugfiles", "blobs"), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}
