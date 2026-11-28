// Package crashapi serves the crash read / triage API (M3-5): issues
// (list, detail, status changes), crash events (read-time symbolication),
// attachments, releases and debug files. Contract: docs/wire.md §6–7.
package crashapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/pkg/api"
)

// Options configure a Handler.
type Options struct {
	DB           *pgxpool.Pool
	Auth         *auth.Service
	Symbolicator *symbolicate.Symbolicator // nil: events are served as stored
	Attachments  *attachments.Store        // nil: no attachment listing / download
	Log          *slog.Logger
	Now          func() time.Time
	// SymbolicateTimeout caps the read-time symbolication of one event
	// (default 20 s); on timeout the stored frames are served.
	SymbolicateTimeout time.Duration
}

// Handler serves the M3-5 routes.
type Handler struct {
	o Options
}

func New(o Options) *Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.SymbolicateTimeout == 0 {
		o.SymbolicateTimeout = 20 * time.Second
	}
	return &Handler{o: o}
}

// Register adds the routes (roles come from api.Routes).
func (h *Handler) Register(mux *http.ServeMux) {
	a := h.o.Auth
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodGet, api.PathIssues), h.listIssues)
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodGet, api.PathIssue), h.getIssue)
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodPatch, api.PathIssue), h.patchIssue)
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodGet, api.PathIssueEvents), h.issueEvents)
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodGet, api.PathIssueTags), h.issueTags)
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodGet, api.PathCrashEvent), h.crashEvent)
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodGet, api.PathAttachment), h.attachment)
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodGet, api.PathReleases), h.releases)
	httpd.HandleFunc(mux, a, httpd.Route(http.MethodGet, api.PathDebugFiles), h.debugFiles)
}

// scope returns the project ids a request may read: the one named by ref
// (403 when outside the token), else the token's (nil = all projects).
func (h *Handler) scope(ctx context.Context, ref string) ([]int64, error) {
	if ref != "" {
		id, _, err := h.project(ctx, ref)
		if err != nil {
			return nil, err
		}
		return []int64{id}, nil
	}
	p, ok := httpd.PrincipalFrom(ctx)
	if !ok {
		return nil, api.Errorf(api.CodeUnauthorized, "no credentials")
	}
	if p.AllProjects() {
		return nil, nil
	}
	return p.ProjectIDs, nil
}

// project resolves a required project ref and checks the token's scope.
func (h *Handler) project(ctx context.Context, ref string) (int64, auth.ProjectRef, error) {
	if ref == "" {
		return 0, auth.ProjectRef{}, api.Errorf(api.CodeInvalidRequest, "project is required")
	}
	p, err := h.o.Auth.ResolveProject(ctx, ref)
	if err != nil {
		return 0, p, err
	}
	if err := httpd.RequireProject(ctx, p.ID); err != nil {
		return 0, p, err
	}
	return p.ID, p, nil
}

// canSee reports whether the request's token covers the project; objects
// of other projects answer 404 so their existence does not leak.
func canSee(ctx context.Context, projectID int64) bool {
	p, ok := httpd.PrincipalFrom(ctx)
	return ok && p.CanProject(projectID)
}

func notFound(what string) error { return api.Errorf(api.CodeNotFound, "%s not found", what) }

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		return
	}
	var ce *pgconn.ConnectError
	if errors.As(err, &ce) || pgconn.Timeout(err) {
		err = &api.Error{Code: api.CodeUnavailable, Message: "postgres unavailable", Status: api.CodeUnavailable.Status()}
	}
	httpd.WriteAPIError(w, r, err)
}

func decodeQuery(r *http.Request, v any) error { return api.DecodeQuery(r.URL.Query(), v) }

func msOf(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixMilli()
}
