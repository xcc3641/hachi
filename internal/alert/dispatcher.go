package alert

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Backend is what the dispatcher needs from Postgres (*Store; fakes in tests).
type Backend interface {
	Rules(ctx context.Context) ([]Rule, error)
	Claim(ctx context.Context, f Firing) (id int64, ok bool, err error)
	Finish(ctx context.Context, id int64, r Result) error
	Enrich(ctx context.Context, a *Alert)
}

// Options configure a Dispatcher. Zero values take the defaults.
type Options struct {
	Backend     Backend
	Client      *http.Client // default: a client without its own timeout (Timeout bounds each attempt)
	Log         *slog.Logger
	QueueSize   int           // default 1000; when full the oldest alert is dropped
	Workers     int           // default 4
	Timeout     time.Duration // per attempt, default 10 s
	MaxAttempts int           // default 5
	Backoff     time.Duration // first retry delay, doubles up to MaxBackoff; default 1 s
	MaxBackoff  time.Duration // default 30 s
	RuleTTL     time.Duration // rules are re-read this often; default 30 s
	Flush       time.Duration // at shutdown keep sending this long; default 5 s
	Now         func() time.Time
	// PublicHost (HACHI_PUBLIC_HOST, read when empty) names this server in
	// the messages' deep links, hachi://issue/X?server=https://<host>, so
	// a console with several servers opens the issue on this one. None:
	// the link stays hachi://issue/X.
	PublicHost string
}

// Stats are the dispatcher's counters since start.
type Stats struct {
	Queued     int64 // (alert, rule) jobs accepted
	Dropped    int64 // dropped: queue full (oldest) or after shutdown
	Suppressed int64 // skipped by cooldown
	Sent       int64
	Failed     int64
	Backlog    int
}

type job struct {
	kind  Kind
	alert Alert
	rules []Rule // nil: match when rules are loaded
}

// Dispatcher implements the alert queue: Notify matches and enqueues without
// blocking; workers claim a firing (cooldown), format and POST with retries.
type Dispatcher struct {
	o   Options
	log *slog.Logger

	rules   atomic.Pointer[[]Rule]
	refresh chan struct{}

	mu     sync.Mutex
	cond   *sync.Cond
	queue  []job
	closed bool

	queued, dropped, suppressed, sent, failed atomic.Int64
}

// New builds a Dispatcher; call Run to start its workers.
func New(o Options) *Dispatcher {
	if o.Client == nil {
		o.Client = &http.Client{}
	}
	if o.QueueSize <= 0 {
		o.QueueSize = 1000
	}
	if o.Workers <= 0 {
		o.Workers = 4
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 5
	}
	if o.Backoff <= 0 {
		o.Backoff = time.Second
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = 30 * time.Second
	}
	if o.RuleTTL <= 0 {
		o.RuleTTL = 30 * time.Second
	}
	if o.Flush <= 0 {
		o.Flush = 5 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PublicHost == "" {
		o.PublicHost = os.Getenv("HACHI_PUBLIC_HOST")
	}
	d := &Dispatcher{o: o, log: o.Log, refresh: make(chan struct{}, 1)}
	if d.log == nil {
		d.log = slog.Default()
	}
	d.cond = sync.NewCond(&d.mu)
	return d
}

// Invalidate makes the dispatcher re-read the rules now (after CRUD).
func (d *Dispatcher) Invalidate() {
	select {
	case d.refresh <- struct{}{}:
	default:
	}
}

// SetRules replaces the cached rules (tests, and Run's reloads).
func (d *Dispatcher) SetRules(rs []Rule) { d.rules.Store(&rs) }

// Notify queues alert a of kind k for every matching rule and returns at
// once. It never touches the network or the database.
func (d *Dispatcher) Notify(k Kind, a Alert) {
	if a.FiredAt.IsZero() {
		a.FiredAt = d.o.Now()
	}
	j := job{kind: k, alert: a}
	if rs := d.rules.Load(); rs != nil {
		j.rules = Match(*rs, k, a.Project.ID, a.Issue.Level, a.Event.Environment)
		if len(j.rules) == 0 {
			return
		}
	}
	d.push(j)
}

// NotifyRule queues alert a for rule r only (spike scans match themselves).
func (d *Dispatcher) NotifyRule(r Rule, a Alert) {
	if a.FiredAt.IsZero() {
		a.FiredAt = d.o.Now()
	}
	d.push(job{kind: a.Kind, alert: a, rules: []Rule{r}})
}

func (d *Dispatcher) push(j job) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		d.dropped.Add(1)
		return
	}
	if len(d.queue) >= d.o.QueueSize {
		d.queue = d.queue[1:]
		d.dropped.Add(1)
		d.log.Warn("alert: queue full, dropped the oldest alert", "size", d.o.QueueSize)
	}
	d.queue = append(d.queue, j)
	d.queued.Add(1)
	d.cond.Signal()
}

