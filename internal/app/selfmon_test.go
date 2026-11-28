package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testDeps(bg context.Context) *Deps {
	return &Deps{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), bg: bg, wg: &sync.WaitGroup{}}
}

// TestGoRestartsOnPanic: a panicking task is restarted after the backoff and
// the process (test) survives; an error ends the task; cancel stops a
// pending restart.
func TestGoRestartsOnPanic(t *testing.T) {
	restartMin, restartMax = 10*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { restartMin, restartMax = time.Second, time.Minute })

	bg, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := testDeps(bg)
	var runs atomic.Int32
	d.Go("panicky", func(ctx context.Context) error {
		if runs.Add(1) <= 3 {
			panic("boom")
		}
		return nil
	})
	var errRuns atomic.Int32
	d.Go("failing", func(ctx context.Context) error {
		errRuns.Add(1)
		return errors.New("nope")
	})
	done := make(chan struct{})
	go func() { d.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("tasks did not finish")
	}
	if runs.Load() != 4 || errRuns.Load() != 1 {
		t.Fatalf("panicky ran %d times (want 4), failing %d (want 1)", runs.Load(), errRuns.Load())
	}

	// Shutdown during the backoff: no restart, Go's goroutine returns.
	restartMin = time.Hour
	bg2, cancel2 := context.WithCancel(context.Background())
	d2 := testDeps(bg2)
	var n atomic.Int32
	d2.Go("dies", func(ctx context.Context) error { n.Add(1); panic("x") })
	time.Sleep(50 * time.Millisecond)
	cancel2()
	d2.wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("ran %d times", n.Load())
	}
}
