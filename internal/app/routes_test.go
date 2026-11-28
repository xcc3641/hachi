package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/admin"
	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/config"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
)

// TestRoutesRegister runs every module against stores that are not there
// and mounts the fallback, as Run does: ServeMux panics on conflicting
// patterns (a "GET /" against sentrycli's method-less /api/0/ catch-alls
// did once), which would stop `hachi serve` at startup.
func TestRoutesRegister(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir(), Env: "test",
		PGDSN: "postgres://nobody:x@127.0.0.1:1/none?connect_timeout=1", CHDSN: "clickhouse://nobody:x@127.0.0.1:1/none"}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	pgPool, err := pg.Open(ctx, cfg.PGDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pgPool.Close()
	chConn, err := ch.Open(cfg.CHDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer chConn.Close()
	as, err := openSpool(cfg.DataDir, "analytics", "events", "people")
	if err != nil {
		t.Fatal(err)
	}
	defer as.Close()
	ss, err := openSpool(cfg.DataDir, "sentry", "crash")
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	bg, cancel := context.WithCancel(ctx)
	cancel() // background tasks return at once
	var wg sync.WaitGroup
	authSvc := auth.New(pgPool, auth.Options{Log: log})
	d := &Deps{Cfg: cfg, Log: log, PG: pgPool, CH: chConn, Mux: http.NewServeMux(),
		Keys: authSvc, Auth: authSvc, AnalyticsSpool: as, SentrySpool: ss, CHReady: ch.NewReady(), bg: bg, wg: &wg}

	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("registering routes panicked: %v", r)
			}
		}()
		for i, m := range modules {
			if reflect.ValueOf(m).Pointer() == reflect.ValueOf(Module(migratePG)).Pointer() {
				continue // registers nothing; retries Postgres for a minute
			}
			if err := m(ctx, d); err != nil {
				t.Logf("module %d: %v (no database here)", i, err)
			}
		}
		// adminAPI stops at loading keys without Postgres: mount its routes.
		admin.New(d.Auth, admin.Options{}).Register(d.Mux)
		d.Mux.Handle("/", fallback(d))
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("background tasks did not stop")
	}

	for _, c := range []struct {
		method, path string
		code         int
		ctype        string
	}{
		{"GET", "/healthz", 200, "application/json"},
		{"GET", "/api/0/", 401, "application/json"},
		{"GET", "/issues/3f2a9c1e-7b4d-4e8a-9c0f-1a2b3c4d5e6f", 200, "text/html"},
		{"HEAD", "/issues/CLIPAPP-26", 200, "text/html"},
		{"GET", "/v1/nope", 404, "application/json"},
		{"POST", "/issues/CLIPAPP-26", 404, "application/json"},
		{"GET", "/nope", 404, "application/json"},
		{"GET", "/script.js", 200, "application/javascript"},
		{"OPTIONS", "/api/send", 204, ""},
		{"POST", "/api/send", 400, "application/json"},
	} {
		rr := httptest.NewRecorder()
		d.Mux.ServeHTTP(rr, httptest.NewRequest(c.method, c.path, nil))
		if rr.Code != c.code || !strings.HasPrefix(rr.Header().Get("Content-Type"), c.ctype) {
			t.Errorf("%s %s: %d %s, want %d %s", c.method, c.path, rr.Code, rr.Header().Get("Content-Type"), c.code, c.ctype)
		}
	}
}
