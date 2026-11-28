package app

import (
	"context"
	"os"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentrycli"
)

// sentryCLI serves the sentry-cli upload API under /api/0/ (M3-2) and prunes
// its staged chunks. It shares the crash pipeline's debug file store when
// that module set one, else opens its own (same directory, same table).
func sentryCLI(ctx context.Context, d *Deps) error {
	store := d.DebugFiles
	if store == nil {
		store = debugfiles.New(d.Cfg.DataDir, d.PG)
	}
	h := sentrycli.New(sentrycli.Options{
		Auth: d.Auth, Projects: d.Auth, Store: store, DB: d.PG,
		DataDir: d.Cfg.DataDir, PublicHost: os.Getenv("HACHI_PUBLIC_HOST"), Log: d.Log,
	})
	h.Register(d.Mux)
	d.Go("sentrycli-chunk-prune", h.Run)
	return nil
}
