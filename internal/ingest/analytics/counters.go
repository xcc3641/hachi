package analytics

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/xcc3641/hachi/pkg/api"
)

// Execer is the part of *pgxpool.Pool the counter flush uses.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// RejectCount is one row of Handler.Rejected: lines rejected for a project
// and reason since the process started.
type RejectCount struct {
	ProjectID int64            `json:"project_id"`
	Reason    api.RejectReason `json:"reason"`
	N         int64            `json:"n"`
}

type totalKey struct {
	project int64
	reason  api.RejectReason
}

type dayKey struct {
	project int64
	day     string // UTC date, YYYY-MM-DD
	kind    string // kindRejected | kindAccepted
	reason  string
}

// ingest_counters kinds written here: rejected lines (reason = RejectReason)
// and accepted records (reason = "records").
const (
	kindRejected = "rejected"
	kindAccepted = "batch_accepted"
)

// counters accumulates rejections and accepted records in memory. total
// (rejections only) only grows (snapshot); pending is the delta not yet
// written to ingest_counters.
type counters struct {
	mu      sync.Mutex
	total   map[totalKey]int64
	pending map[dayKey]int64
}

func newCounters() *counters {
	return &counters{total: map[totalKey]int64{}, pending: map[dayKey]int64{}}
}

func (c *counters) add(project int64, day string, rej []api.Rejection) {
	if len(rej) == 0 {
		return
	}
	c.mu.Lock()
	for _, r := range rej {
		c.total[totalKey{project, r.Reason}]++
		c.pending[dayKey{project, day, kindRejected, string(r.Reason)}]++
	}
	c.mu.Unlock()
}

// accepted counts records of a 200 batch that went into the queue.
func (c *counters) accepted(project int64, day string, n int) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	c.pending[dayKey{project, day, kindAccepted, "records"}] += int64(n)
	c.mu.Unlock()
}

func (c *counters) snapshot() []RejectCount {
	c.mu.Lock()
	out := make([]RejectCount, 0, len(c.total))
	for k, n := range c.total {
		out = append(out, RejectCount{ProjectID: k.project, Reason: k.reason, N: n})
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}

func (c *counters) take() map[dayKey]int64 {
	c.mu.Lock()
	p := c.pending
	c.pending = map[dayKey]int64{}
	c.mu.Unlock()
	return p
}

func (c *counters) putBack(p map[dayKey]int64) {
	c.mu.Lock()
	for k, n := range p {
		c.pending[k] += n
	}
	c.mu.Unlock()
}

const (
	upsertCounter = `INSERT INTO ingest_counters (project_id, day, kind, reason, n) VALUES ($1, $2, 'rejected', $3, $4)
ON CONFLICT (project_id, day, kind, reason) DO UPDATE SET n = ingest_counters.n + EXCLUDED.n`
	upsertAccepted = `INSERT INTO ingest_counters (project_id, day, kind, reason, n) VALUES ($1, $2, 'batch_accepted', $3, $4)
ON CONFLICT (project_id, day, kind, reason) DO UPDATE SET n = ingest_counters.n + EXCLUDED.n`
)

// flush writes the pending deltas. Rows that fail because Postgres is
// unreachable stay pending for the next flush; rows Postgres refuses for good
// (the project does not exist: dev keys, deleted project) are dropped, or they
// would retry forever. It returns the error that stopped the flush, nil when
// every row was written or dropped.
func (c *counters) flush(ctx context.Context, db Execer, log *slog.Logger) error {
	p := c.take()
	if len(p) == 0 {
		return nil
	}
	var first error
	for k, n := range p {
		sql := upsertCounter
		if k.kind == kindAccepted {
			sql = upsertAccepted
		}
		_, err := db.Exec(ctx, sql, k.project, k.day, k.reason, n)
		if err == nil {
			delete(p, k)
			continue
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == "23503" || pgErr.Code == "23514") { // FK / CHECK
			log.Warn("ingest counter dropped", "project_id", k.project, "kind", k.kind, "reason", k.reason, "n", n, "err", err)
			delete(p, k)
			continue
		}
		first = err
		break // Postgres unreachable: keep the rest for the next flush
	}
	c.putBack(p)
	return first
}

// utcDay formats ms as a UTC date for ingest_counters.day.
func utcDay(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.DateOnly) }
