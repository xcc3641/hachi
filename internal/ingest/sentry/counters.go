package sentry

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// DB is the slice of *pgxpool.Pool the counter flusher uses.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ingest_counters kinds written here: items dropped by type (D2) and
// event / attachment items accepted into the queue.
const (
	counterKind  = "sentry_item_dropped"
	acceptedKind = "sentry_accepted"
)

const upsertCounter = `INSERT INTO ingest_counters (project_id, day, kind, reason, n)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (project_id, day, kind, reason) DO UPDATE SET n = ingest_counters.n + EXCLUDED.n`

// knownItemTypes are counted under their own name. Anything else counts as
// "unknown", so a client cannot grow the counter map without bound.
var knownItemTypes = map[string]bool{
	"event": true, "attachment": true, "transaction": true, "span": true, "otel_span": true,
	"log": true, "otel_log": true, "session": true, "sessions": true, "client_report": true,
	"profile": true, "profile_chunk": true, "check_in": true, "statsd": true,
	"metric_buckets": true, "metric_meta": true, "trace_metric": true,
	"replay_event": true, "replay_recording": true, "replay_video": true,
	"user_report": true, "feedback": true, "security": true, "raw_security": true,
	"nel": true, "unreal_report": true, "form_data": true,
}

func counterReason(itemType string) string {
	if knownItemTypes[itemType] {
		return itemType
	}
	if strings.HasPrefix(itemType, "replay_") && len(itemType) <= 32 {
		return "replay_other"
	}
	return "unknown"
}

type counterKey struct {
	project int64
	day     string // UTC, YYYY-MM-DD
	kind    string // counterKind | acceptedKind
	reason  string
}

// counters accumulates dropped (and accepted) items in memory and flushes them to
// ingest_counters. A failed flush keeps the counts for the next one; ingest
// never waits on Postgres.
type counters struct {
	mu      sync.Mutex
	pending map[counterKey]int64
	total   map[int64]map[string]int64 // dropped since process start, for Snapshot
}

func newCounters() *counters {
	return &counters{pending: map[counterKey]int64{}, total: map[int64]map[string]int64{}}
}

func (c *counters) add(project int64, now time.Time, itemType string, n int64) {
	reason := counterReason(itemType)
	k := counterKey{project, now.UTC().Format(time.DateOnly), counterKind, reason}
	c.mu.Lock()
	c.pending[k] += n
	t := c.total[project]
	if t == nil {
		t = map[string]int64{}
		c.total[project] = t
	}
	t[reason] += n
	c.mu.Unlock()
}

// accepted counts event / attachment items that went into the queue.
func (c *counters) accepted(project int64, now time.Time, itemType string, n int64) {
	if n <= 0 || (itemType != "event" && itemType != "attachment") {
		return
	}
	k := counterKey{project, now.UTC().Format(time.DateOnly), acceptedKind, itemType}
	c.mu.Lock()
	c.pending[k] += n
	c.mu.Unlock()
}

func (c *counters) snapshot() map[int64]map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[int64]map[string]int64, len(c.total))
	for p, m := range c.total {
		cp := make(map[string]int64, len(m))
		for k, v := range m {
			cp[k] = v
		}
		out[p] = cp
	}
	return out
}

// flush writes pending counts. Rows whose project does not exist in
// Postgres (foreign key violation: dev keys, a deleted project) are dropped;
// any other error keeps that row and the rest for the next flush.
func (c *counters) flush(ctx context.Context, db DB, log *slog.Logger) error {
	c.mu.Lock()
	batch := c.pending
	c.pending = map[counterKey]int64{}
	c.mu.Unlock()
	if len(batch) == 0 || db == nil {
		c.mergeBack(batch)
		return nil
	}
	var firstErr error
	for k, n := range batch {
		if firstErr != nil {
			continue
		}
		day, _ := time.Parse(time.DateOnly, k.day)
		_, err := db.Exec(ctx, upsertCounter, k.project, day, k.kind, k.reason, n)
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			delete(batch, k)
		case errors.As(err, &pgErr) && pgErr.Code == "23503":
			log.Warn("sentry ingest: dropping counter for unknown project", "project_id", k.project, "reason", k.reason, "n", n)
			delete(batch, k)
		default:
			firstErr = err
		}
	}
	c.mergeBack(batch)
	return firstErr
}

func (c *counters) mergeBack(batch map[counterKey]int64) {
	if len(batch) == 0 {
		return
	}
	c.mu.Lock()
	for k, n := range batch {
		c.pending[k] += n
	}
	c.mu.Unlock()
}
