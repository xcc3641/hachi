package auth

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Options tune a Service. Zero values take the defaults below.
type Options struct {
	// Static answers keys Postgres does not know, only when DevFallback is
	// set (HACHI_ENV=dev), so other lanes can test before a project exists.
	Static      *Static
	DevFallback bool

	RefreshEvery  time.Duration // full reload of keys + projects; default 60 s
	TokenTTL      time.Duration // token cache entry lifetime; default 30 s (max revoke lag)
	NegativeTTL   time.Duration // unknown key remembered as unknown; default 60 s
	LastUsedEvery time.Duration // last_used_at flush period; default 60 s
	PairCodeTTL   time.Duration // default 10 min

	PairPerMinute int // POST /v1/console/pair, all clients together; default 10
	FailBurst     int // auth failures one source may make before 429; default 20
	FailPerMinute int // refill of FailBurst; default 10

	Log *slog.Logger
	Now func() time.Time
}

func (o *Options) defaults() {
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&o.RefreshEvery, 60*time.Second)
	set(&o.TokenTTL, 30*time.Second)
	set(&o.NegativeTTL, 60*time.Second)
	set(&o.LastUsedEvery, 60*time.Second)
	set(&o.PairCodeTTL, 10*time.Minute)
	if o.PairPerMinute <= 0 {
		o.PairPerMinute = 10
	}
	if o.FailBurst <= 0 {
		o.FailBurst = 20
	}
	if o.FailPerMinute <= 0 {
		o.FailPerMinute = 10
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

const (
	dbTimeout     = 5 * time.Second
	lookupTimeout = 2 * time.Second
	dbBackoff     = 5 * time.Second // after a DB error, cache misses skip the DB for this long
	maxNegative   = 10000
	maxTokenCache = 10000
	sweepEvery    = time.Minute
)

var (
	// ErrUnauthorized: token missing, malformed, unknown, revoked or expired.
	ErrUnauthorized = errors.New("auth: invalid token")
	// ErrUnavailable: Postgres is down and nothing usable is cached.
	ErrUnavailable = errors.New("auth: database unavailable")
)

// Service is the Postgres-backed authority for keys, tokens, pair codes and
// projects. The request path (IngestKey, SentryKey, Authenticate) answers
// from memory; management methods go to Postgres.
type Service struct {
	pool *pgxpool.Pool
	opt  Options
	log  *slog.Logger

	// keys + projects, fully reloaded every RefreshEvery.
	mu     sync.RWMutex
	set    *keySet              // nil until the first successful load
	extra  map[string]keyEntry  // found by single-key lookups since the last load
	neg    map[string]time.Time // cache key → unknown until
	loadMu sync.Mutex
	loaded atomic.Bool
	dbErr  atomic.Int64 // unix nanos of the last DB error on the request path

	tokMu sync.Mutex
	toks  map[string]tokEntry // SHA-256 hex → entry

	useMu  sync.Mutex
	keyUse map[int64]time.Time
	tokUse map[int64]time.Time

	pair *globalLimiter
	fail *sourceLimiter

	dbCalls atomic.Int64 // request-path queries; tests assert cache hits do not query
}

// New builds a Service. It does not touch Postgres; call Load (or let the
// first request load lazily) and Run.
func New(pool *pgxpool.Pool, opt Options) *Service {
	opt.defaults()
	return &Service{
		pool:   pool,
		opt:    opt,
		log:    opt.Log,
		extra:  map[string]keyEntry{},
		neg:    map[string]time.Time{},
		toks:   map[string]tokEntry{},
		keyUse: map[int64]time.Time{},
		tokUse: map[int64]time.Time{},
		pair:   newGlobalLimiter(opt.PairPerMinute, opt.PairPerMinute),
		fail:   newSourceLimiter(opt.FailBurst, opt.FailPerMinute),
	}
}

func (s *Service) now() time.Time { return s.opt.Now() }

// Load does the first full load of keys and projects.
func (s *Service) Load(ctx context.Context) error { return s.Refresh(ctx) }

// Run refreshes the key cache every RefreshEvery and flushes last_used_at
// every LastUsedEvery until ctx is done, then flushes once more.
func (s *Service) Run(ctx context.Context) error {
	refresh := time.NewTicker(s.opt.RefreshEvery)
	defer refresh.Stop()
	flush := time.NewTicker(s.opt.LastUsedEvery)
	defer flush.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			s.FlushUsage(fctx)
			cancel()
			return nil
		case <-refresh.C:
			rctx, cancel := context.WithTimeout(ctx, dbTimeout)
			if err := s.Refresh(rctx); err != nil && ctx.Err() == nil {
				s.log.Warn("auth: key cache refresh failed, keeping old cache", "err", err)
			}
			cancel()
		case <-flush.C:
			fctx, cancel := context.WithTimeout(ctx, dbTimeout)
			s.FlushUsage(fctx)
			cancel()
		}
	}
}

func (s *Service) noteDBErr() { s.dbErr.Store(s.now().UnixNano()) }

func (s *Service) dbBackingOff() bool {
	t := s.dbErr.Load()
	return t != 0 && s.now().Sub(time.Unix(0, t)) < dbBackoff
}

// --- last_used_at, coalesced ---

func (s *Service) touchKey(id int64) {
	s.useMu.Lock()
	s.keyUse[id] = s.now()
	s.useMu.Unlock()
}

func (s *Service) touchToken(id int64) {
	s.useMu.Lock()
	s.tokUse[id] = s.now()
	s.useMu.Unlock()
}

// FlushUsage writes the last-use times collected since the previous flush in
// one statement per table. Failures are logged and dropped: last_used_at is
// informational and must never slow down or fail a request.
func (s *Service) FlushUsage(ctx context.Context) {
	s.useMu.Lock()
	keys, toks := s.keyUse, s.tokUse
	s.keyUse, s.tokUse = map[int64]time.Time{}, map[int64]time.Time{}
	s.useMu.Unlock()
	write := func(table string, m map[int64]time.Time) {
		if len(m) == 0 {
			return
		}
		ids := make([]int64, 0, len(m))
		ts := make([]time.Time, 0, len(m))
		for id, t := range m {
			ids = append(ids, id)
			ts = append(ts, t)
		}
		_, err := s.pool.Exec(ctx, `UPDATE `+table+` AS t SET last_used_at = v.at
			FROM unnest($1::bigint[], $2::timestamptz[]) AS v(id, at)
			WHERE t.id = v.id AND (t.last_used_at IS NULL OR t.last_used_at < v.at)`, ids, ts)
		if err != nil {
			s.log.Debug("auth: last_used_at flush failed", "table", table, "err", err)
		}
	}
	write("ingest_keys", keys)
	write("tokens", toks)
}
