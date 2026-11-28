package sentrycli

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type route struct {
	pattern string
	h       http.HandlerFunc
}

// extraRoutes are the /api/0/ endpoints beyond wire.md §9's eight: probes
// and reads sentry-cli makes, CI calls hachi accepts but ignores, and the
// logged 404 catch-alls. All sit behind the same upload-token guard.
//
// The catch-alls cannot be one "/api/0/" pattern: it would conflict with
// "POST /api/{project}/envelope/" (both match POST /api/0/envelope/) and
// ServeMux panics. Every sentry-cli endpoint lives under organizations/ or
// projects/; anything else under /api/0/ falls to the global JSON 404.
func extraRoutes(h *Handler) []route {
	return []route{
		{"GET /api/0/organizations/{org}/{$}", h.handleOrg},
		{"GET /api/0/organizations/{org}/projects/{$}", h.handleOrgProjects},
		{"GET /api/0/projects/{org}/{project}/{$}", h.handleProjectInfo},

		{"POST /api/0/projects/{org}/{project}/files/difassemble/{$}", h.handleAssemble}, // old spelling
		{"POST /api/0/projects/{org}/{project}/files/dsyms/{$}", h.handleLegacyDsyms},
		{"POST /api/0/projects/{org}/{project}/files/proguard-artifact-releases/{$}", h.ignoreProject(http.StatusCreated, map[string]any{})},

		{"GET /api/0/organizations/{org}/releases/{$}", h.handleOrgReleaseList},
		{"GET /api/0/projects/{org}/{project}/releases/{$}", h.handleProjectReleaseList},
		{"GET /api/0/organizations/{org}/releases/{version}/{$}", h.handleOrgReleaseGet},
		{"PUT /api/0/organizations/{org}/releases/{version}/{$}", h.handleOrgReleaseUpdate},
		{"GET /api/0/projects/{org}/{project}/releases/{version}/{$}", h.handleProjectReleaseGet},

		// Accepted and ignored.
		{"POST /api/0/organizations/{org}/releases/{version}/deploys/{$}", h.handleDeployNew},
		{"GET /api/0/organizations/{org}/releases/{version}/deploys/{$}", h.ignore(http.StatusOK, []any{})},
		{"GET /api/0/organizations/{org}/repos/{$}", h.ignore(http.StatusOK, []any{})},
		{"GET /api/0/organizations/{org}/releases/{version}/commits/{$}", h.ignore(http.StatusOK, []any{})},
		{"GET /api/0/organizations/{org}/releases/{version}/previous-with-commits/{$}", h.ignore(http.StatusOK, map[string]any{})},

		{"/api/0/{$}", h.handleUnhandled},
		{"/api/0/organizations/", h.handleUnhandled},
		{"/api/0/projects/", h.handleUnhandled},
	}
}

// --- probes ---

func (h *Handler) handleOrg(w http.ResponseWriter, r *http.Request) {
	org := r.PathValue("org")
	writeJSON(w, http.StatusOK, map[string]any{
		"id": "1", "slug": org, "name": org,
		"links":    map[string]any{"organizationUrl": h.baseURL(r), "regionUrl": h.baseURL(r)},
		"features": []string{},
	})
}

func projectJSON(slug, id, org string) map[string]any {
	return map[string]any{
		"id": id, "slug": slug, "name": slug,
		"organization": map[string]any{"id": "1", "slug": org, "name": org},
	}
}

func (h *Handler) handleOrgProjects(w http.ResponseWriter, r *http.Request) {
	ps, ok := h.orgProjects(w, r, nil)
	if !ok {
		return
	}
	out := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		out = append(out, projectJSON(p.Slug, strconv.FormatInt(p.ID, 10), r.PathValue("org")))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleProjectInfo(w http.ResponseWriter, r *http.Request) {
	p, ok := h.project(w, r, r.PathValue("project"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, projectJSON(p.Slug, strconv.FormatInt(p.ID, 10), r.PathValue("org")))
}

// --- accepted but ignored ---

func (h *Handler) ignore(status int, body any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeJSON(w, status, body) }
}

// ignoreProject still checks {project} and the token's scope.
func (h *Handler) ignoreProject(status int, body any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := h.project(w, r, r.PathValue("project")); ok {
			writeJSON(w, status, body)
		}
	}
}

// POST …/releases/{version}/deploys/ — `releases deploys new`; nothing is
// stored, the body is echoed back in Sentry's Deploy shape.
func (h *Handler) handleDeployNew(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Environment  string  `json:"environment"`
		Name         *string `json:"name"`
		URL          *string `json:"url"`
		DateStarted  *string `json:"dateStarted"`
		DateFinished *string `json:"dateFinished"`
	}
	if err := decodeJSON(r, &b); err != nil {
		writeDetail(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if b.Environment == "" {
		writeDetail(w, http.StatusBadRequest, "environment is required")
		return
	}
	now := ts(time.Now())
	if b.DateFinished == nil {
		b.DateFinished = &now
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": "1", "environment": b.Environment, "name": b.Name, "url": b.URL,
		"dateStarted": b.DateStarted, "dateFinished": b.DateFinished,
	})
}

// --- unknown endpoints ---

const maxUnhandledKeys = 200

type unhandledCounter struct {
	mu     sync.Mutex
	counts map[string]int64
}

func (c *unhandledCounter) add(key string) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.counts[key]; !ok && len(c.counts) >= maxUnhandledKeys {
		key = "other"
	}
	c.counts[key]++
	return c.counts[key]
}

func (c *unhandledCounter) snapshot() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int64, len(c.counts))
	for k, v := range c.counts {
		out[k] = v
	}
	return out
}

// handleUnhandled answers an authenticated request for an endpoint hachi
// does not implement: Sentry's 404, one warn log line and a counter keyed by
// method + path pattern (ids and slugs replaced, query never included), so a
// CI calling something new shows up in the logs.
func (h *Handler) handleUnhandled(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + pathPattern(r.URL.Path)
	n := h.unhandled.add(key)
	h.o.Log.LogAttrs(r.Context(), slog.LevelWarn, "sentrycli: unhandled endpoint",
		slog.String("endpoint", key), slog.Int64("count", n),
		slog.String("user_agent", clip(r.UserAgent(), 64)))
	writeDetail(w, http.StatusNotFound, "The requested resource does not exist")
}

// pathPattern turns /api/0/projects/crashlite/clipapp/releases/x%2B1/files/
// into /api/0/projects/{org}/{project}/releases/{version}/files/.
func pathPattern(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i := range segs {
		switch {
		case i < 2: // "api", "0"
		case i == 3 && (segs[2] == "organizations" || segs[2] == "projects"):
			segs[i] = "{org}"
		case i == 4 && segs[2] == "projects":
			segs[i] = "{project}"
		case i > 2 && segs[i-1] == "releases":
			segs[i] = "{version}"
		case !literal(segs[i]):
			segs[i] = "{id}"
		}
	}
	return "/" + strings.Join(segs, "/") + "/"
}

func literal(s string) bool {
	if s == "" || len(s) > 40 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
