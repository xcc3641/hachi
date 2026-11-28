// Package crash is the crash pipeline (architecture §4 "崩溃"): it consumes
// the `sentry` disk queue as consumer "crash" and, per event, symbolicates,
// groups, and in one Postgres transaction finds or creates the issue,
// inserts the event (idempotent on event_id), counts, decides regressions
// and upserts the release. After the commit it stores the envelope's
// attachments, appends a `$exception` record to the analytics queue (D26),
// tells the Notifier about new and regressed issues, and finally advances
// its checkpoint. Replays are harmless: a stored event is not counted again
// and its `$exception` record has the same id.
package crash

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/ingest/analytics"
	sentryingest "github.com/xcc3641/hachi/internal/ingest/sentry"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/symbolicate"
)

// ConsumerName is this consumer's name in the sentry queue (D4).
const ConsumerName = "crash"

// Defaults.
const (
	DefaultBatchSize  = 100
	DefaultMaxWait    = 200 * time.Millisecond
	DefaultBackoffMin = time.Second
	DefaultBackoffMax = 30 * time.Second

	projectTTL = time.Minute
	logEvery   = 30 * time.Second
)

// Drop reasons (ingest_counters kind crash_dropped) besides the attachment
// ones in package attachments.
const (
	ReasonBadEnvelope    = "bad_envelope"
	ReasonBadEvent       = "bad_event"
	ReasonBadData        = "bad_data"
	ReasonUnknownProject = "unknown_project"
)

// Source is the queue side: *spool.Consumer.
type Source interface {
	Read(ctx context.Context, max int, wait time.Duration) ([]spool.Entry, error)
	Commit(p spool.Pos) error
}

// Appender is the analytics queue: *spool.Spool.
type Appender interface {
	Append(ctx context.Context, payloads ...[]byte) (spool.Pos, error)
}

// Processor symbolicates an event in place: *symbolicate.Symbolicator.
type Processor interface {
	Process(ctx context.Context, p debugfiles.Project, ev *sentryevent.Event) (symbolicate.Result, error)
}

// Options configure a Pipeline. Spool (or Source), DB and Symbolicator are
// required; Analytics, Attachments and Notifier may be nil (tests).
type Options struct {
	Spool        *spool.Spool // the sentry queue; Source and Stats default to it
	Analytics    Appender     // the analytics queue, for $exception
	DB           DB
	Symbolicator Processor
	Attachments  *attachments.Store
	Notifier     Notifier
	Log          *slog.Logger

	BatchSize  int           // queue records per checkpoint, default 100
	MaxWait    time.Duration // default 200 ms
	BackoffMin time.Duration // default 1 s
	BackoffMax time.Duration // default 30 s

	// Seams for tests.
	Source Source
	Stats  func() spool.Stats
	Now    func() time.Time
}

// Snapshot is a read-only view of the pipeline. Counters are since start.
type Snapshot struct {
	Processed          int64 // events newly stored
	Duplicates         int64 // events already stored (replays, SDK resends)
	NewIssues          int64
	Regressions        int64
	Poison             int64 // queue records or events skipped as undecodable / rejected
	Attachments        int64 // attachments stored (a replay stores again)
	AttachmentsDropped int64 // over the size or count limit, or failed to store
	Failures           int64 // transient failures (each retry counts)
	LastSuccess        time.Time
	Retrying           bool

	Backlog      int64
	BacklogBytes int64
	OldestAge    time.Duration
}

// Pipeline consumes the sentry queue.
type Pipeline struct {
	src        Source
	stats      func() spool.Stats
	analytics  Appender
	db         DB
	sym        Processor
	att        *attachments.Store
	notifier   Notifier
	log        *slog.Logger
	now        func() time.Time
	batch      int
	wait       time.Duration
	backoffMin time.Duration
	backoffMax time.Duration

	processed, duplicates, newIssues, regressions, poison atomic.Int64
	attStored, attDropped, failures                       atomic.Int64
	retrying                                              atomic.Bool

	mu          sync.Mutex
	lastSuccess time.Time
	projects    map[int64]cachedProject
	months      map[string]bool // crash_events partitions known to exist
}

