package events

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/ch"
)

// ConsumerName is this consumer's name in the analytics queue (D4).
const ConsumerName = "events"

// Defaults; see Options.FromEnv for the environment variables.
const (
	DefaultBatchSize  = 1000
	DefaultMaxWait    = time.Second
	DefaultBackoffMin = time.Second
	DefaultBackoffMax = 30 * time.Second
	MaxBatchSize      = 10000 // 1000 rows ≈ 20 MiB of insert memory

	EnvBatchSize  = "HACHI_EVENTS_BATCH"       // records per insert
	EnvMaxWait    = "HACHI_EVENTS_WAIT"        // Go duration: longest wait to fill a batch
	EnvBackoffMax = "HACHI_EVENTS_BACKOFF_MAX" // Go duration: retry backoff cap
)

const (
	insertTimeout = 30 * time.Second // one INSERT; a hung server counts as a transient failure
	drainTimeout  = 5 * time.Second  // after shutdown starts, how long the batch in hand may still take
	logEvery      = 30 * time.Second // rate limit of repeated failure logs
)

// Source is the queue side: *spool.Consumer.
type Source interface {
	Read(ctx context.Context, max int, wait time.Duration) ([]spool.Entry, error)
	Commit(p spool.Pos) error
}

// Options configure a Consumer. Spool (or Source + Stats), Ready and either
// Conn or Insert are required.
type Options struct {
	Spool *spool.Spool // the analytics queue; Source and Stats default to it
	Conn  driver.Conn  // ClickHouse; Insert and Ping default to it
	Ready interface {  // *ch.Ready: the first insert waits for migrations
		Wait(ctx context.Context) error
	}
	Log *slog.Logger

	BatchSize  int           // default 1000
	MaxWait    time.Duration // default 1 s
	BackoffMin time.Duration // default 1 s
	BackoffMax time.Duration // default 30 s

	// Seams for tests; nil = the real thing.
	Source Source
	Stats  func() spool.Stats
	Insert func(ctx context.Context, rows []ch.EventRow) error
	Ping   func(ctx context.Context) error
}

// FromEnv overrides batch size, max wait and backoff cap from the
// environment (lookup = os.LookupEnv). Unset or empty keeps the field. A bad
// value is an error: a typo should fail startup, not silently fall back.
func (o *Options) FromEnv(lookup func(string) (string, bool)) error {
	var errs []error
	if v, ok := lookup(EnvBatchSize); ok && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > MaxBatchSize {
			errs = append(errs, fmt.Errorf("%s=%q: want 1..%d", EnvBatchSize, v, MaxBatchSize))
		} else {
			o.BatchSize = n
		}
	}
	dur := func(key string, set func(time.Duration)) {
		v, ok := lookup(key)
		if !ok || v == "" {
			return
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("%s=%q: want a positive Go duration", key, v))
			return
		}
		set(d)
	}
	dur(EnvMaxWait, func(d time.Duration) { o.MaxWait = d })
	dur(EnvBackoffMax, func(d time.Duration) { o.BackoffMax = d })
	return errors.Join(errs...)
}

// Snapshot is a read-only view of the consumer for /v1/stats/ingest.
// Counters are since process start.
type Snapshot struct {
	Written     int64     // rows inserted into ClickHouse (a replayed row counts again)
	Failures    int64     // failed insert attempts (each retry counts)
	Skipped     int64     // queue records that could not be decoded or mapped
	Dropped     int64     // rows ClickHouse rejected alone (poison), discarded
	LastSuccess time.Time // last checkpoint advance; zero = none yet
	Retrying    bool      // the current batch is being retried

	// Queue position of consumer "events" (spool.Stats).
	Backlog      int64
	BacklogBytes int64
	OldestAge    time.Duration
}

// Consumer moves track records from the queue to ClickHouse.
type Consumer struct {
	src        Source
	stats      func() spool.Stats
	insert     func(ctx context.Context, rows []ch.EventRow) error
	ping       func(ctx context.Context) error
	ready      interface{ Wait(context.Context) error }
	log        *slog.Logger
	batch      int
	wait       time.Duration
	backoffMin time.Duration
	backoffMax time.Duration

	written, failures, skipped, dropped atomic.Int64
	retrying                            atomic.Bool
	mu                                  sync.Mutex
	lastSuccess                         time.Time
}

