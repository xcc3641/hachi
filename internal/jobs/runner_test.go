package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
)

func migratedPG(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testutil.PG(t)
	if err := pg.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestLease(t *testing.T) {
	ctx := context.Background()
	pool := migratedPG(t)

	a, err := AcquireLease(ctx, pool, "j", "a", 2*time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	if string(a.Cursor) != "{}" {
		t.Errorf("cursor %s", a.Cursor)
	}
	// Re-acquire by the same owner is fine; another owner is refused.
	if _, err := AcquireLease(ctx, pool, "j", "a", 2*time.Second, false); err != nil {
		t.Fatalf("same owner: %v", err)
	}
	_, err = AcquireLease(ctx, pool, "j", "b", 2*time.Second, false)
	var held *HeldError
	if !errors.As(err, &held) || !errors.Is(err, ErrLeaseHeld) || held.Owner != "a" || held.Until.IsZero() {
		t.Fatalf("other owner: %v", err)
	}

	// Renew extends it past the original expiry.
	time.Sleep(1200 * time.Millisecond)
	if err := a.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond) // 2.4 s after acquire, 1.2 s after renew
	if _, err := AcquireLease(ctx, pool, "j", "b", 2*time.Second, false); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("renewed lease taken: %v", err)
	}

	// Expiry: once locked_until passes, another owner gets it and a's renew reports lost.
	if _, err := pool.Exec(ctx, `UPDATE job_state SET locked_until = now() - interval '1 second' WHERE name = 'j'`); err != nil {
		t.Fatal(err)
	}
	b, err := AcquireLease(ctx, pool, "j", "b", 2*time.Second, false)
	if err != nil {
		t.Fatalf("expired lease: %v", err)
	}
	if err := a.Renew(ctx); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("renew after takeover: %v", err)
	}
	// a's release must not free b's lease.
	if err := a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLease(ctx, pool, "j", "c", 2*time.Second, false); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("foreign release freed the lease: %v", err)
	}
	// force steals; release frees.
	c, err := AcquireLease(ctx, pool, "j", "c", 2*time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Renew(ctx); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("renew after force: %v", err)
	}
	if err := c.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLease(ctx, pool, "j", "d", 2*time.Second, false); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestLeaseKeepRenews(t *testing.T) {
	ctx := context.Background()
	pool := migratedPG(t)
	l, err := AcquireLease(ctx, pool, "k", "a", 1500*time.Millisecond, false)
	if err != nil {
		t.Fatal(err)
	}
	stop := l.Keep(func() { t.Error("lost") })
	time.Sleep(3 * time.Second) // twice the TTL
	if _, err := AcquireLease(ctx, pool, "k", "b", time.Second, false); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("kept lease expired: %v", err)
	}
	stop()

	lost := make(chan struct{})
	l2, err := AcquireLease(ctx, pool, "k", "a", 1500*time.Millisecond, false)
	if err != nil {
		t.Fatal(err)
	}
	stop = l2.Keep(func() { close(lost) })
	defer stop()
	if _, err := AcquireLease(ctx, pool, "k", "b", time.Second, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-lost:
	case <-time.After(3 * time.Second):
		t.Fatal("Keep did not report the stolen lease")
	}
}

