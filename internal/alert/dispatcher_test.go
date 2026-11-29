package alert

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// fakeBackend keeps firings in memory; cooldown like Store.Claim.
type fakeBackend struct {
	mu      sync.Mutex
	rules   []Rule
	firings []Firing
	results map[int64]Result
}

func (f *fakeBackend) Rules(context.Context) ([]Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Rule(nil), f.rules...), nil
}

func (f *fakeBackend) Claim(_ context.Context, x Firing) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if x.Cooldown > 0 && x.IssueID != 0 {
		for _, p := range f.firings {
			if p.RuleID == x.RuleID && p.IssueID == x.IssueID && p.Kind == x.Kind && p.At.After(x.At.Add(-x.Cooldown)) {
				return 0, false, nil
			}
		}
	}
	f.firings = append(f.firings, x)
	return int64(len(f.firings)), true, nil
}

func (f *fakeBackend) Finish(_ context.Context, id int64, r Result) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.results == nil {
		f.results = map[int64]Result{}
	}
	f.results[id] = r
	return nil
}

func (f *fakeBackend) Enrich(context.Context, *Alert) {}

func (f *fakeBackend) result(id int64) (Result, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.results[id]
	return r, ok
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func start(t *testing.T, o Options) (*Dispatcher, context.CancelFunc, chan struct{}) {
	t.Helper()
	d := New(o)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = d.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "rules", func() bool { return d.rules.Load() != nil })
	return d, cancel, done
}

func rule(id int64, url string, f api.WebhookFormat) Rule {
	return Rule{ID: id, Name: "r", Enabled: true, Trigger: api.TriggerNewOrRegressed, WebhookURL: url, Format: f, Cooldown: time.Minute}
}

func TestDeliverRetriesThenSends(t *testing.T) {
	var hits atomic.Int32
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	b := &fakeBackend{rules: []Rule{rule(1, srv.URL, api.WebhookJSON)}}
	d, _, _ := start(t, Options{Backend: b, Backoff: time.Millisecond})
	d.Notify(KindNewIssue, sampleAlert())
	waitFor(t, "result", func() bool { _, ok := b.result(1); return ok })
	res, _ := b.result(1)
	if res.Status != "sent" || res.Attempts != 3 || res.HTTPStatus != 204 {
		t.Fatalf("result %+v", res)
	}
	var p JSONPayload
	if err := json.Unmarshal(body, &p); err != nil || p.Type != KindNewIssue || p.Issue.ShortID != "CLIPAPP-26" || p.Rule.ID != 1 {
		t.Fatalf("payload %s (%v)", body, err)
	}
	for _, forbid := range []string{"hachi://", "http://", "https://", `"deep_link"`} {
		if strings.Contains(string(body), forbid) {
			t.Fatalf("payload must not contain %q: %s", forbid, body)
		}
	}
}

func TestDeliverGivesUp(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer bad.Close()
	b := &fakeBackend{rules: []Rule{rule(1, srv.URL, api.WebhookJSON), rule(2, bad.URL, api.WebhookDiscord)}}
	d, _, _ := start(t, Options{Backend: b, Backoff: time.Millisecond, MaxAttempts: 4})
	d.Notify(KindRegressed, sampleAlert())
	waitFor(t, "results", func() bool { _, a := b.result(1); _, c := b.result(2); return a && c })
	r1, _ := b.result(1)
	if r1.Status != "failed" || r1.Attempts != 4 || r1.HTTPStatus != 502 || hits.Load() != 4 {
		t.Errorf("5xx: %+v hits %d", r1, hits.Load())
	}
	r2, _ := b.result(2)
	if r2.Status != "failed" || r2.Attempts != 1 || r2.HTTPStatus != 404 {
		t.Errorf("4xx must not retry: %+v", r2)
	}
	if s := d.Stats(); s.Failed != 2 || s.Sent != 0 {
		t.Errorf("stats %+v", s)
	}
}

