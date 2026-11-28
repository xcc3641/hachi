// Package jobs runs hachi's background jobs (architecture §3): a small
// runner with two schedule kinds, a Postgres lease per job, timeouts, panic
// recovery and a job_state row per job; plus the jobs themselves (Parquet
// export of events and crash summaries).
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Job is one registered background job.
type Job struct {
	Name     string
	Schedule Schedule
	// Run does the work. Its ctx carries Timeout and is cancelled when the
	// lease is lost or the process stops. SetCursor records a cursor.
	Run func(ctx context.Context) error
	// Timeout bounds one run; 0 means DefaultTimeout.
	Timeout time.Duration
	// Startup, if set, runs once when the Runner starts, under the job's
	// lease (skipped when someone else holds it). Exporters sweep leftover
	// temporary files here.
	Startup func(ctx context.Context) error
}

// DefaultTimeout bounds a run whose Job.Timeout is 0.
const DefaultTimeout = time.Hour

// DefaultLeaseTTL is how long a lease outlives a crashed holder.
const DefaultLeaseTTL = 2 * time.Minute

// ErrRunning: the job is already running in this process.
var ErrRunning = errors.New("jobs: already running in this process")

// ErrUnknownJob: no job with that name is registered.
var ErrUnknownJob = errors.New("jobs: unknown job")

// Options configure a Runner.
type Options struct {
	PG  *pgxpool.Pool
	Log *slog.Logger
	// Owner names this process in job_state.locked_by; default host:pid:random.
	Owner string
	// LeaseTTL defaults to DefaultLeaseTTL.
	LeaseTTL time.Duration
	// Now defaults to time.Now (tests).
	Now func() time.Time
}

// Runner holds the registered jobs.
type Runner struct {
	pg    *pgxpool.Pool
	log   *slog.Logger
	owner string
	ttl   time.Duration
	now   func() time.Time

	mu   sync.Mutex
	jobs map[string]*entry
}

type entry struct {
	Job
	running atomic.Bool

	mu     sync.Mutex
	status JobStatus
}

// New builds a Runner. Register jobs, then call Run (serve) or RunNow (CLI).
func New(o Options) *Runner {
	r := &Runner{pg: o.PG, log: o.Log, owner: o.Owner, ttl: o.LeaseTTL, now: o.Now, jobs: map[string]*entry{}}
	if r.log == nil {
		r.log = slog.Default()
	}
	if r.owner == "" {
		r.owner = DefaultOwner()
	}
	if r.ttl <= 0 {
		r.ttl = DefaultLeaseTTL
	}
	if r.now == nil {
		r.now = time.Now
	}
	return r
}

// DefaultOwner is host:pid:random, unique per process.
func DefaultOwner() string {
	host, _ := os.Hostname()
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s:%d:%s", host, os.Getpid(), hex.EncodeToString(b[:]))
}

// Owner is this runner's lease owner string.
func (r *Runner) Owner() string { return r.owner }

// Register adds a job. Names are unique.
func (r *Runner) Register(j Job) {
	if j.Name == "" || j.Run == nil || j.Schedule == nil {
		panic("jobs: Register needs Name, Schedule and Run")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.jobs[j.Name]; dup {
		panic("jobs: duplicate job " + j.Name)
	}
	r.jobs[j.Name] = &entry{Job: j, status: JobStatus{Name: j.Name, Schedule: j.Schedule.String()}}
}

// Jobs lists the registered jobs by name.
func (r *Runner) Jobs() []Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Job, 0, len(r.jobs))
	for _, e := range r.jobs {
		out = append(out, e.Job)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *Runner) entries() []*entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*entry, 0, len(r.jobs))
	for _, e := range r.jobs {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Run schedules every registered job until ctx is cancelled. At start it
// loads job_state, runs each Startup hook, and runs right away every job
// whose last success is older than its latest scheduled point.
func (r *Runner) Run(ctx context.Context) error {
	states, err := LoadStates(ctx, r.pg)
	if err != nil {
		r.log.Warn("jobs: load job_state; treating every job as due", "err", err)
	}
	var wg sync.WaitGroup
	for _, e := range r.entries() {
		if st, ok := states[e.Name]; ok {
			e.mu.Lock()
			e.status.merge(st)
			e.mu.Unlock()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.loop(ctx, e)
		}()
	}
	wg.Wait()
	return nil
}

func (r *Runner) loop(ctx context.Context, e *entry) {
	if e.Startup != nil {
		r.startup(ctx, e)
	}
	e.mu.Lock()
	lastOK := msTime(e.status.LastOKMs)
	e.mu.Unlock()
	now := r.now()
	next := now
	if !e.Schedule.Missed(lastOK, now) {
		next = e.Schedule.Next(now)
	}
	for {
		e.mu.Lock()
		e.status.NextRunMs = next.UnixMilli()
		e.mu.Unlock()
		if !r.sleepUntil(ctx, next) {
			return
		}
		if err := r.runOnce(ctx, e, false); err != nil && ctx.Err() == nil {
			if errors.Is(err, ErrLeaseHeld) || errors.Is(err, ErrRunning) {
				r.log.Info("jobs: skipped", "job", e.Name, "reason", err)
			}
		}
		next = e.Schedule.Next(r.now())
	}
}

// sleepUntil waits in slices of at most a minute so a suspended host or a
// wall-clock jump does not push the run far past its time.
func (r *Runner) sleepUntil(ctx context.Context, at time.Time) bool {
	for {
		d := at.Sub(r.now())
		if d <= 0 {
			return ctx.Err() == nil
		}
		t := time.NewTimer(min(d, time.Minute))
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
	}
}

func (r *Runner) startup(ctx context.Context, e *entry) {
	lease, err := AcquireLease(ctx, r.pg, e.Name, r.owner, r.ttl, false)
	if err != nil {
		r.log.Info("jobs: startup hook skipped", "job", e.Name, "reason", err)
		return
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = lease.Release(rctx)
	}()
	sctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := safeRun(sctx, e.Startup); err != nil {
		r.log.Warn("jobs: startup hook failed", "job", e.Name, "err", err)
	}
}

// RunNow runs job name once in this process, under the same lease as a
// scheduled run (force steals it), and records the result in job_state. It
// returns the job's own error, ErrRunning, a *HeldError or ErrUnknownJob.
func (r *Runner) RunNow(ctx context.Context, name string, force bool) error {
	r.mu.Lock()
	e, ok := r.jobs[name]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownJob, name)
	}
	return r.runOnce(ctx, e, force)
}

