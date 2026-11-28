package pg

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Querier is satisfied by *pgxpool.Pool, *pgx.Conn and pgx.Tx.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// EnsureCrashEventPartitions creates the monthly (UTC) crash_events partitions
// covering every month from from's month through to's month, skipping those
// that exist. It returns the partitions it created; calling it again returns
// none. Safe to call concurrently. `hachi serve` calls it on start for this
// month + 2; the crash pipeline calls it for an event's month when an insert
// fails with IsNoPartition.
func EnsureCrashEventPartitions(ctx context.Context, q Querier, from, to time.Time) ([]string, error) {
	return collectNames(q.Query(ctx, `SELECT hachi_ensure_crash_event_partitions($1, $2)`, from, to))
}

// DropCrashEventPartitionsBefore drops every crash_events partition whose
// whole month ends at or before cutoff, and returns their names. The
// retention job (M3-9) passes now − the longest crash retention of any
// project; shorter per-project retention is a DELETE, not a partition drop.
func DropCrashEventPartitionsBefore(ctx context.Context, q Querier, cutoff time.Time) ([]string, error) {
	return collectNames(q.Query(ctx, `SELECT hachi_drop_crash_event_partitions_before($1)`, cutoff))
}

// IsNoPartition reports whether err is Postgres rejecting a crash_events row
// because no partition covers its ts.
func IsNoPartition(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23514" && strings.HasPrefix(pe.Message, "no partition of relation")
}

func collectNames(rows pgx.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, fmt.Errorf("pg: partitions: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("pg: partitions: %w", err)
	}
	return names, nil
}
