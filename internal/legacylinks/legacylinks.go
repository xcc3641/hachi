// Package legacylinks answers the old crashlite issue web links once
// sentry.example.com points at hachi: a small page
// without any crash data that opens hachi://issue/<short ID> in the console.
//
// Which paths are old links: a GET (or HEAD) whose path is not under /api/,
// /v1/, /healthz or /readyz and has a segment shaped like a UUID (a
// crashlite issue id) or a short ID (CLIPAPP-26). crashlite's alerts
// linked <base>/issues/<ref>; project-scoped variants are taken too. Every
// other path gets the fallback, hachi's JSON 404.
//
// A UUID is looked up in issues.legacy_id (2 s at most); a short ID is used
// as it is. A UUID not found, the database down, or an issue the reader
// may not see all give the same page without a short ID: the page never
// tells them apart and never shows a title, a stack or a project.
package legacylinks

import (
	"context"
	"embed"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/pkg/api"
)

// LookupTimeout bounds the legacy_id lookup.
const LookupTimeout = 2 * time.Second

// Kind is what a path is.
type Kind int

const (
	NotLegacy Kind = iota // API, health, or nothing we know: the JSON 404
	ByUUID                // a crashlite issue UUID, looked up
	ByShortID             // a short ID, used as it is
)

var (
	uuidRe    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	shortIDRe = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
)

// Classify says whether path is an old issue link and gives its ref: the
// first short ID segment, else the first UUID segment (lower case).
func Classify(path string) (Kind, string) {
	if reservedPath(path) {
		return NotLegacy, ""
	}
	uuid := ""
	for _, seg := range strings.Split(path, "/") {
		switch {
		case shortIDRe.MatchString(seg):
			return ByShortID, seg
		case uuid == "" && uuidRe.MatchString(seg):
			uuid = strings.ToLower(seg)
		}
	}
	if uuid != "" {
		return ByUUID, uuid
	}
	return NotLegacy, ""
}

// reservedPath: the API and health checks keep their own answers.
func reservedPath(path string) bool {
	for _, p := range []string{"/api", "/v1"} {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return strings.HasPrefix(path, "/healthz") || strings.HasPrefix(path, "/readyz")
}

// Lookup finds the short ID of a crashlite issue UUID; "" with a nil
// error when there is none.
type Lookup func(ctx context.Context, legacyID string) (string, error)

// Handler serves old links and hands every other request to Fallback.
type Handler struct {
	Lookup   Lookup       // nil = every UUID is unknown
	Fallback http.Handler // the JSON 404
	Log      *slog.Logger // nil = slog.Default()
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind, ref := NotLegacy, ""
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if name, ok := favicons[r.URL.Path]; ok {
			writeFavicon(w, name)
			return
		}
		kind, ref = Classify(r.URL.Path)
	}
	switch kind {
	case NotLegacy:
		h.Fallback.ServeHTTP(w, r)
		return
	case ByUUID:
		ref = h.lookup(r.Context(), ref)
	}
	writePage(w, ref)
}

func (h *Handler) lookup(ctx context.Context, uuid string) string {
	if h.Lookup == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, LookupTimeout)
	defer cancel()
	short, err := h.Lookup(ctx, uuid)
	if err != nil {
		log := h.Log
		if log == nil {
			log = slog.Default()
		}
		log.Warn("legacy link lookup failed", "err", err)
		return ""
	}
	if !shortIDRe.MatchString(short) {
		return ""
	}
	return short
}

// PGLookup looks legacy ids up in issues.legacy_id.
func PGLookup(pool *pgxpool.Pool) Lookup {
	return func(ctx context.Context, legacyID string) (string, error) {
		var short string
		err := pool.QueryRow(ctx, `
SELECT p.short_prefix || '-' || i.short_number
FROM issues i JOIN projects p ON p.id = i.project_id
WHERE i.legacy_id = $1::uuid`, legacyID).Scan(&short)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return short, err
	}
}

// CSP allows the inline style and the page's own favicons, nothing else: no
// script, no forms, no framing. The deep link opens by meta refresh.
const CSP = "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

//go:embed brand/favicon-32.png brand/favicon-180.png brand/favicon-512.png
var brandFS embed.FS

// favicons maps the paths browsers ask for to the embedded PNGs
// (assets/brand/favicon). They carry no data, so they need no auth.
var favicons = map[string]string{
	"/favicon.ico":          "brand/favicon-32.png",
	"/favicon-32.png":       "brand/favicon-32.png",
	"/favicon-180.png":      "brand/favicon-180.png",
	"/apple-touch-icon.png": "brand/favicon-180.png",
	"/favicon-512.png":      "brand/favicon-512.png",
}

func writeFavicon(w http.ResponseWriter, name string) {
	b, err := brandFS.ReadFile(name)
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "image/png")
	hd.Set("Cache-Control", "public, max-age=86400")
	hd.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b)
}

func writePage(w http.ResponseWriter, short string) {
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Content-Security-Policy", CSP)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(Page(short)))
}

// Page is the HTML for a short ID, or the one without ("" = unknown).
func Page(short string) string {
	var head, body string
	if short != "" {
		link := html.EscapeString(api.IssueDeepLink(short))
		id := html.EscapeString(short)
		head = `<meta http-equiv="refresh" content="0;url=` + link + `">`
		body = `<p>正在打开 Hachi 控制台…没有反应就点下面的按钮。</p>
<p><a class="btn" href="` + link + `">在 Hachi 中打开</a></p>
<p class="muted">短 ID</p>
<p><code>` + id + `</code></p>`
	} else {
		body = `<p>请在 Hachi 控制台里搜索这个 issue。</p>`
	}
	return `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<meta name="color-scheme" content="light dark">
` + head + `
<link rel="icon" type="image/png" sizes="32x32" href="/favicon-32.png">
<link rel="icon" type="image/png" sizes="512x512" href="/favicon-512.png">
<link rel="apple-touch-icon" sizes="180x180" href="/favicon-180.png">
<title>Hachi</title>
<style>
:root{--bg:#fff;--fg:#1d1d1f;--muted:#6e6e73;--accent:#0a66ff;--code:#f2f2f5}
@media (prefers-color-scheme:dark){:root{--bg:#1c1c1e;--fg:#f5f5f7;--muted:#a1a1a6;--accent:#4c8dff;--code:#2c2c2e}}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:var(--bg);color:var(--fg);font:16px/1.5 -apple-system,BlinkMacSystemFont,"PingFang SC","Helvetica Neue",sans-serif}
main{max-width:420px;padding:32px 16px;text-align:center}
h1{font-size:20px;margin:0 0 12px}
.muted{color:var(--muted);font-size:13px;margin-bottom:4px}
.btn{display:inline-block;padding:12px 28px;border-radius:10px;background:var(--accent);color:#fff;text-decoration:none;font-weight:600}
code{display:inline-block;padding:6px 12px;border-radius:6px;background:var(--code);font:15px ui-monospace,Menlo,monospace;user-select:all}
</style>
</head>
<body>
<main>
<h1>这个 issue 已迁到 Hachi 控制台</h1>
` + body + `
</main>
</body>
</html>
`
}
