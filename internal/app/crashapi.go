package app

import (
	"context"

	"github.com/xcc3641/hachi/internal/crashapi"
)

// crashAPI serves the crash read / triage API (M3-5): /v1/issues…,
// /v1/events/{event_id}, /v1/attachments/{id}, /v1/releases,
// /v1/debug-files. It reuses the crash pipeline's symbolicator (read-time
// symbolication) and attachment store, so it runs after crashPipeline.
func crashAPI(ctx context.Context, d *Deps) error {
	crashapi.New(crashapi.Options{
		DB: d.PG, Auth: d.Auth, Symbolicator: d.Symbolicator, Attachments: d.Attachments, Log: d.Log,
	}).Register(d.Mux)
	return nil
}
