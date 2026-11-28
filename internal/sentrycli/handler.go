// Ported from crashlite internal/api/sentrycli.go @7ce0ebf (author: Hugo).

// Package sentrycli serves the slice of the Sentry API v0 that sentry-cli,
// sentry_dart_plugin and the Sentry Gradle plugin call: the auth probe,
// chunk upload + difs/assemble (debug files, ProGuard mappings, Dart symbol
// maps), releases and the CI calls hachi accepts but ignores (requirements
// C2, wire.md §9). Only upload tokens get in
// (httpd.RequireUpload); every error body is Sentry's {"detail": "..."} so
// sentry-cli prints something readable.
package sentrycli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/pkg/api"
)

// Limits advertised by GET chunk-upload/ and enforced by the handlers.
const (
	ChunkSize        = 8 << 20  // bytes per chunk (raw, before gzip)
	ChunksPerRequest = 64       // parts per multipart request
	MaxRequestSize   = 32 << 20 // multipart body
	MaxFileSize      = 2 << 30  // one assembled file
	Concurrency      = 4        // parallel chunk-upload requests per client

	DefaultChunkTTL  = 24 * time.Hour // staged chunk not referenced this long → pruned
	DefaultMaxStaged = 4 << 30        // all staged chunks together
	pruneEvery       = time.Hour
)

// DB is the slice of *pgxpool.Pool the handler uses (releases, checksums).
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Projects resolves the {project} path segment (slug or numeric id).
type Projects interface {
	ResolveProject(ctx context.Context, ref string) (auth.ProjectRef, error)
}

// Options configures New. Auth, Projects, Store, DB and DataDir are required.
type Options struct {
	Auth     httpd.Authenticator
	Projects Projects
	Store    *debugfiles.Store
	DB       DB
	DataDir  string // chunks are staged in <DataDir>/chunks/
	// PublicHost (HACHI_PUBLIC_HOST) is used in the chunk upload URL only
	// when a proxy forwarded the request with a loopback Host (a tunnel that
	// rewrites Host); otherwise the request's own Host is used.
	PublicHost string
	Log        *slog.Logger
	ChunkTTL   time.Duration // 0 = DefaultChunkTTL
	MaxStaged  int64         // 0 = DefaultMaxStaged
	// Filter decides which debug files are accepted but not stored
	// nil = debugfiles.FilterFromEnv.
	Filter *debugfiles.Filter
}

// Handler serves /api/0/…. Create with New, mount with Register, run the
// chunk pruner with Run.
type Handler struct {
	o         Options
	filter    debugfiles.Filter
	chunks    *chunkStore
	finished  *finishedFiles
	unhandled unhandledCounter
	now       func() time.Time
}

// New returns a handler; it creates <DataDir>/chunks/ lazily.
func New(o Options) *Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.ChunkTTL <= 0 {
		o.ChunkTTL = DefaultChunkTTL
	}
	if o.MaxStaged <= 0 {
		o.MaxStaged = DefaultMaxStaged
	}
	filter := debugfiles.FilterFromEnv(os.LookupEnv)
	if o.Filter != nil {
		filter = *o.Filter
	}
	return &Handler{
		o:         o,
		filter:    filter,
		chunks:    newChunkStore(filepath.Join(o.DataDir, "chunks"), o.ChunkTTL, o.MaxStaged, o.Log),
		finished:  newFinishedFiles(o.ChunkTTL),
		unhandled: unhandledCounter{counts: map[string]int64{}},
		now:       time.Now,
	}
}

// Register mounts every route. The eight wire.md §9 routes come from
// api.Routes; the rest (probes, release reads, accepted-but-ignored CI calls
// and the logged 404 catch-alls) are registered directly with the same
// upload-token check.
func (h *Handler) Register(mux *http.ServeMux) {
	reg := func(method, path string, f http.HandlerFunc) {
		if _, ok := api.LookupRoute(method, path); !ok {
			panic("sentrycli: not in api.Routes: " + method + " " + path)
		}
		mux.Handle(method+" "+path, h.guard(f))
	}
	reg(http.MethodGet, api.PathSentryRoot, h.handleInfo)
	reg(http.MethodGet, api.PathSentryChunkUpload, h.handleChunkOptions)
	reg(http.MethodPost, api.PathSentryChunkUpload, h.handleChunkUpload)
	reg(http.MethodPost, api.PathSentryDifAssemble, h.handleAssemble)
	reg(http.MethodPost, api.PathSentryOrgReleases, h.handleOrgReleaseNew)
	reg(http.MethodPost, api.PathSentryReleases, h.handleProjectReleaseNew)
	reg(http.MethodPut, api.PathSentryRelease, h.handleProjectReleaseUpdate)

	for _, r := range extraRoutes(h) {
		mux.Handle(r.pattern, h.guard(r.h))
	}
}

