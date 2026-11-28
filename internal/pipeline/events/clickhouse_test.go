package events

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/testutil"
)

func migratedCH(t *testing.T) driver.Conn {
	t.Helper()
	conn := testutil.CH(t)
	dsn := os.Getenv("HACHI_TEST_CH_DSN")
	if dsn == "" {
		dsn = testutil.DefaultCHDSN
	}
	cred, err := ch.CredentialsFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.Migrate(context.Background(), conn, cred); err != nil {
		t.Fatal(err)
	}
	return conn
}

func chCount(t *testing.T, conn driver.Conn, final string) uint64 {
	t.Helper()
	var n uint64
	if err := conn.QueryRow(context.Background(), "SELECT count() FROM events "+final).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// runUntilCommitted runs a consumer against the real ClickHouse until the
// checkpoint reaches seq.
func runUntilCommitted(t *testing.T, sp *spool.Spool, conn driver.Conn, seq uint64) *Consumer {
	t.Helper()
	c := New(Options{Spool: sp, Conn: conn, Ready: readyNow{}, Log: quiet(), MaxWait: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	waitFor(t, "commit", func() bool { return committed(sp) == seq })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return c
}

// The same queue consumed twice (checkpoint lost → full replay) leaves
// count() FINAL unchanged: rows are identical and collapse.
func TestReplayDoesNotDoubleCount(t *testing.T) {
	conn := migratedCH(t)
	dir := t.TempDir()
	o := spool.DefaultOptions()
	o.Consumers = []string{ConsumerName, "people"}
	o.Sync = spool.SyncPlain
	o.CleanupInterval = 0
	sp, err := spool.Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	var ps [][]byte
	for i := 1; i <= 1500; i++ {
		ps = append(ps, track(t, i))
	}
	appendAll(t, sp, ps...)
	last := sp.Stats().LastSeq
	runUntilCommitted(t, sp, conn, last)
	if n := chCount(t, conn, "FINAL"); n != 1500 {
		t.Fatalf("first pass: %d", n)
	}
	sp.Close()

	// Lose the checkpoint and replay everything.
	if err := removeCheckpoint(dir); err != nil {
		t.Fatal(err)
	}
	sp, err = spool.Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()
	if committed(sp) != 0 {
		t.Fatal("checkpoint survived")
	}
	runUntilCommitted(t, sp, conn, last)
	if n := chCount(t, conn, ""); n < 1500 {
		t.Fatalf("count() after replay: %d", n)
	}
	if n := chCount(t, conn, "FINAL"); n != 1500 {
		t.Fatalf("count() FINAL after replay: %d, want 1500", n)
	}
	if err := conn.Exec(context.Background(), "OPTIMIZE TABLE events FINAL"); err != nil {
		t.Fatal(err)
	}
	if n := chCount(t, conn, ""); n != 1500 {
		t.Fatalf("count() after OPTIMIZE FINAL: %d", n)
	}
}

// A record goes through Encode → queue → consumer → ClickHouse with every
// field intact, big integers included.
func TestEndToEndRowFidelity(t *testing.T) {
	conn := migratedCH(t)
	sp := openSpool(t)
	rec, err := analytics.Decode([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := analytics.Encode(rec)
	appendAll(t, sp, b)
	runUntilCommitted(t, sp, conn, 1)

	var (
		id, name, env, country, props, imp string
		ts, rcv                            time.Time
		tz                                 *int16
		big                                string
	)
	err = conn.QueryRow(context.Background(), `SELECT toString(event_id), name, environment, country, toJSONString(props), import_source, ts, received_at, tz_offset,
toString(props.order_id) FROM events`).Scan(&id, &name, &env, &country, &props, &imp, &ts, &rcv, &tz, &big)
	if err != nil {
		t.Fatal(err)
	}
	if id != rec.ID || name != "export_done" || env != "production" || country != "JP" || imp != "" {
		t.Errorf("columns: %s %s %s %s %q", id, name, env, country, imp)
	}
	if ts.UnixMilli() != rec.TS || rcv.UnixMilli() != rec.ReceivedAt || tz == nil || *tz != 540 {
		t.Errorf("ts %v rcv %v tz %v", ts, rcv, tz)
	}
	if big != "12345678901234567890" {
		t.Errorf("big integer: %q (props %s)", big, props)
	}
}

func removeCheckpoint(dir string) error {
	return os.Remove(filepath.Join(dir, ConsumerName+".ckpt"))
}
