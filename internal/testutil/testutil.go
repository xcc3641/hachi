// Package testutil gives integration tests their own throwaway databases on
// the shared dev stack (deploy/dev). Every call creates a randomly named
// database and drops it in t.Cleanup; never write test data to the default
// databases.
//
// Env:
//
//	HACHI_TEST_PG_DSN      admin DSN (any existing db), default: dev compose 127.0.0.1:18200/postgres
//	HACHI_TEST_CH_DSN      admin DSN, default: dev compose 127.0.0.1:18202/default
//	HACHI_TEST_REQUIRE_DB  "1": unreachable database fails the test instead of skipping it
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/store/ch"
)

const (
	DefaultPGDSN = "postgres://hachi:hachi_dev_pw@127.0.0.1:18200/postgres?sslmode=disable"
	DefaultCHDSN = "clickhouse://hachi:hachi_dev_pw@127.0.0.1:18202/default"
)

const connectTimeout = 5 * time.Second

// PG returns a pool on a fresh, empty Postgres database.
func PG(t testing.TB) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	adminCfg, err := pgxpool.ParseConfig(env("HACHI_TEST_PG_DSN", DefaultPGDSN))
	if err != nil {
		t.Fatalf("testutil: HACHI_TEST_PG_DSN: %v", err)
	}
	admin, err := pgxpool.NewWithConfig(ctx, adminCfg)
	if err != nil {
		t.Fatalf("testutil: pg admin pool: %v", err)
	}
	pctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := admin.Ping(pctx); err != nil {
		admin.Close()
		unavailable(t, "postgres", err)
	}

	name := randomName()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		admin.Close()
		t.Fatalf("testutil: create pg database: %v", err)
	}

	cfg := adminCfg.Copy()
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("testutil: pg pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Errorf("testutil: drop pg database %s: %v", name, err)
		}
		admin.Close()
	})
	return pool
}

// CH returns a connection whose default database is a fresh, empty
// ClickHouse database, so unqualified table names land there.
func CH(t testing.TB) driver.Conn {
	t.Helper()
	ctx := context.Background()

	opts, err := ch.Options(env("HACHI_TEST_CH_DSN", DefaultCHDSN))
	if err != nil {
		t.Fatalf("testutil: HACHI_TEST_CH_DSN: %v", err)
	}
	admin, err := ch.OpenOptions(opts)
	if err != nil {
		t.Fatalf("testutil: ch admin conn: %v", err)
	}
	pctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := admin.Ping(pctx); err != nil {
		admin.Close()
		unavailable(t, "clickhouse", err)
	}

	name := randomName()
	if err := admin.Exec(ctx, "CREATE DATABASE `"+name+"`"); err != nil {
		admin.Close()
		t.Fatalf("testutil: create ch database: %v", err)
	}

	dbOpts := *opts
	dbOpts.Auth.Database = name
	conn, err := ch.OpenOptions(&dbOpts)
	if err != nil {
		t.Fatalf("testutil: ch conn: %v", err)
	}
	t.Cleanup(func() {
		conn.Close()
		if err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS `"+name+"` SYNC"); err != nil {
			t.Errorf("testutil: drop ch database %s: %v", name, err)
		}
		admin.Close()
	})
	return conn
}

func unavailable(t testing.TB, what string, err error) {
	t.Helper()
	if os.Getenv("HACHI_TEST_REQUIRE_DB") == "1" {
		t.Fatalf("testutil: %s unreachable and HACHI_TEST_REQUIRE_DB=1: %v", what, err)
	}
	t.Skipf("testutil: %s unreachable (run `make dev-up`): %v", what, err)
}

// randomName is safe as an unquoted identifier in both databases.
func randomName() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "hachi_test_" + hex.EncodeToString(b[:])
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
