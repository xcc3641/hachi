package pg

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/testutil"
)

func TestLoadMigrations(t *testing.T) {
	ok := fstest.MapFS{
		"0002_b.sql": {Data: []byte("SELECT 2")},
		"0001_a.sql": {Data: []byte("SELECT 1")},
		"README.md":  {Data: []byte("ignored")},
	}
	ms, err := loadMigrations(ok)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Name != "0001_a" || ms[1].Version != 2 || len(ms[0].Checksum) != 64 {
		t.Fatalf("got %+v", ms)
	}

	for name, fsys := range map[string]fstest.MapFS{
		"bad name":  {"1_a.sql": {Data: []byte("x")}},
		"uppercase": {"0001_A.sql": {Data: []byte("x")}},
		"zero":      {"0000_a.sql": {Data: []byte("x")}},
		"duplicate": {"0001_a.sql": {Data: []byte("x")}, "0001_b.sql": {Data: []byte("y")}},
	} {
		if _, err := loadMigrations(fsys); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestEmbeddedMigrationsLoad(t *testing.T) {
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 || ms[0].Version != 1 {
		t.Fatalf("embedded: %+v", ms)
	}
	for i := 1; i < len(ms); i++ {
		if ms[i].Version <= ms[i-1].Version {
			t.Errorf("%s: versions must be strictly increasing", ms[i].Name)
		}
	}
}

func TestMigrateEmptyDBTwice(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("first: %v", err)
	}
	before := ledger(t, pool)
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second: %v", err)
	}
	if after := ledger(t, pool); after != before {
		t.Fatalf("second run changed schema_migrations:\n%s\n---\n%s", before, after)
	}

	st, err := Status(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	ms, _ := Migrations()
	if len(st) != len(ms) {
		t.Fatalf("status has %d rows, want %d", len(st), len(ms))
	}
	for _, s := range st {
		if s.State != StateApplied || s.AppliedAt == nil {
			t.Errorf("%s: %s", s.Name, s.State)
		}
	}
}

func TestMigrateConcurrent(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = Migrate(ctx, pool) }()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("migrate %d: %v", i, err)
		}
	}
	ms, _ := Migrations()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(ms) {
		t.Fatalf("schema_migrations has %d rows, want %d", n, len(ms))
	}
}

func TestMigrateRefusesModifiedFile(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()

	v1 := fstest.MapFS{"0001_t.sql": {Data: []byte("CREATE TABLE t (a int);")}}
	ms, err := loadMigrations(v1)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, pool, ms); err != nil {
		t.Fatal(err)
	}

	v2 := fstest.MapFS{
		"0001_t.sql": {Data: []byte("CREATE TABLE t (a bigint);")},
		"0002_u.sql": {Data: []byte("CREATE TABLE u (a int);")},
	}
	ms2, _ := loadMigrations(v2)
	err = migrate(ctx, pool, ms2)
	if err == nil || !strings.Contains(err.Error(), "0001_t") {
		t.Fatalf("want refusal naming 0001_t, got %v", err)
	}
	var u bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('u') IS NOT NULL`).Scan(&u); err != nil {
		t.Fatal(err)
	}
	if u {
		t.Fatal("0002 must not run when 0001 was modified")
	}

	st, err := status(ctx, pool, ms2)
	if err != nil {
		t.Fatal(err)
	}
	if st[0].State != StateModified || st[1].State != StatePending {
		t.Fatalf("status %+v", st)
	}
}

func TestMigrateFailedFileRollsBack(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()

	ms, _ := loadMigrations(fstest.MapFS{
		"0001_ok.sql":  {Data: []byte("CREATE TABLE ok (a int);")},
		"0002_bad.sql": {Data: []byte("CREATE TABLE half (a int); SELECT no_such_function();")},
	})
	if err := migrate(ctx, pool, ms); err == nil || !strings.Contains(err.Error(), "0002_bad") {
		t.Fatalf("want error naming 0002_bad, got %v", err)
	}
	var ok, half bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('ok') IS NOT NULL, to_regclass('half') IS NOT NULL`).Scan(&ok, &half); err != nil {
		t.Fatal(err)
	}
	if !ok || half {
		t.Fatalf("ok=%v half=%v: 0001 must stay, 0002 must roll back whole", ok, half)
	}
	st, _ := status(ctx, pool, ms)
	if st[0].State != StateApplied || st[1].State != StatePending {
		t.Fatalf("status %+v", st)
	}
}

func TestStatusUnknownVersionIsTolerated(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()

	newer, _ := loadMigrations(fstest.MapFS{
		"0001_a.sql": {Data: []byte("SELECT 1;")},
		"0002_b.sql": {Data: []byte("SELECT 2;")},
	})
	if err := migrate(ctx, pool, newer); err != nil {
		t.Fatal(err)
	}
	older := newer[:1] // an older binary after a rollback
	if err := migrate(ctx, pool, older); err != nil {
		t.Fatalf("older binary must still start: %v", err)
	}
	st, err := status(ctx, pool, older)
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != 2 || st[1].State != StateUnknown {
		t.Fatalf("status %+v", st)
	}
}

func TestStatusOnEmptyDB(t *testing.T) {
	pool := testutil.PG(t)
	st, err := Status(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range st {
		if s.State != StatePending {
			t.Fatalf("%s: %s", s.Name, s.State)
		}
	}
	var exists bool
	_ = pool.QueryRow(context.Background(), `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists)
	if exists {
		t.Fatal("Status must not create schema_migrations")
	}
}

func TestMigrateOnStart(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()
	if err := MigrateOnStart(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	var n int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_inherits WHERE inhparent = 'crash_events'::regclass`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("want this month + 2 = 3 partitions at %s, got %d", now.Format("2006-01"), n)
	}
	if err := MigrateOnStart(ctx, pool); err != nil {
		t.Fatalf("second start: %v", err)
	}
}

// ledger renders schema_migrations so two runs can be compared exactly.
func ledger(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), `
		SELECT string_agg(version || ' ' || name || ' ' || checksum || ' ' || applied_at, E'\n' ORDER BY version)
		FROM schema_migrations`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

// An applied migration recorded with an accepted older checksum (a
// comment-only edit, legacy.go) neither blocks migrate nor shows as modified.
func TestMigrateAcceptsOlderChecksum(t *testing.T) {
	pool := testutil.PG(t)
	ctx := context.Background()

	old := []byte("CREATE TABLE t (a int); -- old comment")
	ms, err := loadMigrations(fstest.MapFS{"0001_t.sql": {Data: old}})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, pool, ms); err != nil {
		t.Fatal(err)
	}

	ms2, _ := loadMigrations(fstest.MapFS{
		"0001_t.sql": {Data: []byte("CREATE TABLE t (a int); -- new comment")},
		"0002_u.sql": {Data: []byte("CREATE TABLE u (a int);")},
	})
	ms2[0].Accepted = []string{ms[0].Checksum}
	if err := migrate(ctx, pool, ms2); err != nil {
		t.Fatalf("migrate with accepted checksum: %v", err)
	}
	st, err := status(ctx, pool, ms2)
	if err != nil {
		t.Fatal(err)
	}
	if st[0].State != StateApplied || st[1].State != StateApplied {
		t.Fatalf("status %+v", st)
	}
}
