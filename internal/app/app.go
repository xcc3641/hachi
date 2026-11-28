// Package app is the composition root of `hachi serve`: it opens the stores,
// runs every registered module (modules.go), serves HTTP and shuts down in
// order.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
)

const shutdownTimeout = 20 * time.Second

// Run serves until ctx is cancelled (SIGINT / SIGTERM in `hachi serve`), then
// shuts down: stop HTTP → cancel background tasks and wait → close stores.
// A database being unreachable is not fatal; /readyz reports it and the pools
// redial on their own. A malformed DSN is fatal.
func Run(ctx context.Context, cfg config.Config) error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return fmt.Errorf("data dir: %w", err)
	}

	pgPool, err := pg.Open(ctx, cfg.PGDSN)
	if err != nil {
		return err
	}
	defer pgPool.Close()

	chConn, err := ch.Open(cfg.CHDSN)
	if err != nil {
		return err
	}
	defer chConn.Close()

	bg, cancelBG := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelBG()
	var wg sync.WaitGroup

	keys, err := auth.StaticFromSpec(os.Getenv("HACHI_DEV_KEYS"))
	if err != nil {
		return err
	}
	authSvc := auth.New(pgPool, auth.Options{Static: keys, DevFallback: cfg.Env == "dev", Log: log})
	analyticsSpool, err := openSpool(cfg.DataDir, "analytics", "events", "people")
	if err != nil {
		return err
	}
	defer analyticsSpool.Close()
	sentrySpool, err := openSpool(cfg.DataDir, "sentry", "crash")
	if err != nil {
		return err
	}
	defer sentrySpool.Close()

	d := &Deps{
		Cfg: cfg, Log: log, PG: pgPool, CH: chConn, Mux: http.NewServeMux(),
		Keys: authSvc, Auth: authSvc, AnalyticsSpool: analyticsSpool, SentrySpool: sentrySpool,
		CHReady: ch.NewReady(),
		bg:      bg, wg: &wg,
	}
	for _, m := range modules {
		if err := m(ctx, d); err != nil {
			cancelBG()
			wg.Wait()
			return fmt.Errorf("module init: %w", err)
		}
	}
	d.Mux.Handle("/", fallback(d))

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		cancelBG()
		wg.Wait()
		return fmt.Errorf("listen: %w", err)
	}
	srv := &http.Server{
		Handler:           httpd.Handler(d.Mux, log),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	log.Info("listening", "addr", ln.Addr().String(), "env", cfg.Env, "data_dir", cfg.DataDir)

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case err := <-serveErr:
		cancelBG()
		wg.Wait()
		return fmt.Errorf("http: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Warn("http shutdown", "err", err)
	}
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Warn("http serve", "err", err)
	}
	cancelBG()
	wg.Wait()
	log.Info("stopped")
	return nil
}

// openSpool opens <data>/spool/<topic> with its full consumer set.
func openSpool(dataDir, topic string, consumers ...string) (*spool.Spool, error) {
	opts := spool.DefaultOptions()
	opts.Consumers = consumers
	// HACHI_SPOOL_MAX_BYTES caps each queue (default 2GiB); the VPS box sets
	// 1GiB so two full queues cannot eat its small disk.
	if v := os.Getenv("HACHI_SPOOL_MAX_BYTES"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 64<<20 {
			return nil, fmt.Errorf("HACHI_SPOOL_MAX_BYTES=%q: want bytes, at least 67108864", v)
		}
		opts.MaxBytes = n
	}
	s, err := spool.Open(filepath.Join(dataDir, "spool", topic), opts)
	if err != nil {
		return nil, fmt.Errorf("spool %s: %w", topic, err)
	}
	return s, nil
}