// pop blocks until a job is available; ok = false once closed and empty.
func (d *Dispatcher) pop() (job, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for len(d.queue) == 0 && !d.closed {
		d.cond.Wait()
	}
	if len(d.queue) == 0 {
		return job{}, false
	}
	j := d.queue[0]
	d.queue = d.queue[1:]
	return j, true
}

// Stats returns the counters.
func (d *Dispatcher) Stats() Stats {
	d.mu.Lock()
	n := len(d.queue)
	d.mu.Unlock()
	return Stats{Queued: d.queued.Load(), Dropped: d.dropped.Load(), Suppressed: d.suppressed.Load(),
		Sent: d.sent.Load(), Failed: d.failed.Load(), Backlog: n}
}

// Run loads the rules, runs the workers and reloads rules every RuleTTL
// until ctx is cancelled; then it stops taking alerts, keeps sending what is
// queued for at most Flush, and returns.
func (d *Dispatcher) Run(ctx context.Context) error {
	sendCtx, cancelSend := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelSend()
	loaded := make(chan struct{})
	go func() {
		d.reloadUntilOK(ctx)
		close(loaded)
	}()
	var wg sync.WaitGroup
	for range d.o.Workers {
		wg.Go(func() {
			select {
			case <-loaded:
			case <-ctx.Done():
				// Rules never loaded: what is queued cannot be matched.
			}
			for {
				j, ok := d.pop()
				if !ok {
					return
				}
				d.handle(sendCtx, j)
			}
		})
	}
	t := time.NewTicker(d.o.RuleTTL)
	defer t.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-t.C:
			d.reload(ctx)
		case <-d.refresh:
			d.reload(ctx)
		}
	}
	d.mu.Lock()
	d.closed = true
	left := len(d.queue)
	d.cond.Broadcast()
	d.mu.Unlock()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d.o.Flush):
		cancelSend()
		<-done
		d.log.Warn("alert: shutdown flush timed out", "queued_at_shutdown", left)
	}
	return nil
}

func (d *Dispatcher) reload(ctx context.Context) bool {
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rs, err := d.o.Backend.Rules(rctx)
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("alert: load rules", "err", err)
		}
		return false
	}
	d.SetRules(rs)
	return true
}

func (d *Dispatcher) reloadUntilOK(ctx context.Context) {
	wait := time.Second
	for !d.reload(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, 30*time.Second)
	}
}

func (d *Dispatcher) handle(ctx context.Context, j job) {
	if ctx.Err() != nil {
		d.dropped.Add(1)
		return
	}
	rules := j.rules
	if rules == nil {
		rs := d.rules.Load()
		if rs == nil {
			d.dropped.Add(1)
			return
		}
		rules = Match(*rs, j.kind, j.alert.Project.ID, j.alert.Issue.Level, j.alert.Event.Environment)
	}
	enriched := false
	for _, r := range rules {
		f := Firing{RuleID: r.ID, ProjectID: j.alert.Project.ID, IssueID: j.alert.Issue.ID, Kind: j.kind,
			EventID: j.alert.Event.EventID, Cooldown: r.Cooldown, At: j.alert.FiredAt}
		if j.kind == KindTest {
			f.Cooldown = 0
		}
		id, ok, err := d.o.Backend.Claim(ctx, f)
		if err != nil {
			d.failed.Add(1)
			d.log.Error("alert: record firing", "rule", r.ID, "err", err)
			continue
		}
		if !ok {
			d.suppressed.Add(1)
			continue
		}
		if !enriched {
			d.o.Backend.Enrich(ctx, &j.alert)
			enriched = true
		}
		a := j.alert
		a.Kind, a.RuleID, a.Rule = j.kind, r.ID, r.Name
		res := d.deliver(ctx, r, a)
		if res.Status == "sent" {
			d.sent.Add(1)
		} else {
			d.failed.Add(1)
			d.log.Warn("alert: webhook failed", "rule", r.ID, "host", URLHost(r.WebhookURL), "short_id", a.Issue.ShortID,
				"attempts", res.Attempts, "http_status", res.HTTPStatus, "err", res.Err)
		}
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if err := d.o.Backend.Finish(fctx, id, res); err != nil {
			d.log.Error("alert: record result", "rule", r.ID, "err", err)
		}
		cancel()
	}
}