// Run prunes stale chunks at start and every hour until ctx ends.
func (h *Handler) Run(ctx context.Context) error {
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		h.chunks.prune()
		h.finished.prune()
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Unhandled returns how often each unknown "METHOD /api/0/pattern" was hit
// since start (also logged once per hit).
func (h *Handler) Unhandled() map[string]int64 { return h.unhandled.snapshot() }

// --- auth ---

// guard runs httpd.RequireUpload and rewrites its hachi-style error body
// ({"error":{…}}) into Sentry's {"detail": "..."}, keeping status and headers
// (Retry-After), so sentry-cli shows the reason.
func (h *Handler) guard(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &captureWriter{ResponseWriter: w}
		passed := false
		httpd.RequireUpload(h.o.Auth)(http.HandlerFunc(func(_ http.ResponseWriter, r2 *http.Request) {
			passed = true
			next.ServeHTTP(w, r2)
		})).ServeHTTP(cw, r)
		if !passed {
			cw.flushAsSentry()
		}
	})
}

// captureWriter buffers what the auth middleware writes when it rejects.
type captureWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (c *captureWriter) WriteHeader(code int)        { c.status = code }
func (c *captureWriter) Write(b []byte) (int, error) { return c.buf.Write(b) }

func (c *captureWriter) flushAsSentry() {
	status := c.status
	if status == 0 {
		status = http.StatusUnauthorized
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	detail := http.StatusText(status)
	if json.Unmarshal(c.buf.Bytes(), &body) == nil && body.Error.Message != "" {
		detail = body.Error.Message
	}
	writeDetail(c.ResponseWriter, status, detail)
}

// principal returns the upload token's identity (always set behind guard).
func principal(r *http.Request) auth.Principal {
	p, _ := httpd.PrincipalFrom(r.Context())
	return p
}

// project resolves {project} and checks the token may use it. On failure it
// has written 404 / 403 and returns false.
func (h *Handler) project(w http.ResponseWriter, r *http.Request, ref string) (auth.ProjectRef, bool) {
	return h.resolve(w, r, ref, http.StatusNotFound, "The requested resource does not exist")
}

// bodyProject is project for a slug named in a request body (org-level
// releases): unknown is 400, as in Sentry, not 404 (which sentry-cli reports
// as "organization not found").
func (h *Handler) bodyProject(w http.ResponseWriter, r *http.Request, ref string) (auth.ProjectRef, bool) {
	return h.resolve(w, r, ref, http.StatusBadRequest, "Invalid project slug: "+clip(ref, 64))
}

func (h *Handler) resolve(w http.ResponseWriter, r *http.Request, ref string, missingStatus int, missing string) (auth.ProjectRef, bool) {
	p, err := h.o.Projects.ResolveProject(r.Context(), ref)
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) && ae.Code == api.CodeNotFound {
			writeDetail(w, missingStatus, missing)
			return auth.ProjectRef{}, false
		}
		h.internal(w, r, "resolve project", err)
		return auth.ProjectRef{}, false
	}
	if !principal(r).CanProject(p.ID) {
		writeDetail(w, http.StatusForbidden, "You do not have permission to perform this action.")
		return auth.ProjectRef{}, false
	}
	return p, true
}

// --- responses ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// decodeJSON reads a small JSON body; an empty body leaves v as is.
func decodeJSON(r *http.Request, v any) error {
	err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// writeDetail is Sentry's error body.
func writeDetail(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

func (h *Handler) internal(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.o.Log.LogAttrs(r.Context(), slog.LevelError, "sentrycli: "+what,
		slog.String("request_id", httpd.RequestID(r.Context())),
		slog.String("path", r.URL.Path), slog.String("err", err.Error()))
	writeDetail(w, http.StatusInternalServerError, "Internal Error")
}

// --- GET /api/0/ ---

func (h *Handler) handleInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version": "0",
		"auth": map[string]any{
			"scopes": []string{"project:releases", "project:write", "project:read", "org:read"},
		},
		"user": nil,
	})
}