// New builds a consumer; Run drives it.
func New(o Options) *Consumer {
	c := &Consumer{
		src: o.Source, stats: o.Stats, insert: o.Insert, ping: o.Ping, ready: o.Ready, log: o.Log,
		batch: o.BatchSize, wait: o.MaxWait, backoffMin: o.BackoffMin, backoffMax: o.BackoffMax,
	}
	if c.src == nil {
		c.src = o.Spool.Consumer(ConsumerName)
	}
	if c.stats == nil && o.Spool != nil {
		c.stats = o.Spool.Stats
	}
	if c.insert == nil {
		conn := o.Conn
		c.insert = func(ctx context.Context, rows []ch.EventRow) error { return ch.InsertEvents(ctx, conn, rows) }
	}
	if c.ping == nil {
		if conn := o.Conn; conn != nil {
			c.ping = func(ctx context.Context) error { return ch.Ping(ctx, conn) }
		} else {
			c.ping = func(context.Context) error { return nil }
		}
	}
	if c.log == nil {
		c.log = slog.Default()
	}
	if c.batch <= 0 {
		c.batch = DefaultBatchSize
	}
	if c.wait <= 0 {
		c.wait = DefaultMaxWait
	}
	if c.backoffMin <= 0 {
		c.backoffMin = DefaultBackoffMin
	}
	if c.backoffMax <= 0 {
		c.backoffMax = DefaultBackoffMax
	}
	c.backoffMax = max(c.backoffMax, c.backoffMin)
	return c
}

// Snapshot returns the counters and the queue position.
func (c *Consumer) Snapshot() Snapshot {
	c.mu.Lock()
	s := Snapshot{LastSuccess: c.lastSuccess}
	c.mu.Unlock()
	s.Written, s.Failures, s.Skipped, s.Dropped = c.written.Load(), c.failures.Load(), c.skipped.Load(), c.dropped.Load()
	s.Retrying = c.retrying.Load()
	if c.stats != nil {
		for _, cs := range c.stats().Consumers {
			if cs.Name == ConsumerName {
				s.Backlog, s.BacklogBytes, s.OldestAge = int64(cs.Backlog), cs.BacklogBytes, cs.OldestAge
			}
		}
	}
	return s
}

// batchState is what has been read but not committed yet.
type batchState struct {
	rows []ch.EventRow
	n    int       // queue records in the batch (rows ≤ n)
	last spool.Pos // position to commit
}

// Run consumes until ctx is cancelled (returns nil) or the queue fails.
//
// Shutdown: a batch already being inserted when ctx is cancelled may finish
// (bounded by drainTimeout) and is then committed; a batch waiting in
// backoff is abandoned uncommitted and replays on the next start. Either
// way nothing is committed that was not written.
func (c *Consumer) Run(ctx context.Context) error {
	if err := c.ready.Wait(ctx); err != nil {
		return nil
	}
	for {
		var b batchState
		if err := c.read(ctx, &b, c.batch, c.wait); err != nil {
			if ctx.Err() != nil || errors.Is(err, spool.ErrClosed) {
				return nil
			}
			return fmt.Errorf("events: read queue: %w", err)
		}
		if !c.write(ctx, &b) {
			return nil // shutdown; not committed
		}
		if err := c.src.Commit(b.last); err != nil {
			// The next commit covers this batch; worst case it replays.
			c.log.Warn("events: commit checkpoint", "err", err)
		}
		c.mu.Lock()
		c.lastSuccess = time.Now()
		c.mu.Unlock()
	}
}

// read appends up to max queue records to b (track rows to b.rows; other
// kinds are the people consumer's and only advance the position).
func (c *Consumer) read(ctx context.Context, b *batchState, max int, wait time.Duration) error {
	es, err := c.src.Read(ctx, max, wait)
	if err != nil {
		return err
	}
	var bad int
	var firstErr error
	var firstSeq uint64
	for _, e := range es {
		rec, err := analytics.Decode(e.Data)
		if err == nil && rec.Kind != analytics.KindTrack {
			continue
		}
		var row ch.EventRow
		if err == nil {
			row, err = ToRow(rec)
		}
		if err != nil {
			if bad == 0 {
				firstErr, firstSeq = err, e.Pos.Seq
			}
			bad++
			continue
		}
		b.rows = append(b.rows, row)
	}
	if bad > 0 {
		c.skipped.Add(int64(bad))
		// One line per read; the error never quotes property content.
		c.log.Warn("events: skipped undecodable records", "count", bad, "first_seq", firstSeq, "err", firstErr.Error())
	}
	b.n += len(es)
	b.last = es[len(es)-1].Pos
	return nil
}