// Body formats a for rule r's format.
func Body(r Rule, a Alert) ([]byte, error) {
	if r.Format == "discord" {
		return EncodeDiscord(a)
	}
	return EncodeJSON(a)
}

// deliver POSTs with retries: network errors, 429 and 5xx are retried with
// exponential backoff (429's Retry-After wins, up to MaxBackoff); other
// statuses fail at once.
func (d *Dispatcher) deliver(ctx context.Context, r Rule, a Alert) Result {
	a.DeepLink = ServerDeepLink(a.DeepLink, d.o.PublicHost)
	body, err := Body(r, a)
	if err != nil {
		return Result{Status: "failed", Err: "encode: " + err.Error()}
	}
	var res Result
	wait := d.o.Backoff
	for attempt := 1; attempt <= d.o.MaxAttempts; attempt++ {
		res.Attempts = attempt
		status, retryAfter, err := d.post(ctx, r.WebhookURL, body)
		res.HTTPStatus = status
		if err == nil && status >= 200 && status < 300 {
			res.Status, res.Err = "sent", ""
			return res
		}
		retry := err != nil || status == http.StatusTooManyRequests || status >= 500
		if err != nil {
			res.Err = err.Error()
		} else {
			res.Err = "HTTP " + strconv.Itoa(status)
		}
		if !retry || attempt == d.o.MaxAttempts || ctx.Err() != nil {
			break
		}
		delay := wait
		if retryAfter > 0 {
			delay = min(retryAfter, d.o.MaxBackoff)
		}
		select {
		case <-ctx.Done():
			res.Status = "failed"
			return res
		case <-time.After(delay):
		}
		wait = min(wait*2, d.o.MaxBackoff)
	}
	res.Status = "failed"
	return res
}

// errTimeout hides the URL that net/http puts into its errors.
var errTimeout = errors.New("timeout")

func (d *Dispatcher) post(ctx context.Context, url string, body []byte) (status int, retryAfter time.Duration, err error) {
	actx, cancel := context.WithTimeout(ctx, d.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, 0, errors.New("bad webhook url")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "hachi-alert/1")
	resp, err := d.o.Client.Do(req)
	if err != nil {
		if actx.Err() != nil {
			return 0, 0, errTimeout
		}
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) && ue.Unwrap() != nil {
			return 0, 0, fmt.Errorf("request failed: %v", ue.Unwrap()) // *url.Error minus the URL
		}
		return 0, 0, errors.New("request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if s := resp.Header.Get("Retry-After"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			retryAfter = time.Duration(n) * time.Second
		}
	}
	return resp.StatusCode, retryAfter, nil
}

// SendTest sends a fake alert to rule r right now (hachi admin alert test)
// and records it as a test firing; no cooldown.
func (d *Dispatcher) SendTest(ctx context.Context, r Rule) (Result, error) {
	a := TestAlert(d.o.Now())
	f := Firing{RuleID: r.ID, Kind: KindTest, At: a.FiredAt}
	id, _, err := d.o.Backend.Claim(ctx, f)
	if err != nil {
		return Result{}, err
	}
	a.RuleID, a.Rule = r.ID, r.Name
	res := d.deliver(ctx, r, a)
	return res, d.o.Backend.Finish(context.WithoutCancel(ctx), id, res)
}

// TestAlert is the fake issue of a test message.
func TestAlert(now time.Time) Alert {
	return Alert{
		Kind: KindTest, FiredAt: now,
		Project: Project{Slug: "hachi", Name: "hachi"},
		Issue: Issue{ShortID: "TEST-1", Title: "StateError: hachi test alert", Culprit: "main.dart in triggerTest",
			Level: "error", Count: 1, UserCount: 1, FirstRelease: "app@1.0.0+1", LastRelease: "app@1.0.0+1",
			FirstSeen: now, LastSeen: now},
		Event: Event{EventID: "00000000000000000000000000000000", TS: now, Release: "app@1.0.0+1",
			Environment: "production", Platform: "other", OS: "iOS", OSVersion: "18.4", SDKName: "sentry.dart.flutter",
			TopFrame: "triggerTest (lib/main.dart:1)"},
		DeepLink: "hachi://issue/TEST-1",
	}
}
