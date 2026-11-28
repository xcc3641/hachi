// Package ingeststats serves GET /v1/stats/ingest: the disk queues (size,
// cap, full, per-consumer backlog and oldest pending record), the
// ingest_counters rows (accepted records and items, rejections, SDK drops,
// dropped Sentry items) and the events and crash consumers' snapshots. See
// docs/wire.md §8.8.
package ingeststats

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/pipeline/events"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/pkg/api"
)

// DB is the Postgres side: *pgxpool.Pool.
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Projects resolves a slug or numeric id: *auth.Service.
type Projects interface {
	ResolveProject(ctx context.Context, ref string) (auth.ProjectRef, error)
}

// Topic is one disk queue (D4): "analytics" or "sentry".
type Topic struct {
	Name  string
	Stats func() spool.Stats
}

// Options configure the handler. Auth, Projects, DB and Topics are required.
type Options struct {
	Auth     httpd.Authenticator // *auth.Service
	Projects Projects            // *auth.Service
	DB       DB
	Topics   []Topic
	Events   func() events.Snapshot // nil = consumer not running (events_consumer omitted)
	// Crash returns the crash consumer's snapshot; nil, or ok = false, while
	// it is not running (crash_pipeline omitted).
	Crash func() (crash.Snapshot, bool)
	Now   func() time.Time
}

// Handler serves GET /v1/stats/ingest.
type Handler struct{ o Options }

// New builds the handler; Register mounts it.
func New(o Options) *Handler {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Handler{o: o}
}

// Register mounts the route with token auth (viewer, per api.Routes).
func (h *Handler) Register(mux *http.ServeMux) {
	httpd.HandleFunc(mux, h.o.Auth, httpd.Route(http.MethodGet, api.PathStatsIngest), h.serve)
}

const (
	defaultWindow = 24 * time.Hour
	queryTimeout  = 5 * time.Second
)

