package crash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/debugfiles"
	sentryingest "github.com/xcc3641/hachi/internal/ingest/sentry"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/internal/testutil"
)

const testSentryProject = "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"

// rig is a pipeline over a fresh database, a temp data dir and in-memory
// queues.
type rig struct {
	t         *testing.T
	pool      *pgxpool.Pool
	dir       string
	projectID int64
	store     *debugfiles.Store
	sym       *symbolicate.Symbolicator
	att       *attachments.Store
	analytics *memAppender
	notes     *memNotifier
	p         *Pipeline
	now       time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	pool := testutil.PG(t)
	ctx := t.Context()
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pool: pool, dir: t.TempDir(), analytics: &memAppender{}, notes: &memNotifier{},
		now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	if err := pool.QueryRow(ctx, `WITH p AS (INSERT INTO short_prefixes (prefix) VALUES ('E2E') RETURNING prefix)
		INSERT INTO projects (slug, short_prefix, sentry_project, name) SELECT 'e2e', prefix, $1, 'E2E' FROM p RETURNING id`,
		testSentryProject).Scan(&r.projectID); err != nil {
		t.Fatal(err)
	}
	r.store = debugfiles.New(r.dir, pool)
	r.sym = symbolicate.New(r.store, symbolicate.Options{})
	t.Cleanup(r.sym.Close)
	r.att = attachments.New(r.dir, pool, attachments.Options{})
	r.p = New(Options{DB: pool, Symbolicator: r.sym, Attachments: r.att, Analytics: r.analytics, Notifier: r.notes,
		Source: &memSource{}, BackoffMin: 10 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
		Now: func() time.Time { return r.now }})
	return r
}

func (r *rig) debugProject() debugfiles.Project {
	return debugfiles.Project{ID: r.projectID, SentryProject: testSentryProject}
}

// record wraps envelope bytes in a queue record of the rig's project.
func (r *rig) record(env []byte) spool.Entry {
	r.t.Helper()
	e, err := sentryingest.Parse(env)
	if err != nil {
		r.t.Fatal(err)
	}
	var hd struct {
		EventID string `json:"event_id"`
	}
	_ = json.Unmarshal(e.Header, &hd)
	b, err := sentryingest.EncodeSpoolRecord(sentryingest.SpoolRecord{
		ProjectID: r.projectID, ReceivedAt: r.now, EventID: hd.EventID, Envelope: e.Encode()})
	if err != nil {
		r.t.Fatal(err)
	}
	return spool.Entry{Data: b}
}

// handle runs one record through the pipeline the way Run does (handle,
// $exception append, notifications), without a queue.
func (r *rig) handle(e spool.Entry) {
	r.t.Helper()
	out, err := r.p.handle(r.t.Context(), e)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(out.records) > 0 {
		if _, err := r.analytics.Append(r.t.Context(), out.records...); err != nil {
			r.t.Fatal(err)
		}
	}
	for _, n := range out.notes {
		notify(r.t.Context(), r.notes, r.p.log, n)
	}
}

func (r *rig) count(sql string, args ...any) int64 {
	r.t.Helper()
	var n int64
	if err := r.pool.QueryRow(r.t.Context(), sql, args...).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// testdata reads a file of another package's testdata.
func testdata(t testing.TB, parts ...string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func e2eEnvelope(t testing.TB, n int) []byte {
	return testdata(t, "ingest", "sentry", "testdata", "realdata", fmt.Sprintf("e2e_envelope_%02d.txt", n))
}

// envelope builds an envelope: header JSON, then (item header, payload) pairs.
func envelope(header string, items ...string) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	b.WriteByte('\n')
	for i := 0; i+1 < len(items); i += 2 {
		b.WriteString(items[i])
		b.WriteByte('\n')
		b.WriteString(items[i+1])
		b.WriteByte('\n')
	}
	return b.Bytes()
}

type memAppender struct {
	mu   sync.Mutex
	recs [][]byte
	err  error
}

func (m *memAppender) Append(_ context.Context, ps ...[]byte) (spool.Pos, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return spool.Pos{}, m.err
	}
	for _, p := range ps {
		m.recs = append(m.recs, append([]byte(nil), p...))
	}
	return spool.Pos{}, nil
}

func (m *memAppender) all() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]byte(nil), m.recs...)
}

type memNotifier struct {
	mu          sync.Mutex
	newIssues   []IssueEvent
	regressions []IssueEvent
}

func (m *memNotifier) NewIssue(_ context.Context, e IssueEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.newIssues = append(m.newIssues, e)
}

func (m *memNotifier) Regression(_ context.Context, e IssueEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.regressions = append(m.regressions, e)
}

// memSource hands out batches, then blocks until ctx ends.
type memSource struct {
	mu      sync.Mutex
	batches [][]spool.Entry
	commits []spool.Pos
}

func (m *memSource) Read(ctx context.Context, _ int, _ time.Duration) ([]spool.Entry, error) {
	m.mu.Lock()
	if len(m.batches) > 0 {
		b := m.batches[0]
		m.batches = m.batches[1:]
		m.mu.Unlock()
		return b, nil
	}
	m.mu.Unlock()
	<-ctx.Done()
	return nil, ctx.Err()
}

func (m *memSource) Commit(p spool.Pos) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.commits = append(m.commits, p)
	return nil
}

func (m *memSource) committed() []spool.Pos {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]spool.Pos(nil), m.commits...)
}

// waitFor polls cond for up to 10 s.
func waitFor(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
