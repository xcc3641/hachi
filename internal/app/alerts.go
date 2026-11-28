package app

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/xcc3641/hachi/internal/alert"
	"github.com/xcc3641/hachi/internal/jobs"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
)

// alerts (M3-7) serves /v1/alert-rules, runs the webhook dispatcher and the
// spike scan (job alert-spike, every minute). The crash pipeline's notifier
// is crashNotifier(d), the same dispatcher. HACHI_ALERT_ALLOW_HTTP_HOSTS:
// comma-separated hosts that may take plain-http webhooks besides loopback
// (host.docker.internal for a hook on the Docker host).
func alerts(ctx context.Context, d *Deps) error {
	disp := alertDispatcher(d)
	store := alert.NewStore(d.PG)
	(&alert.API{Store: store, Projects: d.Auth, Auth: d.Auth, OnChange: disp.Invalidate, AllowHTTP: allowHTTPHosts()}).Register(d.Mux)
	d.Go("alert-dispatcher", disp.Run)
	r := jobs.New(jobs.Options{PG: d.PG, Log: d.Log})
	r.Register(jobs.Job{Name: alert.SpikeJob, Schedule: jobs.Every(time.Minute), Timeout: 50 * time.Second,
		Run: func(ctx context.Context) error {
			n, err := alert.ScanSpikes(ctx, store, disp, time.Now())
			_ = jobs.SetCursor(ctx, map[string]any{"hits": n})
			return err
		}})
	d.Go("alert-jobs", r.Run)
	return nil
}

func allowHTTPHosts() []string {
	var out []string
	for _, h := range strings.Split(os.Getenv("HACHI_ALERT_ALLOW_HTTP_HOSTS"), ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			out = append(out, h)
		}
	}
	return out
}

var dispatchers sync.Map // *Deps → *alert.Dispatcher

// alertDispatcher is the process's one dispatcher, whichever module asks first.
func alertDispatcher(d *Deps) *alert.Dispatcher {
	if v, ok := dispatchers.Load(d); ok {
		return v.(*alert.Dispatcher)
	}
	v, _ := dispatchers.LoadOrStore(d, alert.New(alert.Options{Backend: alert.NewStore(d.PG), Log: d.Log}))
	return v.(*alert.Dispatcher)
}

// crashNotifier keeps the log line and queues webhook alerts.
func crashNotifier(d *Deps) crash.Notifier {
	return alert.Multi{crash.LogNotifier{Log: d.Log}, alert.CrashNotifier{D: alertDispatcher(d)}}
}