func TestRunNow(t *testing.T) {
	ctx := context.Background()
	pool := migratedPG(t)
	r := New(Options{PG: pool, Owner: "test", LeaseTTL: 3 * time.Second})

	gate := make(chan struct{})
	r.Register(Job{Name: "ok", Schedule: Every(time.Hour), Run: func(ctx context.Context) error {
		if string(PrevCursor(ctx)) != "{}" && string(PrevCursor(ctx)) != `{"n":1}` {
			t.Errorf("prev cursor %s", PrevCursor(ctx))
		}
		return SetCursor(ctx, map[string]int{"n": 1})
	}})
	r.Register(Job{Name: "fail", Schedule: Every(time.Hour), Run: func(ctx context.Context) error {
		return errors.New("boom")
	}})
	r.Register(Job{Name: "panic", Schedule: Every(time.Hour), Run: func(ctx context.Context) error {
		panic("kaput")
	}})
	r.Register(Job{Name: "slow", Schedule: Every(time.Hour), Timeout: 200 * time.Millisecond, Run: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}})
	r.Register(Job{Name: "gated", Schedule: Every(time.Hour), Run: func(ctx context.Context) error {
		<-gate
		return nil
	}})

	if err := r.RunNow(ctx, "ok", false); err != nil {
		t.Fatal(err)
	}
	if err := r.RunNow(ctx, "fail", false); err == nil || err.Error() != "boom" {
		t.Fatalf("fail: %v", err)
	}
	if err := r.RunNow(ctx, "panic", false); err == nil || !strings.Contains(err.Error(), "panic: kaput") {
		t.Fatalf("panic: %v", err)
	}
	if err := r.RunNow(ctx, "slow", false); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("slow: %v", err)
	}
	if err := r.RunNow(ctx, "nope", false); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("unknown: %v", err)
	}

	// In-process mutual exclusion.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _ = r.RunNow(ctx, "gated", false) }()
	deadline := time.Now().Add(5 * time.Second)
	for !runningIn(r, "gated") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := r.RunNow(ctx, "gated", false); !errors.Is(err, ErrRunning) {
		t.Fatalf("second run: %v", err)
	}
	// Another process sees the lease.
	other := New(Options{PG: pool, Owner: "other"})
	other.Register(Job{Name: "gated", Schedule: Every(time.Hour), Run: func(context.Context) error { return nil }})
	if err := other.RunNow(ctx, "gated", false); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("other process: %v", err)
	}
	close(gate)
	wg.Wait()

	states, err := LoadStates(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	ok := states["ok"]
	if !ok.LastOK || ok.LastOKMs == 0 || ok.LastFinishedMs == 0 || ok.LastStartedMs == 0 || ok.Running || ok.LastError != "" {
		t.Errorf("ok state %+v", ok)
	}
	var cur map[string]int
	if err := json.Unmarshal(ok.Cursor, &cur); err != nil || cur["n"] != 1 {
		t.Errorf("cursor %s", ok.Cursor)
	}
	if f := states["fail"]; f.LastOK || f.LastError != "boom" || f.LastOKMs != 0 || f.LastFinishedMs == 0 {
		t.Errorf("fail state %+v", f)
	}
	if p := states["panic"]; p.LastOK || !strings.HasPrefix(p.LastError, "panic: kaput") {
		t.Errorf("panic state %+v", p)
	}
	if g := states["gated"]; !g.LastOK || g.Running {
		t.Errorf("gated state %+v", g)
	}
	// Memory status matches.
	for _, s := range r.Status() {
		if s.Name == "fail" && (s.LastOK || s.LastError != "boom" || s.Schedule != "every 1h0m0s") {
			t.Errorf("Status fail %+v", s)
		}
	}
}

func runningIn(r *Runner, name string) bool {
	for _, s := range r.Status() {
		if s.Name == name {
			return s.Running
		}
	}
	return false
}

// Run catches up on a missed daily job at startup and runs Startup hooks.
func TestRunCatchUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := migratedPG(t)
	ran := make(chan string, 4)
	r := New(Options{PG: pool, Owner: "serve"})
	r.Register(Job{Name: "daily", Schedule: DailyAt(0, 20, Tokyo),
		Startup: func(context.Context) error { ran <- "startup"; return nil },
		Run:     func(context.Context) error { ran <- "run"; return nil }})
	// "fresh" succeeded just now: not due.
	if _, err := pool.Exec(ctx, `INSERT INTO job_state (name, last_ok_at) VALUES ('fresh', now())`); err != nil {
		t.Fatal(err)
	}
	r.Register(Job{Name: "fresh", Schedule: Every(time.Hour), Run: func(context.Context) error { ran <- "fresh"; return nil }})
	done := make(chan struct{})
	go func() { _ = r.Run(ctx); close(done) }()
	got := map[string]bool{}
	timeout := time.After(10 * time.Second)
	for len(got) < 2 {
		select {
		case s := <-ran:
			got[s] = true
		case <-timeout:
			t.Fatalf("got %v", got)
		}
	}
	if !got["startup"] || !got["run"] {
		t.Fatalf("got %v", got)
	}
	select {
	case s := <-ran:
		t.Fatalf("unexpected %s", s)
	case <-time.After(300 * time.Millisecond):
	}
	for _, s := range r.Status() {
		if s.Name == "fresh" && (s.NextRunMs == 0 || time.UnixMilli(s.NextRunMs).Before(time.Now().Add(50*time.Minute))) {
			t.Errorf("fresh next run %v", time.UnixMilli(s.NextRunMs))
		}
	}
	cancel()
	<-done
}
