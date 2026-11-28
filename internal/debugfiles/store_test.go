// Ported from crashlite internal/debugfiles/store_test.go @7ce0ebf (author: Hugo).

package debugfiles_test

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

// newDB returns a migrated throwaway database with one project.
func newDB(t *testing.T) (*pgxpool.Pool, debugfiles.Project) {
	t.Helper()
	pool := testutil.PG(t)
	if err := pg.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return pool, createProject(t, pool, "debugfiles-test")
}

func createProject(t *testing.T, pool *pgxpool.Pool, slug string) debugfiles.Project {
	t.Helper()
	prefix := strings.ToUpper(strings.ReplaceAll(slug, "-", ""))
	var p debugfiles.Project
	err := pool.QueryRow(t.Context(), `
		WITH pre AS (INSERT INTO short_prefixes (prefix) VALUES ($2) RETURNING prefix)
		INSERT INTO projects (slug, short_prefix, name) SELECT $1, prefix, $1 FROM pre
		RETURNING id, sentry_project`, slug, prefix).Scan(&p.ID, &p.SentryProject)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNormalizeDebugID(t *testing.T) {
	const want = "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"
	for _, in := range []string{
		want,
		"AEE3B3CE-4EF8-5745-4E46-22561EE7CAF8",
		"aee3b3ce4ef857454e4622561ee7caf8",
		"aee3b3ce-4ef8-5745-4e46-22561ee7caf8-0",
		" aee3b3ce4ef857454e4622561ee7caf80 ",
	} {
		got, err := debugfiles.NormalizeDebugID(in)
		if err != nil || got != want {
			t.Errorf("NormalizeDebugID(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "xyz", "../../etc/passwd", "aee3b3ce-4ef8-5745-4e46-22561ee7caz8"} {
		if _, err := debugfiles.NormalizeDebugID(in); !errors.Is(err, debugfiles.ErrInvalidDebugID) {
			t.Errorf("NormalizeDebugID(%q) err = %v", in, err)
		}
	}
}

func TestDetect(t *testing.T) {
	cases := []struct {
		head string
		kind debugfiles.Kind
		ok   bool
	}{
		{"\x7fELF\x02\x01\x01", debugfiles.KindDartELF, true},
		{"\xcf\xfa\xed\xfe\x0c\x00\x00\x01", debugfiles.KindDSYM, true},
		{"\xca\xfe\xba\xbe\x00\x00\x00\x02", debugfiles.KindDSYM, true},
		{"\n [\"MyClass\",\"Dz\"]", debugfiles.KindDartSymbolMap, true},
		{"# compiler: R8\n# compiler_version: 8.11.18\ncom.example.Foo -> a:\n", debugfiles.KindProguard, true},
		{"com.example.Foo -> a.b:\n    1:5:void bar():10:14 -> a\n", debugfiles.KindProguard, true},
		{"\xef\xbb\xbf# {\"id\":\"com.android.tools.r8.mapping\",\"version\":\"2.2\"}\n", debugfiles.KindProguard, true},
		{"{\"not\":\"proguard\"}", "", false},
		{"hello world\nnot a mapping\n", "", false},
		{"PK\x03\x04", "", false}, // sentry-cli source bundle
		{"", "", false},
	}
	for _, c := range cases {
		kind, ok := debugfiles.Detect([]byte(c.head))
		if kind != c.kind || ok != c.ok {
			t.Errorf("Detect(%q) = %q, %v; want %q, %v", c.head, kind, ok, c.kind, c.ok)
		}
	}
}

func TestStorePutOpenGetList(t *testing.T) {
	pool, proj := newDB(t)
	ctx := t.Context()
	dir := t.TempDir()
	s := debugfiles.New(dir, pool)
	const id = "AEE3B3CE4EF857454E4622561EE7CAF8"
	const norm = "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"

	if _, err := s.Open(ctx, proj, id, debugfiles.KindDartELF); !errors.Is(err, debugfiles.ErrNotFound) {
		t.Fatalf("Open before Put: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Get(ctx, proj.ID, id, debugfiles.KindDartELF); !errors.Is(err, debugfiles.ErrNotFound) {
		t.Fatalf("Get before Put: err = %v, want ErrNotFound", err)
	}
	var last debugfiles.Info
	for _, body := range []string{"\x7fELF first", "\x7fELF second upload replaces"} {
		info, err := s.Put(ctx, proj, id, debugfiles.KindDartELF, strings.NewReader(body), debugfiles.PutOptions{ObjectName: "app.android-arm64.symbols", Arch: "arm64"})
		if err != nil {
			t.Fatalf("Put: %v", err)
		}
		sum := sha1.Sum([]byte(body))
		if info.Checksum != hex.EncodeToString(sum[:]) || info.Size != int64(len(body)) || info.DebugID != norm {
			t.Fatalf("Put info = %+v", info)
		}
		f, err := s.Open(ctx, proj, norm, debugfiles.KindDartELF)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		got, _ := io.ReadAll(f)
		buf := make([]byte, 4)
		if _, err := f.ReadAt(buf, 0); err != nil || !bytes.Equal(buf, []byte("\x7fELF")) {
			t.Fatalf("ReadAt = %q, %v", buf, err)
		}
		f.Close()
		if string(got) != body {
			t.Fatalf("Open read %q, want %q", got, body)
		}
		last = info
	}
	// Layout: content-addressed zstd blob, temp files gone.
	sum256 := sha256.Sum256([]byte("\x7fELF second upload replaces"))
	sha := hex.EncodeToString(sum256[:])
	wantRel := "debugfiles/blobs/" + sha[:2] + "/" + sha + ".zst"
	if last.RelPath != wantRel || last.BlobSHA256 != sha || last.Codec != debugfiles.CodecZstd || last.StoredSize <= 0 {
		t.Fatalf("info = %+v, want blob %s", last, wantRel)
	}
	if _, err := os.Stat(filepath.Join(dir, wantRel)); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "debugfiles", "tmp")); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
	if n := countBlobs(t, dir); n != 1 {
		t.Fatalf("blobs = %d, want 1 (first upload's blob released)", n)
	}
	got, err := s.Get(ctx, proj.ID, norm, debugfiles.KindDartELF)
	if err != nil {
		t.Fatal(err)
	}
	if got.Size != last.Size || got.Checksum != last.Checksum || got.ObjectName != "app.android-arm64.symbols" || got.Arch != "arm64" || got.RelPath != wantRel {
		t.Fatalf("Get = %+v, want %+v", got, last)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM debug_files WHERE project_id = $1`, proj.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows = %d, %v; want one row per key", rows, err)
	}
	// Kinds are separate keys.
	if _, err := s.Open(ctx, proj, id, debugfiles.KindDSYM); !errors.Is(err, debugfiles.ErrNotFound) {
		t.Fatalf("Open other kind: err = %v", err)
	}
	if _, err := s.Put(ctx, proj, id, debugfiles.KindDartSymbolMap, strings.NewReader(`["A","b"]`), debugfiles.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, proj.ID, debugfiles.ListOptions{})
	if err != nil || len(list) != 2 || list[0].Kind != debugfiles.KindDartSymbolMap {
		t.Fatalf("List = %+v, %v (want newest first)", list, err)
	}
	if one, _ := s.List(ctx, proj.ID, debugfiles.ListOptions{Limit: 1}); len(one) != 1 {
		t.Fatalf("List limit 1 = %d rows", len(one))
	}
	if older, _ := s.List(ctx, proj.ID, debugfiles.ListOptions{Before: list[0].CreatedAt}); len(older) != 1 || older[0].Kind != debugfiles.KindDartELF {
		t.Fatalf("List before = %+v", older)
	}
	if byID, _ := s.List(ctx, proj.ID, debugfiles.ListOptions{DebugID: id}); len(byID) != 2 {
		t.Fatalf("List by id = %d rows", len(byID))
	}

	// Without a database a store reads only the legacy layout.
	ro := debugfiles.New(dir, nil)
	if _, err := ro.Open(ctx, proj, id, debugfiles.KindDartELF); !errors.Is(err, debugfiles.ErrNotFound) {
		t.Fatalf("read-only Open of a blob: %v", err)
	}
	if err := ro.TouchLastUsed(ctx, proj, id, debugfiles.KindDartELF); err != nil {
		t.Fatalf("TouchLastUsed without db: %v", err)
	}
}

func TestStoreRejectsBadKeys(t *testing.T) {
	pool, proj := newDB(t)
	ctx := t.Context()
	s := debugfiles.New(t.TempDir(), pool)
	good := "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"
	bad := proj
	bad.SentryProject = "../x"
	if _, err := s.Put(ctx, bad, good, debugfiles.KindDartELF, strings.NewReader("x"), debugfiles.PutOptions{}); err == nil {
		t.Error("Put accepted a non-UUID sentry project")
	}
	if _, err := s.Put(ctx, proj, "../../x", debugfiles.KindDartELF, strings.NewReader("x"), debugfiles.PutOptions{}); !errors.Is(err, debugfiles.ErrInvalidDebugID) {
		t.Errorf("bad debug id: err = %v", err)
	}
	if _, err := s.Put(ctx, proj, good, "pdb", strings.NewReader("x"), debugfiles.PutOptions{}); !errors.Is(err, debugfiles.ErrInvalidKind) {
		t.Errorf("bad kind: err = %v", err)
	}
	if _, err := s.Open(ctx, bad, good, debugfiles.KindDartELF); err == nil {
		t.Error("Open accepted a non-UUID sentry project")
	}
}

func TestKindsMatchSchema(t *testing.T) {
	pool, proj := newDB(t)
	s := debugfiles.New(t.TempDir(), pool)
	for _, k := range debugfiles.Kinds {
		if _, err := s.Put(context.Background(), proj, "aee3b3ce-4ef8-5745-4e46-22561ee7caf8", k, strings.NewReader("x"), debugfiles.PutOptions{}); err != nil {
			t.Errorf("kind %s rejected by debug_files: %v", k, err)
		}
	}
}
