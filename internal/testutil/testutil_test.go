package testutil

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/store/ch"
)

func TestPG(t *testing.T) {
	var name string
	t.Run("temp db", func(t *testing.T) {
		pool := PG(t)
		if err := pool.QueryRow(context.Background(), "SELECT current_database()").Scan(&name); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(name, "hachi_test_") {
			t.Fatalf("connected to %q, want a hachi_test_ database", name)
		}
	})
	if name == "" {
		return // skipped or failed
	}
	admin, err := pgxpool.New(context.Background(), env("HACHI_TEST_PG_DSN", DefaultPGDSN))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var n int
	if err := admin.QueryRow(context.Background(), "SELECT count(*) FROM pg_database WHERE datname = $1", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("database %s not dropped by cleanup", name)
	}
}

func TestCH(t *testing.T) {
	var name string
	t.Run("temp db", func(t *testing.T) {
		conn := CH(t)
		if err := conn.QueryRow(context.Background(), "SELECT currentDatabase()").Scan(&name); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(name, "hachi_test_") {
			t.Fatalf("connected to %q, want a hachi_test_ database", name)
		}
		if err := conn.Exec(context.Background(), "CREATE TABLE t (x UInt8) ENGINE = Memory"); err != nil {
			t.Fatal(err)
		}
	})
	if name == "" {
		return
	}
	admin, err := ch.Open(env("HACHI_TEST_CH_DSN", DefaultCHDSN))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var n uint64
	if err := admin.QueryRow(context.Background(), "SELECT count() FROM system.databases WHERE name = ?", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("database %s not dropped by cleanup", name)
	}
}