type cachedProject struct {
	p  project
	at time.Time
}

// New builds a pipeline; Run drives it.
func New(o Options) *Pipeline {
	p := &Pipeline{
		src: o.Source, stats: o.Stats, analytics: o.Analytics, db: o.DB, sym: o.Symbolicator, att: o.Attachments,
		notifier: o.Notifier, log: o.Log, now: o.Now, batch: o.BatchSize, wait: o.MaxWait,
		backoffMin: o.BackoffMin, backoffMax: o.BackoffMax,
		projects: map[int64]cachedProject{}, months: map[string]bool{},
	}
	if p.src == nil {
		p.src = o.Spool.Consumer(ConsumerName)
	}
	if p.stats == nil && o.Spool != nil {
		p.stats = o.Spool.Stats
	}
	if p.log == nil {
		p.log = slog.Default()
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.batch <= 0 {
		p.batch = DefaultBatchSize
	}
	if p.wait <= 0 {
		p.wait = DefaultMaxWait
	}
	if p.backoffMin <= 0 {
		p.backoffMin = DefaultBackoffMin
	}
	if p.backoffMax <= 0 {
		p.backoffMax = DefaultBackoffMax
	}
	p.backoffMax = max(p.backoffMax, p.backoffMin)
	return p
}

// Snapshot returns the counters and the queue position.
func (p *Pipeline) Snapshot() Snapshot {
	p.mu.Lock()
	s := Snapshot{LastSuccess: p.lastSuccess}
	p.mu.Unlock()
	s.Processed, s.Duplicates = p.processed.Load(), p.duplicates.Load()
	s.NewIssues, s.Regressions, s.Poison = p.newIssues.Load(), p.regressions.Load(), p.poison.Load()
	s.Attachments, s.AttachmentsDropped, s.Failures = p.attStored.Load(), p.attDropped.Load(), p.failures.Load()
	s.Retrying = p.retrying.Load()
	if p.stats != nil {
		for _, cs := range p.stats().Consumers {
			if cs.Name == ConsumerName {
				s.Backlog, s.BacklogBytes, s.OldestAge = int64(cs.Backlog), cs.BacklogBytes, cs.OldestAge
			}
		}
	}
	return s
}

// entryOut is what one queue record produced once it is stored.
type entryOut struct {
	records [][]byte // $exception payloads for the analytics queue
	notes   []notification
}

// Run consumes until ctx is cancelled (returns nil) or the queue fails.
//
// Per read batch: every record is handled (transient failures — Postgres
// down, analytics queue full — are retried with backoff, never skipped),
// then the batch's $exception records are appended to the analytics queue,
// notifications go out, and only then the checkpoint advances. On shutdown
// nothing is committed that was not fully handled; the rest replays.
func (p *Pipeline) Run(ctx context.Context) error {
	for {
		es, err := p.src.Read(ctx, p.batch, p.wait)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, spool.ErrClosed) {
				return nil
			}
			return fmt.Errorf("crash: read queue: %w", err)
		}
		var out entryOut
		for _, e := range es {
			var eo entryOut
			if !p.retry(ctx, "handle", func() error {
				var err error
				eo, err = p.handle(ctx, e)
				return err
			}) {
				return nil
			}
			out.records = append(out.records, eo.records...)
			out.notes = append(out.notes, eo.notes...)
		}
		if len(out.records) > 0 && p.analytics != nil {
			if !p.retry(ctx, "append $exception", func() error {
				_, err := p.analytics.Append(ctx, out.records...)
				return err
			}) {
				return nil
			}
		}
		for _, n := range out.notes {
			notify(ctx, p.notifier, p.log, n)
		}
		if err := p.src.Commit(es[len(es)-1].Pos); err != nil {
			p.log.Warn("crash: commit checkpoint", "err", err) // the next commit covers it
		}
		p.mu.Lock()
		p.lastSuccess = p.now()
		p.mu.Unlock()
	}
}

