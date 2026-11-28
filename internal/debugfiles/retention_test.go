// Ported from crashlite internal/debugfiles/retention_test.go @7ce0ebf (author: Hugo).

package debugfiles_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/debugfiles"
)

type fileSpec struct {
	project  debugfiles.Project
	debugID  string
	kind     debugfiles.Kind
	age      int // days since upload
	usedDays int // days since last use; -1 = never
}

func seed(t *testing.T, pool *pgxpool.Pool, dir string, s *debugfiles.Store, files []fileSpec) {
	t.Helper()
	ctx := t.Context()
	for _, f := range files {
		if _, err := s.Put(ctx, f.project, f.debugID, f.kind, strings.NewReader("\x7fELF "+f.debugID), debugfiles.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		created := time.Now().AddDate(0, 0, -f.age)
		var used any
		if f.usedDays >= 0 {
			used = time.Now().AddDate(0, 0, -f.usedDays)
		}
		if _, err := pool.Exec(ctx, `UPDATE debug_files SET created_at=$4, last_used_at=$5
			WHERE project_id=$1 AND debug_id=$2 AND kind=$3`, f.project.ID, f.debugID, string(f.kind), created, used); err != nil {
			t.Fatal(err)
		}
	}
}

func id(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", n) }

func exists(t *testing.T, pool *pgxpool.Pool, s *debugfiles.Store, p debugfiles.Project, debugID string, kind debugfiles.Kind) bool {
	f, err := s.Open(context.Background(), p, debugID, kind)
	if errors.Is(err, debugfiles.ErrNotFound) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM debug_files WHERE project_id=$1 AND debug_id=$2 AND kind=$3`, p.ID, debugID, string(kind)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%s/%s: file on disk but %d rows", debugID, kind, n)
	}
	return true
}

func TestStorePurge(t *testing.T) {
	pool, p := newDB(t)
	ctx := t.Context()
	other := createProject(t, pool, "debugfiles-retention-other")
	dir := t.TempDir()
	s := debugfiles.New(dir, pool)
	seed(t, pool, dir, s, []fileSpec{
		{p, id(1), debugfiles.KindDartELF, 400, -1},       // old, unused, not latest → deleted
		{p, id(2), debugfiles.KindDartELF, 300, 10},       // old but used recently → kept
		{p, id(3), debugfiles.KindDartELF, 250, -1},       // old, unused → deleted, with its map
		{p, id(3), debugfiles.KindDartSymbolMap, 250, -1}, //
		{p, id(3), debugfiles.KindProguard, 250, -1},      // old, unused proguard mapping → deleted too
		{p, id(4), debugfiles.KindDSYM, 200, 200},         // old, used long ago, but 2nd latest → kept
		{p, id(5), debugfiles.KindDartELF, 5, -1},         // recent → kept
		{p, id(5), debugfiles.KindProguard, 5, -1},        // recent proguard mapping → kept
		{other, id(6), debugfiles.KindDartELF, 900, -1},   // the other project's only build → kept
	})

	if rep, err := s.Purge(ctx, debugfiles.Policy{UnusedDays: 0, KeepLatest: 0}, false); err != nil || rep.Files != 0 {
		t.Fatalf("disabled policy deleted %d files (err %v)", rep.Files, err)
	}
	policy := debugfiles.Policy{UnusedDays: 180, KeepLatest: 2}
	dry, err := s.Purge(ctx, policy, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Candidates) != 4 || dry.Files != 0 || !dry.DryRun {
		t.Fatalf("dry run = %d candidates, %d deleted; want 4, 0", len(dry.Candidates), dry.Files)
	}
	if !exists(t, pool, s, p, id(1), debugfiles.KindDartELF) {
		t.Fatal("dry run deleted a file")
	}
	rep, err := s.Purge(ctx, policy, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Files != 4 || rep.Bytes == 0 {
		t.Fatalf("purged %d files / %d bytes, want 4 files", rep.Files, rep.Bytes)
	}
	want := []struct {
		project debugfiles.Project
		id      string
		kind    debugfiles.Kind
		kept    bool
	}{
		{p, id(1), debugfiles.KindDartELF, false},
		{p, id(2), debugfiles.KindDartELF, true},
		{p, id(3), debugfiles.KindDartELF, false},
		{p, id(3), debugfiles.KindDartSymbolMap, false},
		{p, id(3), debugfiles.KindProguard, false},
		{p, id(4), debugfiles.KindDSYM, true},
		{p, id(5), debugfiles.KindDartELF, true},
		{p, id(5), debugfiles.KindProguard, true},
		{other, id(6), debugfiles.KindDartELF, true},
	}
	for _, w := range want {
		if got := exists(t, pool, s, w.project, w.id, w.kind); got != w.kept {
			t.Errorf("%s %s kept=%v, want %v", w.id, w.kind, got, w.kept)
		}
	}
	// A second pass has nothing left to do.
	if rep, _ := s.Purge(ctx, policy, false); rep.Files != 0 || len(rep.Candidates) != 0 {
		t.Fatalf("second pass purged %d files", rep.Files)
	}
}

// TestExpired covers the pure rule without a database, including the
// default 90 days / 10 latest debug ids.
func TestExpired(t *testing.T) {
	now := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	day := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	used := func(n int) *time.Time { u := day(n); return &u }
	var files []debugfiles.Info
	// Project 1: 15 builds uploaded 100..114 days ago, never used; each
	// debug id has two kinds, which count as one of the latest 10.
	for i := 0; i < 15; i++ {
		files = append(files, debugfiles.Info{ProjectID: 1, DebugID: id(i), Kind: debugfiles.KindDSYM, CreatedAt: day(100 + i)})
	}
	for i := 0; i < 15; i++ {
		files = append(files, debugfiles.Info{ProjectID: 1, DebugID: id(i), Kind: debugfiles.KindDartSymbolMap, CreatedAt: day(100 + i)})
	}
	// One of the 5 oldest was used 10 days ago (its map was not).
	files[13].LastUsedAt = used(10)
	// Project 2: one ancient build.
	files = append(files, debugfiles.Info{ProjectID: 2, DebugID: id(99), Kind: debugfiles.KindDartELF, CreatedAt: day(1000)})

	got := debugfiles.Expired(files, debugfiles.DefaultPolicy, now)
	var ids []string
	for _, f := range got {
		ids = append(ids, f.DebugID)
	}
	want := []string{id(10), id(11), id(12), id(14), id(10), id(11), id(12), id(13), id(14)}
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Fatalf("Expired = %v, want %v", ids, want)
	}
	if got := debugfiles.Expired(files, debugfiles.Policy{}, now); got != nil {
		t.Fatalf("disabled policy selected %d", len(got))
	}
	// Exactly at the cutoff is not older than it.
	edge := []debugfiles.Info{{ProjectID: 3, DebugID: id(1), Kind: debugfiles.KindDSYM, CreatedAt: day(90)}}
	if got := debugfiles.Expired(edge, debugfiles.DefaultPolicy, now); len(got) != 0 {
		t.Fatal("file uploaded exactly 90 days ago was selected")
	}
}

func TestPolicyFromEnv(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if p := debugfiles.PolicyFromEnv(get); p != (debugfiles.Policy{UnusedDays: 90, KeepLatest: 10}) {
		t.Fatalf("default = %+v", p)
	}
	env[debugfiles.EnvUnusedDays], env[debugfiles.EnvKeepLatest] = "30", " 3 "
	if p := debugfiles.PolicyFromEnv(get); p != (debugfiles.Policy{UnusedDays: 30, KeepLatest: 3}) {
		t.Fatalf("env = %+v", p)
	}
	env[debugfiles.EnvUnusedDays], env[debugfiles.EnvKeepLatest] = "-1", "x"
	if p := debugfiles.PolicyFromEnv(get); p != debugfiles.DefaultPolicy {
		t.Fatalf("bad env = %+v", p)
	}
}

func TestStoreTouchLastUsed(t *testing.T) {
	pool, p := newDB(t)
	ctx := t.Context()
	s := debugfiles.New(t.TempDir(), pool)
	if _, err := s.Put(ctx, p, id(42), debugfiles.KindDartELF, strings.NewReader("\x7fELF"), debugfiles.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchLastUsed(ctx, p, strings.ToUpper(id(42)), debugfiles.KindDartELF); err != nil {
		t.Fatal(err)
	}
	var used *time.Time
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM debug_files WHERE project_id=$1 AND debug_id=$2`, p.ID, id(42)).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if used == nil || time.Since(*used) > time.Minute {
		t.Fatalf("last_used_at = %v", used)
	}
	// At most one write a day: a recent touch is not rewritten.
	old := time.Now().Add(-time.Hour)
	if _, err := pool.Exec(ctx, `UPDATE debug_files SET last_used_at=$2 WHERE project_id=$1`, p.ID, old); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchLastUsed(ctx, p, id(42), debugfiles.KindDartELF); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT last_used_at FROM debug_files WHERE project_id=$1`, p.ID).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if used.Sub(old).Abs() > time.Millisecond {
		t.Fatalf("touch within a day rewrote last_used_at: %v -> %v", old, used)
	}
	// Unknown key is not an error.
	if err := s.TouchLastUsed(ctx, p, id(43), debugfiles.KindDartELF); err != nil {
		t.Fatal(err)
	}
}

func TestPruneStaleFiles(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "proj-a", "old")
	fresh := filepath.Join(dir, "proj-b", "fresh")
	for _, p := range []string{old, fresh} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("chunk"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	files, bytes, err := debugfiles.PruneStaleFiles(dir, 2*time.Hour)
	if err != nil || files != 1 || bytes != 5 {
		t.Fatalf("PruneStaleFiles = %d, %d, %v", files, bytes, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("stale chunk kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("fresh chunk removed")
	}
	if files, _, err := debugfiles.PruneStaleFiles(filepath.Join(dir, "missing"), time.Hour); err != nil || files != 0 {
		t.Fatalf("missing dir: %d, %v", files, err)
	}
}