type cursorKey struct{}

type runState struct {
	prev   json.RawMessage
	mu     sync.Mutex
	cursor json.RawMessage
}

// SetCursor records v (JSON-encoded) as the job's cursor; it is written to
// job_state when the run ends, whether or not it succeeded. Outside a run it
// does nothing.
func SetCursor(ctx context.Context, v any) error {
	rs, _ := ctx.Value(cursorKey{}).(*runState)
	if rs == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	rs.mu.Lock()
	rs.cursor = b
	rs.mu.Unlock()
	return nil
}

// PrevCursor is the cursor stored before this run started ("{}" when none).
func PrevCursor(ctx context.Context) json.RawMessage {
	if rs, _ := ctx.Value(cursorKey{}).(*runState); rs != nil {
		return rs.prev
	}
	return nil
}

func (r *Runner) runOnce(ctx context.Context, e *entry, force bool) error {
	if !e.running.CompareAndSwap(false, true) {
		return ErrRunning
	}
	defer e.running.Store(false)

	lease, err := AcquireLease(ctx, r.pg, e.Name, r.owner, r.ttl, force)
	if err != nil {
		return err
	}
	started := r.now()
	if _, err := r.pg.Exec(ctx, `UPDATE job_state SET last_run_at = $3 WHERE name = $1 AND locked_by = $2`,
		e.Name, r.owner, started); err != nil {
		r.log.Warn("jobs: mark started", "job", e.Name, "err", err)
	}
	e.mu.Lock()
	e.status.Running = true
	e.status.LastStartedMs = started.UnixMilli()
	e.status.LockedBy = r.owner
	e.mu.Unlock()
	r.log.Info("jobs: start", "job", e.Name, "force", force)

	timeout := e.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	var lost atomic.Bool
	stopKeep := lease.Keep(func() { lost.Store(true); cancel() })
	rs := &runState{prev: lease.Cursor}
	err = safeRun(context.WithValue(runCtx, cursorKey{}, rs), e.Run)
	stopKeep()
	if err != nil && lost.Load() {
		err = fmt.Errorf("%w (run cancelled): %v", ErrLeaseLost, err)
	} else if err != nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		err = fmt.Errorf("timed out after %v: %w", timeout, err)
	}
	cancel()
	finished := r.now()

	var errText *string
	if err != nil {
		s := truncate(err.Error(), 1000)
		errText = &s
	}
	rs.mu.Lock()
	cursor := rs.cursor
	rs.mu.Unlock()
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	tag, ferr := r.pg.Exec(fctx, `
UPDATE job_state SET locked_by = NULL, locked_until = NULL, updated_at = $3,
  last_ok_at = CASE WHEN $4 THEN $3 ELSE last_ok_at END,
  last_error = $5, cursor = COALESCE($6::jsonb, cursor)
WHERE name = $1 AND locked_by = $2`, e.Name, r.owner, finished, err == nil, errText, nullJSON(cursor))
	fcancel()
	if ferr != nil {
		r.log.Error("jobs: record result", "job", e.Name, "err", ferr)
	} else if tag.RowsAffected() == 0 {
		r.log.Warn("jobs: result not recorded, lease was taken over", "job", e.Name)
	}

	e.mu.Lock()
	st := &e.status
	st.Running = false
	st.LockedBy = ""
	st.LockedUntilMs = 0
	st.LastFinishedMs = finished.UnixMilli()
	st.LastDurationMs = finished.Sub(started).Milliseconds()
	st.LastOK = err == nil
	st.LastError = ""
	if err == nil {
		st.LastOKMs = finished.UnixMilli()
	} else {
		st.LastError = *errText
	}
	if cursor != nil {
		st.Cursor = cursor
	}
	e.mu.Unlock()

	if err != nil {
		r.log.Error("jobs: failed", "job", e.Name, "duration_ms", finished.Sub(started).Milliseconds(), "err", err)
	} else {
		r.log.Info("jobs: done", "job", e.Name, "duration_ms", finished.Sub(started).Milliseconds())
	}
	return err
}

// safeRun turns a panic into an error.
func safeRun(ctx context.Context, fn func(context.Context) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, truncate(string(debug.Stack()), 2000))
		}
	}()
	return fn(ctx)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func nullJSON(b json.RawMessage) any {
	if b == nil {
		return nil
	}
	return string(b)
}

func msTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