// retry runs fn until it succeeds; false when ctx ended first.
func (p *Pipeline) retry(ctx context.Context, what string, fn func() error) bool {
	backoff := p.backoffMin
	var lastLog, since time.Time
	attempts := 0
	defer p.retrying.Store(false)
	for {
		err := fn()
		if err == nil {
			if attempts > 0 {
				p.log.Info("crash: recovered", "op", what, "attempts", attempts+1, "failing_for", time.Since(since).Round(time.Second).String())
			}
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		p.failures.Add(1)
		p.retrying.Store(true)
		if attempts++; attempts == 1 {
			since = time.Now()
		}
		if time.Since(lastLog) >= logEvery {
			p.log.Warn("crash: failed, retrying", "op", what, "attempt", attempts, "in", backoff.String(), "err", err)
			lastLog = time.Now()
		}
		t := time.NewTimer(jitter(backoff))
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
		backoff = min(backoff*2, p.backoffMax)
	}
}

// handle processes one queue record. Poison (undecodable, or data Postgres
// rejects) is counted and skipped (nil error); a returned error is
// transient and the record is retried.
func (p *Pipeline) handle(ctx context.Context, e spool.Entry) (entryOut, error) {
	var out entryOut
	rec, err := sentryingest.DecodeSpoolRecord(e.Data)
	if err != nil {
		p.skip(ctx, 0, time.Time{}, ReasonBadEnvelope, e.Pos.Seq, err)
		return out, nil
	}
	env, err := sentryingest.Parse(rec.Envelope)
	if err != nil {
		p.skip(ctx, rec.ProjectID, rec.ReceivedAt, ReasonBadEnvelope, e.Pos.Seq, err)
		return out, nil
	}
	proj, err := p.project(ctx, rec.ProjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		p.skip(ctx, 0, time.Time{}, ReasonUnknownProject, e.Pos.Seq, fmt.Errorf("project %d does not exist", rec.ProjectID))
		return out, nil
	}
	if err != nil {
		return out, err
	}

	var items []attachments.Input
	for _, a := range env.Attachments() {
		items = append(items, attachments.Input{Filename: a.Filename, ContentType: a.ContentType, AttachmentType: a.AttachmentType, Data: a.Data})
	}
	var keep []int
	var dropped map[string]int
	if p.att != nil {
		keep, dropped = p.att.Plan(items)
	}

	var events [][]byte
	for _, it := range env.Items {
		if it.Type == "event" {
			events = append(events, it.Payload)
		}
	}
	// Attachments belong to the envelope's event (the header event_id).
	owner := rec.EventID
	countedDrops := false
	for _, evJSON := range events {
		eo, eid, err := p.processEvent(ctx, proj, rec, evJSON, func(eventID string) map[string]int {
			if eventID == owner && !countedDrops {
				countedDrops = true
				return dropped
			}
			return nil
		})
		if err != nil {
			return entryOut{}, err
		}
		if owner == "" {
			owner = eid
		}
		out.records = append(out.records, eo.records...)
		out.notes = append(out.notes, eo.notes...)
	}

	if p.att != nil && len(items) > 0 {
		if owner == "" {
			p.attDropped.Add(int64(len(items)))
			p.log.Warn("crash: attachments without an event id dropped", "project_id", proj.ID, "count", len(items))
			return out, nil
		}
		if !countedDrops && len(dropped) > 0 { // attachment-only envelope: count now
			p.addCounters(ctx, proj.ID, rec.ReceivedAt, dropped)
		}
		for _, n := range dropped {
			p.attDropped.Add(int64(n))
		}
		ap := attachments.Project{ID: proj.ID, SentryProject: proj.SentryProject}
		for _, i := range keep {
			_, err := p.att.Save(ctx, ap, owner, i, items[i])
			switch {
			case err == nil:
				p.attStored.Add(1)
			case !errors.Is(err, attachments.ErrDisk) && !isPoisonDB(err):
				return entryOut{}, err // Postgres: retry the record
			default:
				p.attDropped.Add(1)
				p.log.Error("crash: store attachment", "project_id", proj.ID, "event_id", owner, "err", err)
				p.addCounters(ctx, proj.ID, rec.ReceivedAt, map[string]int{attachments.ReasonFailed: 1})
			}
		}
	}
	return out, nil
}

// processEvent symbolicates, groups and stores one event. drops returns the
// crash_dropped counters to add in the event's transaction (the dropped
// attachments of the envelope's event).
func (p *Pipeline) processEvent(ctx context.Context, proj project, rec sentryingest.SpoolRecord, evJSON []byte,
	drops func(eventID string) map[string]int) (entryOut, string, error) {
	var out entryOut
	ev, err := sentryevent.Parse(evJSON)
	if err != nil {
		p.skip(ctx, proj.ID, rec.ReceivedAt, ReasonBadEvent, 0, err)
		return out, "", nil
	}
	eventID := normEventID(ev.EventID)
	if eventID == "" {
		eventID = rec.EventID
	}
	if eventID == "" {
		p.skip(ctx, proj.ID, rec.ReceivedAt, ReasonBadEvent, 0, errors.New("event without event_id"))
		return out, "", nil
	}
	res, err := p.sym.Process(ctx, debugfiles.Project{ID: proj.ID, SentryProject: proj.SentryProject}, ev)
	if err != nil {
		return out, "", err
	}
	payload := evJSON
	if res.Changed {
		if payload, err = ev.Encode(); err != nil {
			p.skip(ctx, proj.ID, rec.ReceivedAt, ReasonBadEvent, 0, err)
			return out, "", nil
		}
	}
	in, err := grouping.ParseSentryEvent(payload)
	if err != nil {
		p.skip(ctx, proj.ID, rec.ReceivedAt, ReasonBadEvent, 0, err)
		return out, "", nil
	}
	g := grouping.Compute(in)
	ts, _ := EventTime(ev, rec.ReceivedAt, proj.Retention)
	if err := p.ensurePartition(ctx, ts); err != nil {
		return out, "", err
	}
	promoted := Promote(ev)
	if promoted.Variant == "" {
		promoted.Variant = proj.variantOf(promoted.Release)
	}
	sr, err := storeEvent(ctx, p.db, eventInput{
		Project: proj, EventID: eventID, TS: ts, ReceivedAt: rec.ReceivedAt, Payload: payload,
		Sym: SymbolicationState(ev), Promoted: promoted, Group: g, Type: issueType(in),
		Dropped: drops(eventID), Now: p.now(),
	})
	switch {
	case pg.IsNoPartition(err):
		p.forgetPartition(ts)
		return out, "", err
	case isPoisonDB(err):
		p.skip(ctx, proj.ID, rec.ReceivedAt, ReasonBadData, 0, fmt.Errorf("event %s: %w", eventID, err))
		return out, eventID, nil
	case err != nil:
		return out, "", err
	}

	if sr.Inserted {
		p.processed.Add(1)
	} else {
		p.duplicates.Add(1)
	}
	if sr.Issue.ID != 0 {
		r, err := ExceptionRecord(ev, promoted, ExceptionFacts{
			ProjectID: proj.ID, EventID: eventID, TS: ts, ReceivedAt: rec.ReceivedAt,
			IssueID: sr.Issue.ID, ShortID: sr.Issue.ShortID,
		})
		if err == nil {
			var b []byte
			if b, err = analytics.Encode(r); err == nil {
				out.records = append(out.records, b)
			}
		}
		if err != nil {
			p.log.Error("crash: build $exception", "event_id", eventID, "err", err)
		}
	}
	if sr.Inserted && (sr.NewIssue || sr.Decision.Regressed) {
		ie := IssueEvent{
			ProjectID: proj.ID, ProjectSlug: proj.Slug, Issue: sr.Issue, DeepLink: deepLink(sr.Issue.ShortID),
			Event: EventSummary{
				EventID: eventID, TS: ts, Release: promoted.Release, Environment: promoted.Environment,
				Platform: promoted.Platform, TopFrame: TopFrame(ev), LateEvent: sr.Decision.LateEvent,
			},
		}
		if sr.NewIssue {
			p.newIssues.Add(1)
		} else {
			p.regressions.Add(1)
		}
		out.notes = append(out.notes, notification{regression: !sr.NewIssue, ev: ie})
	}
	return out, eventID, nil
}

// project returns the project, cached for a minute.
func (p *Pipeline) project(ctx context.Context, id int64) (project, error) {
	p.mu.Lock()
	c, ok := p.projects[id]
	p.mu.Unlock()
	if ok && p.now().Sub(c.at) < projectTTL {
		return c.p, nil
	}
	pr, err := loadProject(ctx, p.db, id)
	if err != nil {
		return project{}, err
	}
	p.mu.Lock()
	p.projects[id] = cachedProject{pr, p.now()}
	p.mu.Unlock()
	return pr, nil
}

func (p *Pipeline) ensurePartition(ctx context.Context, ts time.Time) error {
	m := ts.UTC().Format("2006-01")
	p.mu.Lock()
	known := p.months[m]
	p.mu.Unlock()
	if known {
		return nil
	}
	if _, err := pg.EnsureCrashEventPartitions(ctx, p.db, ts, ts); err != nil {
		return err
	}
	p.mu.Lock()
	p.months[m] = true
	p.mu.Unlock()
	return nil
}

// forgetPartition drops a month from the cache (retention dropped it).
func (p *Pipeline) forgetPartition(ts time.Time) {
	p.mu.Lock()
	delete(p.months, ts.UTC().Format("2006-01"))
	p.mu.Unlock()
}

// skip counts a poison record or event. The log names the queue position
// and the error, never event content.
func (p *Pipeline) skip(ctx context.Context, projectID int64, received time.Time, reason string, seq uint64, err error) {
	p.poison.Add(1)
	p.log.Warn("crash: skipped poison", "reason", reason, "project_id", projectID, "seq", seq, "err", err.Error())
	if projectID != 0 {
		p.addCounters(ctx, projectID, received, map[string]int{reason: 1})
	}
}

// addCounters adds crash_dropped counters outside an event transaction. Best
// effort: a failure is logged, a crash before the checkpoint may count again.
func (p *Pipeline) addCounters(ctx context.Context, projectID int64, received time.Time, m map[string]int) {
	if received.IsZero() {
		received = p.now()
	}
	day := received.UTC().Format(time.DateOnly)
	for reason, n := range m {
		if _, err := p.db.Exec(ctx, `
			INSERT INTO ingest_counters (project_id, day, kind, reason, n) VALUES ($1, $2::date, 'crash_dropped', $3, $4)
			ON CONFLICT (project_id, day, kind, reason) DO UPDATE SET n = ingest_counters.n + EXCLUDED.n`,
			projectID, day, reason, n); err != nil {
			p.log.Warn("crash: count drop", "reason", reason, "err", err)
		}
	}
}

// isPoisonDB reports whether Postgres rejected the event's content (data
// exceptions such as a \u0000 in a jsonb string, constraint violations,
// program limits): retrying cannot help, so the event is skipped. A missing
// partition and a unique violation (a race) are transient.
func isPoisonDB(err error) bool {
	var pe *pgconn.PgError
	if err == nil || !errors.As(err, &pe) || pg.IsNoPartition(err) {
		return false
	}
	switch {
	case strings.HasPrefix(pe.Code, "22"), strings.HasPrefix(pe.Code, "54"):
		return true
	case strings.HasPrefix(pe.Code, "23"):
		return pe.Code != "23505"
	}
	return false
}

func normEventID(s string) string {
	u, err := uuid.Parse(s)
	if err != nil || s == "" {
		return ""
	}
	return strings.ReplaceAll(u.String(), "-", "")
}

// jitter returns a duration in [d/2, d].
func jitter(d time.Duration) time.Duration {
	if d <= 1 {
		return d
	}
	return d/2 + rand.N(d/2+1)
}
