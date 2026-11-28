package app

import (
	"context"
	"fmt"
	"github.com/xcc3641/hachi/internal/spool"
	"net/http"
	"os"
	"runtime/debug"
	"time"

	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/selfmon"
	"github.com/xcc3641/hachi/pkg/api"
)

// selfMonitor (M6-2) reports hachi's own panics, and background tasks that
// fail, to the project HACHI_SELF_PROJECT (slug; empty = off) through the
// sentry queue. It runs first so every d.Go task is covered. Outside
// production it also mounts POST /v1/debug/panic (admin) to test that.
func selfMonitor(ctx context.Context, d *Deps) error {
	d.selfMon = selfmon.New(selfmon.Options{
		Project: os.Getenv(selfmon.EnvProject),
		Resolve: func(ctx context.Context, slug string) (int64, error) {
			p, err := d.Auth.ResolveProject(ctx, slug)
			return p.ID, err
		},
		Spool: d.SentrySpool, Release: "hachi@" + buildSHA(d.Cfg.Version),
		Environment: d.Cfg.Env, Log: d.Log,
	})
	if r := d.selfMon; r != nil {
		httpd.SetPanicHook(func(ctx context.Context, v any, _ []byte) {
			r.Panic(selfmon.WithRequestID(ctx, httpd.RequestID(ctx)), "http", v)
		})
	} else {
		httpd.SetPanicHook(nil)
	}
	if d.Cfg.Env != "production" {
		httpd.HandleFunc(d.Mux, d.Auth, httpd.Route(http.MethodPost, api.PathDebugPanic), debugPanic)
	}
	return nil
}

// debugPanic always panics: the in-app frame self-monitoring should point at.
func debugPanic(w http.ResponseWriter, r *http.Request) {
	panic(fmt.Sprintf("hachi: test panic from POST %s", api.PathDebugPanic))
}

// buildSHA is the git sha `hachi serve` was given, else the one Go stamped
// into the binary, else "unknown".
func buildSHA(v string) string {
	if v != "" && v != "unknown" {
		return v
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 12 {
				return s.Value[:12]
			}
		}
	}
	return "unknown"
}

// Restart policy for background tasks that panic: wait 1s, doubling to 1
// minute; a run that lasted a minute or more resets it.
var (
	restartMin = time.Second
	restartMax = time.Minute
)

// replay wraps a spool consumer's run loop so every (re)start begins at the
// committed checkpoint: a batch that was read but not committed when the task
// panicked is read again instead of being skipped by the next Commit.
func replay(s *spool.Spool, consumer string, run func(ctx context.Context) error) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		s.Consumer(consumer).Rewind()
		return run(ctx)
	}
}

// supervise runs fn until it returns. A returned error is logged and
// reported, and the task ends (as before M6-2). A panic is logged, reported
// and fn is started again after the backoff, unless the process is stopping.
// A restarted spool consumer resumes after the batch it panicked on (Read
// continues from its last read, not from the checkpoint).
func (d *Deps) supervise(name string, fn func(ctx context.Context) error) {
	backoff := restartMin
	for {
		start := time.Now()
		err, panicked := d.runTask(name, fn)
		if d.bg.Err() != nil {
			return
		}
		if !panicked {
			if err != nil {
				d.Log.Error("background task failed", "task", name, "err", err)
				d.selfMon.Error(d.bg, name, err)
			}
			return
		}
		if time.Since(start) >= restartMax {
			backoff = restartMin
		}
		d.Log.Error("background task panicked; restarting", "task", name, "after", backoff.String())
		select {
		case <-d.bg.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, restartMax)
	}
}

func (d *Deps) runTask(name string, fn func(ctx context.Context) error) (err error, panicked bool) {
	defer func() {
		if v := recover(); v != nil {
			panicked = true
			d.Log.Error("background task panic", "task", name, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			d.selfMon.Panic(d.bg, name, v)
		}
	}()
	return fn(d.bg), false
}
