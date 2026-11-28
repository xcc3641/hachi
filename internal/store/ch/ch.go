// Package ch owns the ClickHouse native-protocol connection. Migrations live elsewhere.
package ch

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Options parses a native-protocol DSN (clickhouse://user:pass@host:9000/db).
func Options(dsn string) (*clickhouse.Options, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("ch: parse dsn: %w", err)
	}
	if opts.DialTimeout == 0 || opts.DialTimeout > 5*time.Second {
		opts.DialTimeout = 5 * time.Second
	}
	return opts, nil
}

// Open builds a connection pool from dsn. Like pg.Open it does not require the
// server to be up: connections are dialed on demand, so the pool recovers by
// itself once the server comes back. Use Ping to check reachability.
func Open(dsn string) (driver.Conn, error) {
	opts, err := Options(dsn)
	if err != nil {
		return nil, err
	}
	return OpenOptions(opts)
}

// OpenOptions is Open for already-parsed options.
func OpenOptions(opts *clickhouse.Options) (driver.Conn, error) {
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("ch: open: %w", err)
	}
	return conn, nil
}

// Ping checks that the server answers.
func Ping(ctx context.Context, conn driver.Conn) error {
	return conn.Ping(ctx)
}