func (h *Handler) serve(w http.ResponseWriter, r *http.Request) {
	out, err := h.Stats(r.Context(), r)
	if err != nil {
		httpd.WriteAPIError(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, out)
}

// Stats builds the response for an authenticated request (the principal is
// in r's context).
func (h *Handler) Stats(ctx context.Context, r *http.Request) (*api.IngestStats, error) {
	p, ok := httpd.PrincipalFrom(ctx)
	if !ok {
		return nil, api.Errorf(api.CodeUnauthorized, "no credentials")
	}
	var req api.IngestStatsRequest
	if err := api.DecodeQuery(r.URL.Query(), &req); err != nil {
		return nil, err
	}
	now := h.o.Now()
	since := req.SinceMs
	if since <= 0 {
		since = now.Add(-defaultWindow).UnixMilli()
	}

	// Project scope: one requested project, else the token's projects (nil = all).
	scope := p.ProjectIDs
	if req.Project != "" {
		pr, err := h.o.Projects.ResolveProject(ctx, req.Project)
		if err == nil {
			err = httpd.RequireProject(ctx, pr.ID)
		}
		if err != nil {
			return nil, err
		}
		scope = []int64{pr.ID}
	}

	out := &api.IngestStats{SinceMs: since, Spool: make([]api.SpoolStats, 0, len(h.o.Topics))}
	for _, t := range h.o.Topics {
		out.Spool = append(out.Spool, spoolStats(t.Name, t.Stats(), now))
	}
	counters, err := h.counters(ctx, since, scope)
	if err != nil {
		return nil, err
	}
	for _, c := range counters {
		switch c.Kind {
		case "rejected":
			out.BatchRejected = add(out.BatchRejected, c.Reason, c.N)
		case "sdk_dropped":
			out.SDKDropped = add(out.SDKDropped, c.Reason, c.N)
		case "sentry_item_dropped":
			out.SentryItemsDropped = add(out.SentryItemsDropped, c.Reason, c.N)
		case "batch_accepted":
			out.BatchAccepted += c.N
		case "sentry_accepted":
			switch c.Reason {
			case "event":
				out.SentryEvents += c.N
			case "attachment":
				out.SentryAttachments += c.N
			}
		}
	}
	out.Counters = counters
	if h.o.Events != nil {
		out.EventsConsumer = eventsStats(h.o.Events(), now)
	}
	if h.o.Crash != nil {
		if s, ok := h.o.Crash(); ok {
			out.CrashPipeline = crashStats(s, now)
		}
	}
	return out, nil
}

func add(m map[string]int64, k string, n int64) map[string]int64 {
	if m == nil {
		m = map[string]int64{}
	}
	m[k] += n
	return m
}

// spoolStats converts a queue snapshot. The topic-level backlog is the
// slowest consumer's.
func spoolStats(topic string, st spool.Stats, now time.Time) api.SpoolStats {
	s := api.SpoolStats{Topic: topic, Segments: st.Segments, CapacityBytes: st.MaxBytes, Full: st.Full}
	var oldest time.Duration
	for _, c := range st.Consumers {
		cs := api.SpoolConsumerStats{Name: c.Name, Backlog: int64(c.Backlog), BacklogBytes: c.BacklogBytes, OldestPendingMs: pendingMs(c.Backlog > 0, c.OldestAge, now)}
		s.Consumers = append(s.Consumers, cs)
		s.BacklogBytes = max(s.BacklogBytes, c.BacklogBytes)
		if c.Backlog > 0 {
			oldest = max(oldest, c.OldestAge)
			s.OldestPendingMs = pendingMs(true, oldest, now)
		}
	}
	return s
}

// pendingMs turns an age into the receive time of that record.
func pendingMs(has bool, age time.Duration, now time.Time) int64 {
	if !has {
		return 0
	}
	return now.Add(-age).UnixMilli()
}

func eventsStats(s events.Snapshot, now time.Time) *api.EventsConsumerStats {
	out := &api.EventsConsumerStats{
		Written: s.Written, Failures: s.Failures, Skipped: s.Skipped, Dropped: s.Dropped,
		Retrying: s.Retrying, Backlog: s.Backlog, OldestPendingMs: pendingMs(s.Backlog > 0, s.OldestAge, now),
	}
	if !s.LastSuccess.IsZero() {
		out.LastSuccessMs = s.LastSuccess.UnixMilli()
	}
	return out
}

func crashStats(s crash.Snapshot, now time.Time) *api.CrashPipelineStats {
	out := &api.CrashPipelineStats{
		Processed: s.Processed, Duplicates: s.Duplicates, NewIssues: s.NewIssues, Regressions: s.Regressions,
		Poison: s.Poison, Attachments: s.Attachments, AttachmentsDropped: s.AttachmentsDropped, Failures: s.Failures,
		Retrying: s.Retrying, Backlog: s.Backlog, OldestPendingMs: pendingMs(s.Backlog > 0, s.OldestAge, now),
	}
	if !s.LastSuccess.IsZero() {
		out.LastSuccessMs = s.LastSuccess.UnixMilli()
	}
	return out
}

const countersSQL = `SELECT project_id, to_char(day, 'YYYY-MM-DD'), kind, reason, n
FROM ingest_counters
WHERE day >= $1::date AND ($2::bigint[] IS NULL OR project_id = ANY($2))
ORDER BY project_id, day, kind, reason`

// counters reads ingest_counters from the UTC day of since on. scope nil =
// every project. Postgres down → 503 unavailable.
func (h *Handler) counters(ctx context.Context, since int64, scope []int64) ([]api.IngestCounter, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	day := time.UnixMilli(since).UTC().Format(time.DateOnly)
	rows, err := h.o.DB.Query(ctx, countersSQL, day, scope)
	if err != nil {
		return nil, unavailable(err)
	}
	defer rows.Close()
	type raw struct {
		project int64
		c       api.IngestCounter
	}
	var rs []raw
	for rows.Next() {
		var x raw
		if err := rows.Scan(&x.project, &x.c.Day, &x.c.Kind, &x.c.Reason, &x.c.N); err != nil {
			return nil, fmt.Errorf("ingeststats: scan: %w", err)
		}
		rs = append(rs, x)
	}
	if err := rows.Err(); err != nil {
		return nil, unavailable(err)
	}
	rows.Close()
	slugs := map[int64]string{}
	out := make([]api.IngestCounter, 0, len(rs))
	for _, x := range rs {
		slug, ok := slugs[x.project]
		if !ok {
			slug = strconv.FormatInt(x.project, 10)
			if pr, err := h.o.Projects.ResolveProject(ctx, slug); err == nil {
				slug = pr.Slug
			}
			slugs[x.project] = slug
		}
		x.c.Project = slug
		out = append(out, x.c)
	}
	return out, nil
}

// unavailable logs the driver error (it may name hosts) and returns a
// generic 503.
func unavailable(err error) error {
	slog.Warn("ingeststats: read ingest_counters", "err", err)
	return api.Errorf(api.CodeUnavailable, "postgres unavailable")
}