// write inserts b.rows until it succeeds; false when ctx ended first.
//
//   - Transient failure (ClickHouse down, timeout, overload): back off
//     (backoffMin doubling to backoffMax, jittered) and retry the same rows.
//   - Data failure (ClickHouse rejected the content while answering pings):
//     split the rows in halves until the rejected rows are alone; those are
//     dropped (Dropped), the rest written.
//   - No row accepted (or the split ran out of its insert budget): this
//     looks systematic (schema mismatch, server bug), not poison, so nothing
//     is dropped. While the batch is not full, the backoff is spent reading
//     more records — a lone poison record gets good neighbours and is
//     isolated on the next try; a full batch just backs off.
func (c *Consumer) write(ctx context.Context, b *batchState) bool {
	backoff := c.backoffMin
	var failingSince, lastLog time.Time
	attempts := 0
	defer c.retrying.Store(false)
	for {
		if len(b.rows) == 0 {
			return true
		}
		sp := splitter{c: c, budget: len(b.rows)/4 + 40}
		bad, written, err := sp.insert(ctx, b.rows, true)
		systematic := err == nil && (sp.budget < 0 || written == 0)
		if err == nil && !systematic {
			if len(bad) > 0 {
				c.dropPoison(b, bad)
			}
			c.written.Add(int64(len(b.rows)))
			if attempts > 0 {
				c.log.Info("events: insert recovered", "attempts", attempts+1, "failing_for", time.Since(failingSince).Round(time.Second).String())
			}
			return true
		}
		if systematic {
			err = fmt.Errorf("no row accepted, not dropping: %s", errCode(sp.firstErr))
		}
		c.failures.Add(1)
		c.retrying.Store(true)
		if attempts++; attempts == 1 {
			failingSince = time.Now()
		}
		if ctx.Err() != nil {
			c.log.Warn("events: shutdown with an unwritten batch; it replays on start", "records", b.n, "err", err)
			return false
		}
		if time.Since(lastLog) >= logEvery {
			c.log.Warn("events: insert failed, retrying", "attempt", attempts, "rows", len(b.rows), "in", backoff.String(), "err", err)
			lastLog = time.Now()
		}
		if systematic && b.n < c.batch {
			rctx, cancel := context.WithTimeout(ctx, backoff)
			rerr := c.read(rctx, b, c.batch-b.n, backoff)
			cancel()
			if rerr != nil && ctx.Err() == nil && !errors.Is(rerr, context.DeadlineExceeded) {
				c.log.Error("events: read queue", "err", rerr)
				if !c.sleep(ctx, jitter(backoff)) {
					return false
				}
			}
		} else if !c.sleep(ctx, jitter(backoff)) {
			c.log.Warn("events: shutdown with an unwritten batch; it replays on start", "records", b.n)
			return false
		}
		if ctx.Err() != nil {
			return false
		}
		backoff = min(backoff*2, c.backoffMax)
	}
}

type rowErr struct {
	i   int
	err error
}

// splitter bisects a rejected insert. budget caps the INSERTs one pass may
// spend (a systematic failure would otherwise cost 2n of them).
type splitter struct {
	c        *Consumer
	budget   int
	firstErr error
}

// insert writes rows; on a data error it bisects. It returns the rows
// rejected on their own (indexes into rows) and how many were written, or a
// transient error — in which case some halves may already be written
// (harmless: the retry rewrites identical rows). top: the first call, which
// pings before blaming the data.
func (s *splitter) insert(ctx context.Context, rows []ch.EventRow, top bool) ([]rowErr, int, error) {
	if s.budget--; s.budget < 0 {
		return nil, 0, nil
	}
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), insertTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(drainTimeout, cancel) })
	defer stop()
	err := s.c.insert(ictx, rows)
	if err == nil {
		return nil, len(rows), nil
	}
	if !isDataError(err) {
		return nil, 0, err
	}
	if s.firstErr == nil {
		s.firstErr = err
	}
	if top {
		pctx, pcancel := context.WithTimeout(ictx, 5*time.Second)
		perr := s.c.ping(pctx)
		pcancel()
		if perr != nil {
			return nil, 0, err
		}
	}
	if len(rows) == 1 {
		return []rowErr{{0, err}}, 0, nil
	}
	mid := len(rows) / 2
	left, wl, err := s.insert(ctx, rows[:mid], false)
	if err != nil {
		return nil, 0, err
	}
	right, wr, err := s.insert(ctx, rows[mid:], false)
	if err != nil {
		return nil, 0, err
	}
	for i := range right {
		right[i].i += mid
	}
	return append(left, right...), wl + wr, nil
}

