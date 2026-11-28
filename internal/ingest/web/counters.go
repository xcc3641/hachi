package web

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Counter kinds in ingest_counters (migration 0090).
const (
	KindAccepted = "web_accepted" // reason: event | identify
	KindBot      = "web_bot"      // reason: bot | no_ua
	KindRejected = "web_rejected" // reason: bad_request | disabled | rate_limited | too_large
)

// Execer is the part of *pgxpool.Pool the counter flush uses.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type counterKey struct {
	project int64
	day     string // UTC date
	kind    string
	reason  string
}

// counters keeps per (project, UTC day, kind, reason) deltas in memory until
// a flush writes them; requests never wait for Postgres.
type counters struct {
	mu      sync.Mutex
	pending map[counterKey]int64
	total   map[string]int64 // kind + "/" + reason, since start (tests, logs)
}

func newCounters() *counters {
	return &counters{pending: map[counterKey]int64{}, total: map[string]int64{}}
}

func (c *counters) add(project int64, now time.Time, kind, reason string) {
	c.mu.Lock()
	c.total[kind+"/"+reason]++
	if project > 0 {
		c.pending[counterKey{project, now.UTC().Format(time.DateOnly), kind, reason}]++
	}
	c.mu.Unlock()
}

func (c *counters) get(kind, reason string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.total[kind+"/"+reason]
}

const upsertCounter = `INSERT INTO ingest_counters (project_id, day, kind, reason, n) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (project_id, day, kind, reason) DO UPDATE SET n = ingest_counters.n + EXCLUDED.n`

// flush writes the deltas. Unreachable Postgres: the rest stays for the
// next flush. Rows Postgres refuses for good (FK: project deleted; CHECK)
// are dropped with a warning.
func (c *counters) flush(ctx context.Context, db Execer, log *slog.Logger) error {
	c.mu.Lock()
	p := c.pending
	c.pending = map[counterKey]int64{}
	c.mu.Unlock()
	var first error
	for k, n := range p {
		_, err := db.Exec(ctx, upsertCounter, k.project, k.day, k.kind, k.reason, n)
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
		case errors.As(err, &pgErr) && (pgErr.Code == "23503" || pgErr.Code == "23514"):
			log.Warn("web ingest counter dropped", "project_id", k.project, "kind", k.kind, "reason", k.reason, "n", n, "err", err)
		default:
			first = err
		}
		if first != nil {
			break
		}
		delete(p, k)
	}
	c.mu.Lock()
	for k, n := range p {
		c.pending[k] += n
	}
	c.mu.Unlock()
	return first
}
