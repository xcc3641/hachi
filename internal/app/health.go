package app

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
)

const pingTimeout = 2 * time.Second

// health serves /healthz (process alive) and /readyz (both databases answer),
// and keeps a background probe that logs up/down transitions. The probe also
// keeps the pools dialing while a database is down, so recovery needs no
// restart.
func health(ctx context.Context, d *Deps) error {
	d.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpd.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	d.Mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		checks := probe(r.Context(), d)
		status, code := "ok", http.StatusOK
		for _, v := range checks {
			if v != "ok" {
				status, code = "unavailable", http.StatusServiceUnavailable
			}
		}
		httpd.WriteJSON(w, code, map[string]any{"status": status, "checks": checks})
	})

	d.Go("health-probe", func(ctx context.Context) error {
		last := map[string]string{}
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			for name, v := range probe(ctx, d) {
				if v != last[name] {
					d.Log.Info("dependency state", "dep", name, "state", v)
					last[name] = v
				}
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	})
	return nil
}

// probe pings both databases in parallel. Values are "ok" or "unavailable";
// driver errors stay in the server log — /readyz is unauthenticated and must
// not reveal internal hostnames.
func probe(ctx context.Context, d *Deps) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = map[string]string{}
	)
	check := func(name string, ping func(context.Context) error) {
		defer wg.Done()
		v := "ok"
		if err := ping(ctx); err != nil {
			v = "unavailable"
			d.Log.Debug("ping failed", "dep", name, "err", err)
		}
		mu.Lock()
		out[name] = v
		mu.Unlock()
	}
	wg.Add(2)
	go check("postgres", func(ctx context.Context) error { return pg.Ping(ctx, d.PG) })
	go check("clickhouse", func(ctx context.Context) error { return ch.Ping(ctx, d.CH) })
	wg.Wait()
	out["spool"] = "ok"
	if d.AnalyticsSpool.Stats().Full || d.SentrySpool.Stats().Full {
		out["spool"] = "full"
	}
	return out
}