// dropPoison removes the rejected rows from b and counts them. The log names
// the event ids and the ClickHouse error, never property content.
func (c *Consumer) dropPoison(b *batchState, bad []rowErr) {
	ids := make([]string, 0, min(len(bad), 10))
	skip := make(map[int]bool, len(bad))
	for _, r := range bad {
		skip[r.i] = true
		if len(ids) < cap(ids) {
			ids = append(ids, b.rows[r.i].EventID)
		}
	}
	kept := make([]ch.EventRow, 0, len(b.rows)-len(bad))
	for i, r := range b.rows {
		if !skip[i] {
			kept = append(kept, r)
		}
	}
	b.rows = kept
	c.dropped.Add(int64(len(bad)))
	c.log.Warn("events: dropped rows ClickHouse rejected", "count", len(bad), "event_ids", ids, "err", errCode(bad[0].err))
}

func (c *Consumer) sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// jitter returns a duration in [d/2, d].
func jitter(d time.Duration) time.Duration {
	if d <= 1 {
		return d
	}
	return d/2 + rand.N(d/2+1)
}

// transientCodes are ClickHouse server error codes that say nothing about
// the rows: retry the whole batch, never bisect or drop. Unknown tables or
// columns are here too — a schema not yet migrated must not eat data.
var transientCodes = map[int32]bool{
	3:   true, // UNEXPECTED_END_OF_FILE
	16:  true, // NO_SUCH_COLUMN_IN_TABLE
	32:  true, // ATTEMPT_TO_READ_AFTER_EOF
	47:  true, // UNKNOWN_IDENTIFIER
	60:  true, // UNKNOWN_TABLE
	81:  true, // UNKNOWN_DATABASE
	159: true, // TIMEOUT_EXCEEDED
	164: true, // READONLY
	192: true, // UNKNOWN_USER
	193: true, // WRONG_PASSWORD
	194: true, // REQUIRED_PASSWORD
	202: true, // TOO_MANY_SIMULTANEOUS_QUERIES
	203: true, // NO_FREE_CONNECTION
	209: true, // SOCKET_TIMEOUT
	210: true, // NETWORK_ERROR
	225: true, // NO_ZOOKEEPER
	236: true, // ABORTED
	241: true, // MEMORY_LIMIT_EXCEEDED
	242: true, // TABLE_IS_READ_ONLY
	243: true, // NOT_ENOUGH_SPACE
	252: true, // TOO_MANY_PARTS
	290: true, // LIMIT_EXCEEDED
	319: true, // UNKNOWN_STATUS_OF_INSERT
	394: true, // QUERY_WAS_CANCELLED
	425: true, // SYSTEM_ERROR
	439: true, // CANNOT_SCHEDULE_TASK
	497: true, // ACCESS_DENIED
	516: true, // AUTHENTICATION_FAILED
	999: true, // KEEPER_EXCEPTION
}

// isDataError reports whether err may be caused by the rows themselves: a
// ClickHouse exception not in transientCodes, or a client-side conversion
// error. Network, timeout and pool errors are transient.
func isDataError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ex *clickhouse.Exception
	if errors.As(err, &ex) {
		return !transientCodes[ex.Code]
	}
	var ne net.Error
	if errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, clickhouse.ErrAcquireConnTimeout) || errors.Is(err, net.ErrClosed) {
		return false
	}
	return true
}

// errCode is the ClickHouse code and name, or the client error text.
func errCode(err error) string {
	var ex *clickhouse.Exception
	if errors.As(err, &ex) {
		return fmt.Sprintf("code %d %s", ex.Code, ex.Name)
	}
	return err.Error()
}
