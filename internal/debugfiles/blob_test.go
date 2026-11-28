package debugfiles_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
)

func countBlobs(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(filepath.Join(dir, "debugfiles", "blobs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			n++
		}
		return nil
	})
	return n
}

// compressible pseudo-random content: words from a small vocabulary.
func content(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, seed))
	words := []string{"_kDartIsolateSnapshotInstructions", "PaymentValidator", "validateAmount", "\x00\x00\x00\x00", "lib/main.dart"}
	var b bytes.Buffer
	for b.Len() < n {
		b.WriteString(words[r.IntN(len(words))])
		b.WriteByte(byte(r.IntN(256)))
	}
	return b.Bytes()[:n]
}

func readAll(t *testing.T, s *debugfiles.Store, p debugfiles.Project, id string, k debugfiles.Kind) []byte {
	t.Helper()
	f, err := s.Open(context.Background(), p, id, k)
	if err != nil {
		t.Fatalf("Open %s: %v", id, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBlobRoundTripMultiFrame(t *testing.T) {
	pool, proj := newDB(t)
	ctx := t.Context()
	dir := t.TempDir()
	s := debugfiles.New(dir, pool)
	body := content(2*debugfiles.FrameSize+12345, 1) // three frames
	info, err := s.Put(ctx, proj, id(1), debugfiles.KindDSYM, bytes.NewReader(body), debugfiles.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	if info.Size != int64(len(body)) || info.BlobSHA256 != hex.EncodeToString(sum[:]) || info.StoredSize >= info.Size/2 {
		t.Fatalf("info = size %d stored %d sha %s", info.Size, info.StoredSize, info.BlobSHA256)
	}
	f, err := s.Open(ctx, proj, id(1), debugfiles.KindDSYM)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// Size seen through the file is the original (symbolicate's MaxDWARFBytes check).
	if end, err := f.Seek(0, io.SeekEnd); err != nil || end != int64(len(body)) {
		t.Fatalf("Seek end = %d, %v", end, err)
	}
	buf := make([]byte, 100)
	off := int64(debugfiles.FrameSize - 50) // straddles a frame boundary
	if _, err := f.ReadAt(buf, off); err != nil || !bytes.Equal(buf, body[off:off+100]) {
		t.Fatalf("ReadAt across frames: %v", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	if !bytes.Equal(got, body) {
		t.Fatal("Open content differs from Put")
	}
	// The decompressed copy is unlinked: nothing in tmp/ while it is open.
	if left, _ := os.ReadDir(filepath.Join(dir, "debugfiles", "tmp")); len(left) != 0 {
		t.Fatalf("tmp/ = %v", left)
	}
}

func TestStagedReadAt(t *testing.T) {
	s := debugfiles.New(t.TempDir(), nil)
	body := content(debugfiles.FrameSize+777, 2)
	st, err := s.Stage(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Discard()
	got, err := io.ReadAll(io.NewSectionReader(st, 0, st.Size))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("staged read: %v", err)
	}
	d, err := debugfiles.Compress(bytes.NewReader(body))
	if err != nil || d != st.Digest {
		t.Fatalf("Compress = %+v, staged %+v (%v)", d, st.Digest, err)
	}
	// Exact multiple of the frame size and empty input.
	for _, n := range []int{debugfiles.FrameSize, 0} {
		st, err := s.Stage(bytes.NewReader(body[:n]))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(io.NewSectionReader(st, 0, st.Size))
		st.Discard()
		if err != nil || !bytes.Equal(got, body[:n]) {
			t.Fatalf("n=%d: %v", n, err)
		}
	}
}

func TestBlobDedupAndRefcount(t *testing.T) {
	pool, a := newDB(t)
	b := createProject(t, pool, "debugfiles-dedup-b")
	ctx := t.Context()
	dir := t.TempDir()
	s := debugfiles.New(dir, pool)
	body := content(1<<20, 3)
	for _, p := range []debugfiles.Project{a, b} {
		if _, err := s.Put(ctx, p, id(7), debugfiles.KindDSYM, bytes.NewReader(body), debugfiles.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := countBlobs(t, dir); n != 1 {
		t.Fatalf("blobs = %d, want 1 for two projects with the same content", n)
	}
	if _, err := s.Delete(ctx, a.ID, id(7), debugfiles.KindDSYM); err != nil {
		t.Fatal(err)
	}
	if n := countBlobs(t, dir); n != 1 {
		t.Fatal("blob removed while project b still references it")
	}
	if !bytes.Equal(readAll(t, s, b, id(7), debugfiles.KindDSYM), body) {
		t.Fatal("project b lost its file")
	}
	if _, err := s.Open(ctx, a, id(7), debugfiles.KindDSYM); !errors.Is(err, debugfiles.ErrNotFound) {
		t.Fatalf("deleted key opens: %v", err)
	}
	if _, err := s.Delete(ctx, b.ID, id(7), debugfiles.KindDSYM); err != nil {
		t.Fatal(err)
	}
	if n := countBlobs(t, dir); n != 0 {
		t.Fatalf("blobs = %d after the last reference went", n)
	}
	if _, err := s.Delete(ctx, b.ID, id(7), debugfiles.KindDSYM); !errors.Is(err, debugfiles.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}

	// Overwriting a key with new content releases the old blob.
	if _, err := s.Put(ctx, a, id(8), debugfiles.KindDartELF, strings.NewReader("old"), debugfiles.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, a, id(8), debugfiles.KindDartELF, strings.NewReader("new"), debugfiles.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := countBlobs(t, dir); n != 1 || string(readAll(t, s, a, id(8), debugfiles.KindDartELF)) != "new" {
		t.Fatalf("after overwrite: %d blobs", n)
	}
	// Same content under the same key again: one blob, one row.
	if _, err := s.Put(ctx, a, id(8), debugfiles.KindDartELF, strings.NewReader("new"), debugfiles.PutOptions{}); err != nil || countBlobs(t, dir) != 1 {
		t.Fatalf("re-upload: %v, %d blobs", err, countBlobs(t, dir))
	}
}

func TestBlobConcurrentPut(t *testing.T) {
	pool, a := newDB(t)
	ctx := t.Context()
	dir := t.TempDir()
	s := debugfiles.New(dir, pool)
	body := content(3<<20, 4)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			_, err := s.Put(ctx, a, id(100+i), debugfiles.KindDSYM, bytes.NewReader(body), debugfiles.PutOptions{})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := countBlobs(t, dir); n != 1 {
		t.Fatalf("blobs = %d", n)
	}
	for i := range 8 {
		if !bytes.Equal(readAll(t, s, a, id(100+i), debugfiles.KindDSYM), body) {
			t.Fatalf("key %d content differs", i)
		}
	}
	// Concurrent deletes of all but one and puts of the same content never
	// leave a row without its blob.
	for i := range 7 {
		wg.Go(func() { _, _ = s.Delete(ctx, a.ID, id(100+i), debugfiles.KindDSYM) })
		wg.Go(func() {
			_, _ = s.Put(ctx, a, id(200+i), debugfiles.KindDSYM, bytes.NewReader(body), debugfiles.PutOptions{})
		})
	}
	wg.Wait()
	for i := range 7 {
		if !bytes.Equal(readAll(t, s, a, id(200+i), debugfiles.KindDSYM), body) {
			t.Fatalf("key 200+%d lost its blob", i)
		}
	}
}

func TestBlobGC(t *testing.T) {
	pool, a := newDB(t)
	ctx := t.Context()
	dir := t.TempDir()
	s := debugfiles.New(dir, pool)
	kept, err := s.Put(ctx, a, id(1), debugfiles.KindDSYM, strings.NewReader("referenced"), debugfiles.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	write := func(content string, mtime time.Time) string {
		sum := sha256.Sum256([]byte(content))
		sha := hex.EncodeToString(sum[:])
		p := filepath.Join(dir, filepath.FromSlash(debugfiles.BlobRelPath(sha)))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return p
	}
	orphan := write("orphan", old)
	young := write("young orphan", time.Now())
	refPath := filepath.Join(dir, filepath.FromSlash(kept.RelPath))
	if err := os.Chtimes(refPath, old, old); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "debugfiles", "tmp", ".stage-dead")
	if err := os.WriteFile(tmp, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, old, old); err != nil {
		t.Fatal(err)
	}

	dry, err := s.GC(ctx, true)
	if err != nil || dry.Blobs != 3 || dry.Orphans != 1 || dry.Young != 1 || dry.Removed != 0 || dry.TmpFiles != 1 {
		t.Fatalf("dry GC = %+v, %v", dry, err)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatal("dry run removed the orphan")
	}
	rep, err := s.GC(ctx, false)
	if err != nil || rep.Removed != 1 || rep.Bytes != int64(len("orphan")) {
		t.Fatalf("GC = %+v, %v", rep, err)
	}
	for p, want := range map[string]bool{orphan: false, young: true, refPath: true, tmp: false} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", filepath.Base(p), err == nil, want)
		}
	}
}

func TestLegacyLayoutRow(t *testing.T) {
	pool, a := newDB(t)
	ctx := t.Context()
	dir := t.TempDir()
	s := debugfiles.New(dir, pool)
	rel := "debugfiles/" + a.SentryProject + "/" + id(9) + ".dart_elf"
	if err := os.MkdirAll(filepath.Join(dir, "debugfiles", a.SentryProject), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, rel), []byte("\x7fELF legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO debug_files (project_id, debug_id, kind, size, checksum, rel_path)
		VALUES ($1, $2, 'dart_elf', 11, repeat('a', 40), $3)`, a.ID, id(9), rel); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, s, a, id(9), debugfiles.KindDartELF); string(got) != "\x7fELF legacy" {
		t.Fatalf("legacy read %q", got)
	}
	// The nil-db store reads the same file.
	if got := readAll(t, debugfiles.New(dir, nil), a, id(9), debugfiles.KindDartELF); string(got) != "\x7fELF legacy" {
		t.Fatalf("legacy read without db %q", got)
	}
	info, err := s.Get(ctx, a.ID, id(9), debugfiles.KindDartELF)
	if err != nil || info.Codec != "" || info.StoredSize != 11 || info.BlobSHA256 != "" {
		t.Fatalf("legacy Get = %+v, %v", info, err)
	}
	// Re-uploading converts it and removes the legacy file, keeping created_at.
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := s.Put(ctx, a, id(9), debugfiles.KindDartELF, strings.NewReader("\x7fELF legacy"),
		debugfiles.PutOptions{CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, rel)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("legacy file kept: %v", err)
	}
	info, err = s.Get(ctx, a.ID, id(9), debugfiles.KindDartELF)
	if err != nil || info.Codec != debugfiles.CodecZstd || !info.CreatedAt.Equal(created) {
		t.Fatalf("converted = %+v, %v", info, err)
	}
	stats, err := s.Stats(ctx)
	if err != nil || len(stats) != 2 || stats[0].Kind != "" || stats[0].Rows != 1 || stats[0].Blobs != 1 || stats[1].Kind != "dart_elf" {
		t.Fatalf("Stats = %+v, %v", stats, err)
	}
}
