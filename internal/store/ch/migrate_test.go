package ch_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/testutil"
)

// testCred is what testutil.CH connects with.
func testCred(t *testing.T) ch.Credentials {
	t.Helper()
	dsn := os.Getenv("HACHI_TEST_CH_DSN")
	if dsn == "" {
		dsn = testutil.DefaultCHDSN
	}
	c, err := ch.CredentialsFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// migrated returns a fresh database with every migration applied.
func migrated(t *testing.T) driver.Conn {
	t.Helper()
	conn := testutil.CH(t)
	if err := ch.Migrate(context.Background(), conn, testCred(t)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return conn
}

func TestEmbeddedMigrationsLoad(t *testing.T) {
	ms, err := ch.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 || ms[0].Version != 1 {
		t.Fatalf("embedded: %+v", ms)
	}
	for _, m := range ms {
		if m.Version > 19 {
			t.Errorf("%s: M0-5 owns 0001–0019 only (D9)", m.Name)
		}
		for i, s := range m.Statements {
			if strings.HasSuffix(s, ";") {
				t.Errorf("%s statement %d keeps its ';'", m.Name, i+1)
			}
			if strings.HasPrefix(s, "CREATE ") && !strings.Contains(s, "IF NOT EXISTS") {
				t.Errorf("%s statement %d: CREATE without IF NOT EXISTS is not re-runnable", m.Name, i+1)
			}
		}
	}
}

func ledger(t *testing.T, conn driver.Conn) string {
	t.Helper()
	rows, err := conn.Query(context.Background(), `SELECT version, name, checksum FROM schema_migrations FINAL ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var v uint32
		var n, c string
		if err := rows.Scan(&v, &n, &c); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%d %s %s\n", v, n, c)
	}
	return b.String()
}

func TestMigrateTwiceAndStatus(t *testing.T) {
	ctx := context.Background()
	conn := testutil.CH(t)

	st, err := ch.Status(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range st {
		if s.State != ch.StatePending {
			t.Fatalf("empty db: %+v", s)
		}
	}

	if err := ch.Migrate(ctx, conn, testCred(t)); err != nil {
		t.Fatalf("first: %v", err)
	}
	before := ledger(t, conn)
	if err := ch.Migrate(ctx, conn, testCred(t)); err != nil {
		t.Fatalf("second: %v", err)
	}
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	ms, _ := ch.Migrations()
	if after := ledger(t, conn); after != before || n != uint64(len(ms)) {
		t.Fatalf("second run changed the ledger (%d rows):\n%s\n---\n%s", n, before, after)
	}

	st, err = ch.Status(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != len(ms) {
		t.Fatalf("status: %d rows, want %d", len(st), len(ms))
	}
	for _, s := range st {
		if s.State != ch.StateApplied || s.AppliedAt == nil {
			t.Errorf("after migrate: %+v", s)
		}
	}

	for _, obj := range []string{"events", "profiles", "aliases", "event_names", "property_keys", "daily_users",
		"event_names_mv", "property_keys_events_mv", "property_keys_profiles_mv", "daily_users_mv", "dict_alias", "dict_alias_key"} {
		var c uint64
		if err := conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?`, obj).Scan(&c); err != nil || c != 1 {
			t.Errorf("%s: count=%d err=%v", obj, c, err)
		}
	}
}

// A file that failed half-way leaves objects behind but no ledger row; the
// next run re-executes the whole file and must not trip over them.
func TestMigrateResumesAfterPartialFile(t *testing.T) {
	ctx := context.Background()
	conn := migrated(t)
	if err := conn.Exec(ctx, `DELETE FROM schema_migrations WHERE version >= 3`); err != nil {
		t.Fatal(err)
	}
	st, _ := ch.Status(ctx, conn)
	if st[2].State != ch.StatePending {
		t.Fatalf("after delete: %+v", st[2])
	}
	if err := ch.Migrate(ctx, conn, testCred(t)); err != nil {
		t.Fatalf("resume: %v", err)
	}
	st, _ = ch.Status(ctx, conn)
	for _, s := range st {
		if s.State != ch.StateApplied {
			t.Errorf("after resume: %+v", s)
		}
	}
}

func TestMigrateRefusesModifiedFile(t *testing.T) {
	ctx := context.Background()
	conn := migrated(t)
	if err := conn.Exec(ctx, `INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (1, '0001_events', 'deadbeef', now64(3) - 3600)`); err != nil {
		t.Fatal(err)
	}
	err := ch.Migrate(ctx, conn, testCred(t))
	if err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("want refusal, got %v", err)
	}
	st, _ := ch.Status(ctx, conn)
	if st[0].State != ch.StateModified {
		t.Fatalf("status: %+v", st[0])
	}
}

func TestReadyRun(t *testing.T) {
	conn := testutil.CH(t)
	r := ch.NewReady()
	if r.IsReady() {
		t.Fatal("ready before Run")
	}
	if err := r.Run(context.Background(), conn, testCred(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.Done():
	default:
		t.Fatal("Done not closed")
	}
	if !r.IsReady() || r.Wait(context.Background()) != nil {
		t.Fatal("not ready after Run")
	}
}

func TestReadyRunStopsOnCancel(t *testing.T) {
	// Unreachable server: Run keeps retrying until ctx ends.
	conn, err := ch.Open("clickhouse://u:p@127.0.0.1:1/x")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(context.Background())
	r := ch.NewReady()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, conn, ch.Credentials{}) }()
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	if r.IsReady() {
		t.Fatal("ready without a successful migrate")
	}
}
