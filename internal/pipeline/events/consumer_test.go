package events

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/ch"
)

type readyNow struct{}

func (readyNow) Wait(context.Context) error { return nil }

func openSpool(t *testing.T) *spool.Spool {
	t.Helper()
	o := spool.DefaultOptions()
	o.Consumers = []string{ConsumerName, "people"}
	o.Sync = spool.SyncPlain
	o.CleanupInterval = 0
	sp, err := spool.Open(t.TempDir(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sp.Close() })
	return sp
}

func eventID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

func track(t *testing.T, i int) []byte {
	t.Helper()
	b, err := analytics.Encode(analytics.Record{V: 1, Kind: analytics.KindTrack, ProjectID: 1, ID: eventID(i),
		TS: 1795748400000 + int64(i), ClientTS: 1795748400000 + int64(i), ReceivedAt: 1795748401000, BatchID: eventID(0), Name: "e", DistinctID: "u"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func identify(t *testing.T, i int) []byte {
	t.Helper()
	b, _ := analytics.Encode(analytics.Record{V: 1, Kind: analytics.KindIdentify, ProjectID: 1, ID: eventID(i), TS: 1, ClientTS: 1, ReceivedAt: 1, BatchID: eventID(0), DistinctID: "u", AnonID: "a"})
	return b
}

func appendAll(t *testing.T, sp *spool.Spool, ps ...[]byte) {
	t.Helper()
	if _, err := sp.Append(context.Background(), ps...); err != nil {
		t.Fatal(err)
	}
}

// sink is a fake ClickHouse: it records written rows and can be told to fail.
type sink struct {
	mu      sync.Mutex
	rows    map[string]int // event_id → times written
	calls   int
	fail    func(rows []ch.EventRow) error // nil = accept
	written chan struct{}
}

func newSink() *sink { return &sink{rows: map[string]int{}, written: make(chan struct{}, 1000)} }

func (s *sink) insert(ctx context.Context, rows []ch.EventRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.fail != nil {
		if err := s.fail(rows); err != nil {
			return err
		}
	}
	for _, r := range rows {
		s.rows[r.EventID]++
	}
	select {
	case s.written <- struct{}{}:
	default:
	}
	return nil
}

func (s *sink) setFail(f func([]ch.EventRow) error) {
	s.mu.Lock()
	s.fail = f
	s.mu.Unlock()
}

func (s *sink) count() (distinct, total int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.rows {
		distinct++
		total += n
	}
	return
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func start(t *testing.T, sp *spool.Spool, s *sink, mod func(*Options)) (*Consumer, context.CancelFunc, chan error) {
	t.Helper()
	o := Options{Spool: sp, Ready: readyNow{}, Log: quiet(), Insert: s.insert, Ping: func(context.Context) error { return nil },
		MaxWait: 20 * time.Millisecond, BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond}
	if mod != nil {
		mod(&o)
	}
	c := New(o)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return c, cancel, done
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func committed(sp *spool.Spool) uint64 { return sp.Consumer(ConsumerName).Committed().Seq }

func TestConsumesTrackSkipsOthersAndGarbage(t *testing.T) {
	sp := openSpool(t)
	s := newSink()
	var ps [][]byte
	for i := 1; i <= 2500; i++ {
		ps = append(ps, track(t, i))
		if i%100 == 0 {
			ps = append(ps, identify(t, 100000+i))
		}
	}
	ps = append(ps, []byte(`{"v":1,"kind":"track","props":{"secret`), []byte(`{"v":99,"kind":"track"}`))
	appendAll(t, sp, ps...)
	last := sp.Stats().LastSeq

	c, _, _ := start(t, sp, s, nil)
	waitFor(t, "checkpoint at tail", func() bool { return committed(sp) == last })
	if d, n := s.count(); d != 2500 || n != 2500 {
		t.Fatalf("rows: distinct %d total %d", d, n)
	}
	snap := c.Snapshot()
	if snap.Written != 2500 || snap.Skipped != 2 || snap.Dropped != 0 || snap.Failures != 0 || snap.Backlog != 0 || snap.LastSuccess.IsZero() {
		t.Errorf("snapshot: %+v", snap)
	}
	s.mu.Lock()
	calls := s.calls
	s.mu.Unlock()
	if calls < 3 { // 1000-record batches
		t.Errorf("inserts: %d", calls)
	}
}

func TestTransientFailureRetriesSameBatchWithoutCommit(t *testing.T) {
	sp := openSpool(t)
	s := newSink()
	var mu sync.Mutex
	down := true
	s.setFail(func([]ch.EventRow) error {
		mu.Lock()
		defer mu.Unlock()
		if down {
			return &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
		}
		return nil
	})
	for i := 1; i <= 50; i++ {
		appendAll(t, sp, track(t, i))
	}
	c, _, _ := start(t, sp, s, nil)
	waitFor(t, "a few failures", func() bool { return c.Snapshot().Failures >= 3 })
	if committed(sp) != 0 {
		t.Fatal("committed while ClickHouse is down")
	}
	if !c.Snapshot().Retrying || c.Snapshot().Backlog != 50 {
		t.Errorf("snapshot while down: %+v", c.Snapshot())
	}
	mu.Lock()
	down = false
	mu.Unlock()
	waitFor(t, "catch up", func() bool { return committed(sp) == 50 })
	if d, n := s.count(); d != 50 || n != 50 {
		t.Fatalf("rows: %d/%d", d, n)
	}
	if c.Snapshot().Dropped != 0 || c.Snapshot().Retrying {
		t.Errorf("snapshot: %+v", c.Snapshot())
	}
}

func poisonOn(id string) func([]ch.EventRow) error {
	return func(rows []ch.EventRow) error {
		for _, r := range rows {
			if r.EventID == id {
				return &clickhouse.Exception{Code: 53, Name: "DB::Exception", Message: "Type mismatch"}
			}
		}
		return nil
	}
}

func TestPoisonRowIsolatedAndDropped(t *testing.T) {
	sp := openSpool(t)
	s := newSink()
	s.setFail(poisonOn(eventID(337)))
	var ps [][]byte
	for i := 1; i <= 1000; i++ {
		ps = append(ps, track(t, i))
	}
	appendAll(t, sp, ps...)
	c, _, _ := start(t, sp, s, nil)
	waitFor(t, "commit", func() bool { return committed(sp) == 1000 })
	if d, _ := s.count(); d != 999 {
		t.Fatalf("written %d, want 999", d)
	}
	if s.rows[eventID(337)] != 0 {
		t.Fatal("poison row written")
	}
	snap := c.Snapshot()
	if snap.Dropped != 1 || snap.Written != 999 {
		t.Errorf("snapshot: %+v", snap)
	}
	s.mu.Lock()
	calls := s.calls
	s.mu.Unlock()
	if calls > 40 {
		t.Errorf("bisect took %d inserts", calls)
	}
}

// A lone poison record is not dropped by itself (it could be a systematic
// failure); once good records join the batch it is isolated.
func TestLonePoisonWaitsForNeighbours(t *testing.T) {
	sp := openSpool(t)
	s := newSink()
	s.setFail(poisonOn(eventID(1)))
	appendAll(t, sp, track(t, 1))
	c, _, _ := start(t, sp, s, nil)
	waitFor(t, "failures", func() bool { return c.Snapshot().Failures >= 2 })
	if committed(sp) != 0 || c.Snapshot().Dropped != 0 {
		t.Fatalf("lone row dropped: %+v", c.Snapshot())
	}
	appendAll(t, sp, track(t, 2), track(t, 3))
	waitFor(t, "commit", func() bool { return committed(sp) == 3 })
	if d, _ := s.count(); d != 2 || c.Snapshot().Dropped != 1 {
		t.Fatalf("written %d, snapshot %+v", d, c.Snapshot())
	}
}

// Every row rejected (schema mismatch): nothing is dropped, nothing committed.
func TestSystematicRejectionDropsNothing(t *testing.T) {
	sp := openSpool(t)
	s := newSink()
	s.setFail(func([]ch.EventRow) error { return &clickhouse.Exception{Code: 53, Message: "Type mismatch"} })
	var ps [][]byte
	for i := 1; i <= 40; i++ {
		ps = append(ps, track(t, i))
	}
	appendAll(t, sp, ps...)
	c, _, _ := start(t, sp, s, func(o *Options) { o.BatchSize = 40 })
	waitFor(t, "failures", func() bool { return c.Snapshot().Failures >= 3 })
	if committed(sp) != 0 || c.Snapshot().Dropped != 0 {
		t.Fatalf("systematic failure dropped data: %+v", c.Snapshot())
	}
	s.setFail(nil)
	waitFor(t, "commit", func() bool { return committed(sp) == 40 })
}

func TestCancelDuringBackoffDoesNotCommit(t *testing.T) {
	sp := openSpool(t)
	s := newSink()
	s.setFail(func([]ch.EventRow) error { return io.EOF })
	appendAll(t, sp, track(t, 1), track(t, 2))
	c, cancel, done := start(t, sp, s, func(o *Options) { o.BackoffMin = time.Hour; o.BackoffMax = time.Hour })
	waitFor(t, "failure", func() bool { return c.Snapshot().Failures >= 1 })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		done <- nil // for Cleanup
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return on cancel")
	}
	if committed(sp) != 0 {
		t.Fatal("committed an unwritten batch")
	}
}

// Cancel while an insert is in flight: the insert keeps its context (up to
// drainTimeout) and the batch is committed.
func TestCancelDuringInsertFinishesBatch(t *testing.T) {
	sp := openSpool(t)
	s := newSink()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s.setFail(func([]ch.EventRow) error {
		once.Do(func() { close(entered) })
		<-release
		return nil
	})
	appendAll(t, sp, track(t, 1))
	_, cancel, done := start(t, sp, s, nil)
	<-entered
	cancel()
	time.Sleep(20 * time.Millisecond)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	done <- nil
	if committed(sp) != 1 {
		t.Fatalf("committed %d, want 1", committed(sp))
	}
}

func TestIsDataError(t *testing.T) {
	cases := map[string]struct {
		err  error
		data bool
	}{
		"type mismatch":  {&clickhouse.Exception{Code: 53}, true},
		"cannot parse":   {fmt.Errorf("ch: insert events: %w", &clickhouse.Exception{Code: 27}), true},
		"too many parts": {&clickhouse.Exception{Code: 252}, false},
		"memory":         {&clickhouse.Exception{Code: 241}, false},
		"unknown table":  {&clickhouse.Exception{Code: 60}, false},
		"refused":        {&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, false},
		"eof":            {fmt.Errorf("x: %w", io.EOF), false},
		"deadline":       {context.DeadlineExceeded, false},
		"acquire":        {clickhouse.ErrAcquireConnTimeout, false},
		"client convert": {fmt.Errorf("ch: insert events: row 3: converting string to UUID"), true},
	}
	for name, c := range cases {
		if got := isDataError(c.err); got != c.data {
			t.Errorf("%s: isDataError = %v", name, got)
		}
	}
}

func TestFromEnv(t *testing.T) {
	env := map[string]string{EnvBatchSize: "500", EnvMaxWait: "250ms", EnvBackoffMax: "10s"}
	var o Options
	if err := o.FromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
		t.Fatal(err)
	}
	if o.BatchSize != 500 || o.MaxWait != 250*time.Millisecond || o.BackoffMax != 10*time.Second {
		t.Errorf("%+v", o)
	}
	env = map[string]string{EnvBatchSize: "0", EnvMaxWait: "soon"}
	if err := (&Options{}).FromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil {
		t.Error("bad values accepted")
	}
}

func TestJitterRange(t *testing.T) {
	for range 1000 {
		if d := jitter(time.Second); d < 500*time.Millisecond || d > time.Second {
			t.Fatalf("jitter %v", d)
		}
	}
}