// A webhook that never answers neither blocks Notify (the pipeline) nor the
// per-attempt timeout.
func TestSlowWebhookDoesNotBlock(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	b := &fakeBackend{rules: []Rule{rule(1, srv.URL, api.WebhookJSON)}}
	d, _, _ := start(t, Options{Backend: b, Timeout: 100 * time.Millisecond, MaxAttempts: 2, Backoff: time.Millisecond, Flush: 100 * time.Millisecond})
	t0 := time.Now()
	for i := range 50 {
		a := sampleAlert()
		a.Issue.ID = int64(100 + i)
		d.Notify(KindNewIssue, a)
	}
	if el := time.Since(t0); el > 50*time.Millisecond {
		t.Fatalf("50 Notify calls took %v", el)
	}
	waitFor(t, "first timeout", func() bool { r, ok := b.result(1); return ok && r.Status == "failed" })
	if r, _ := b.result(1); r.Err != "timeout" || r.Attempts != 2 {
		t.Errorf("result %+v", r)
	}
}

func TestQueueFullDropsOldest(t *testing.T) {
	b := &fakeBackend{}
	d := New(Options{Backend: b, QueueSize: 3})
	d.SetRules([]Rule{rule(1, "http://127.0.0.1:1/x", api.WebhookJSON)})
	for i := range 5 {
		a := sampleAlert()
		a.Issue.ID = int64(i + 1)
		d.Notify(KindNewIssue, a)
	}
	s := d.Stats()
	if s.Dropped != 2 || s.Backlog != 3 || s.Queued != 5 {
		t.Fatalf("stats %+v", s)
	}
	if d.queue[0].alert.Issue.ID != 3 || d.queue[2].alert.Issue.ID != 5 {
		t.Errorf("kept %d…%d, want 3…5", d.queue[0].alert.Issue.ID, d.queue[2].alert.Issue.ID)
	}
}

func TestNoMatchNotQueued(t *testing.T) {
	d := New(Options{Backend: &fakeBackend{}})
	r := rule(1, "http://127.0.0.1:1/x", api.WebhookJSON)
	r.Trigger = api.TriggerRegressed
	d.SetRules([]Rule{r})
	d.Notify(KindNewIssue, sampleAlert())
	if s := d.Stats(); s.Queued != 0 {
		t.Errorf("queued %d", s.Queued)
	}
}

func TestCooldownPerKind(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	now := fired
	b := &fakeBackend{rules: []Rule{rule(1, srv.URL, api.WebhookJSON)}}
	d, _, _ := start(t, Options{Backend: b, Workers: 1, Now: func() time.Time { return now }}) // one worker: claims in order
	send := func(k Kind, at time.Time) {
		a := sampleAlert()
		a.FiredAt = at
		d.Notify(k, a)
	}
	send(KindNewIssue, now)
	send(KindNewIssue, now.Add(30*time.Second))  // same kind inside 1 min: suppressed
	send(KindRegressed, now.Add(30*time.Second)) // other kind: its own cooldown
	send(KindNewIssue, now.Add(61*time.Second))  // cooldown over
	waitFor(t, "3 sends", func() bool { return hits.Load() == 3 && d.Stats().Suppressed == 1 })
}

// At shutdown queued alerts are still sent (within Flush).
func TestShutdownFlushes(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	b := &fakeBackend{rules: []Rule{rule(1, srv.URL, api.WebhookJSON)}}
	d := New(Options{Backend: b, Workers: 1})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = d.Run(ctx); close(done) }()
	waitFor(t, "rules", func() bool { return d.rules.Load() != nil })
	for i := range 10 {
		a := sampleAlert()
		a.Issue.ID = int64(i + 1)
		d.Notify(KindNewIssue, a)
	}
	cancel()
	<-done
	if hits.Load() != 10 {
		t.Errorf("flushed %d of 10", hits.Load())
	}
	d.Notify(KindNewIssue, sampleAlert())
	if d.Stats().Dropped != 1 {
		t.Error("alert after shutdown not counted as dropped")
	}
}

// Alerts that arrive before the first rule load are matched later.
func TestEarlyAlertsWaitForRules(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	b := &fakeBackend{rules: []Rule{rule(1, srv.URL, api.WebhookDiscord)}}
	d := New(Options{Backend: b})
	d.Notify(KindNewIssue, sampleAlert()) // rules not loaded yet
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = d.Run(ctx) }()
	waitFor(t, "send", func() bool { return hits.Load() == 1 })
}
