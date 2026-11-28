package legacylinks

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/httpd"
)

const known = "3f2a9c1e-7b4d-4e8a-9c0f-1a2b3c4d5e6f"

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		path string
		kind Kind
		ref  string
	}{
		{"/issues/" + known, ByUUID, known},
		{"/issues/" + strings.ToUpper(known) + "/", ByUUID, known},
		{"/issues/CLIPAPP-26", ByShortID, "CLIPAPP-26"},
		{"/projects/clipapp/issues/" + known, ByUUID, known},
		{"/organizations/x/issues/" + known + "/events/latest", ByUUID, known},
		{"/issues/" + known + "/YAK-5", ByShortID, "YAK-5"},
		{"/YAN2-7", ByShortID, "YAN2-7"},
		// API, health and unknown paths keep the JSON 404.
		{"/v1/issues/CLIPAPP-26", NotLegacy, ""},
		{"/v1/nope", NotLegacy, ""},
		{"/v1", NotLegacy, ""},
		{"/api/issues/" + known, NotLegacy, ""},
		{"/api/clipapp/envelope/", NotLegacy, ""},
		{"/healthz", NotLegacy, ""},
		{"/readyz/" + known, NotLegacy, ""},
		{"/", NotLegacy, ""},
		{"/favicon.ico", NotLegacy, ""},
		{"/issues", NotLegacy, ""},
		{"/issues/clipapp-26", NotLegacy, ""},
		{"/issues/123", NotLegacy, ""},
		{"/issues/3f2a9c1e-7b4d-4e8a-9c0f-1a2b3c4d5e6", NotLegacy, ""},
		// Prefixes are whole segments.
		{"/v1x/CLIPAPP-1", ByShortID, "CLIPAPP-1"},
		{"/apis/" + known, ByUUID, known},
	} {
		kind, ref := Classify(tc.path)
		if kind != tc.kind || ref != tc.ref {
			t.Errorf("Classify(%q) = %v %q, want %v %q", tc.path, kind, ref, tc.kind, tc.ref)
		}
	}
}

func handler(lookup Lookup) http.Handler {
	return &Handler{Lookup: lookup, Fallback: http.HandlerFunc(httpd.NotFound), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func get(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(method, path, nil))
	return rr
}

var table = func(ctx context.Context, id string) (string, error) {
	if id == known {
		return "CLIPAPP-26", nil
	}
	return "", nil
}

func TestUUIDFound(t *testing.T) {
	rr := get(t, handler(table), http.MethodGet, "/issues/"+known)
	body := rr.Body.String()
	if rr.Code != 200 || !strings.Contains(body, `href="hachi://issue/CLIPAPP-26"`) ||
		!strings.Contains(body, `content="0;url=hachi://issue/CLIPAPP-26"`) || !strings.Contains(body, "<code>CLIPAPP-26</code>") {
		t.Fatalf("%d %s", rr.Code, body)
	}
	checkHeaders(t, rr)
}

func TestUUIDUnknownAndDatabaseDown(t *testing.T) {
	down := func(ctx context.Context, id string) (string, error) { return "", errors.New("connection refused") }
	slow := func(ctx context.Context, id string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	bogus := func(ctx context.Context, id string) (string, error) { return "<b>x</b>", nil }
	unknown := "00000000-0000-4000-8000-000000000000"
	for name, lk := range map[string]Lookup{"unknown": table, "down": down, "nil": nil, "bogus": bogus} {
		rr := get(t, handler(lk), http.MethodGet, "/issues/"+unknown)
		body := rr.Body.String()
		if rr.Code != 200 || strings.Contains(body, "hachi://") || !strings.Contains(body, "请在 Hachi 控制台里搜索") || strings.Contains(body, "<b>") {
			t.Errorf("%s: %d %s", name, rr.Code, body)
		}
		checkHeaders(t, rr)
	}
	start := time.Now()
	rr := get(t, handler(slow), http.MethodGet, "/issues/"+unknown)
	if d := time.Since(start); rr.Code != 200 || d < LookupTimeout || d > LookupTimeout+time.Second {
		t.Errorf("slow lookup: %d after %s", rr.Code, d)
	}
}

func TestShortIDAndHead(t *testing.T) {
	called := false
	lk := func(ctx context.Context, id string) (string, error) { called = true; return "", nil }
	rr := get(t, handler(lk), http.MethodGet, "/issues/YAK-5")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "hachi://issue/YAK-5") || called {
		t.Fatalf("%d called=%v %s", rr.Code, called, rr.Body.String())
	}
	rr = get(t, handler(lk), http.MethodHead, "/issues/YAK-5")
	if rr.Code != 200 {
		t.Errorf("HEAD: %d", rr.Code)
	}
}

func TestNotLegacyIsJSON404(t *testing.T) {
	h := handler(table)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/nope"},
		{http.MethodGet, "/nope"},
		{http.MethodPost, "/issues/" + known},
		{http.MethodGet, "/api/issues/" + known},
	} {
		rr := get(t, h, c.method, c.path)
		if rr.Code != 404 || !strings.HasPrefix(rr.Header().Get("Content-Type"), "application/json") || !strings.Contains(rr.Body.String(), `"not_found"`) {
			t.Errorf("%s %s: %d %s %s", c.method, c.path, rr.Code, rr.Header().Get("Content-Type"), rr.Body.String())
		}
	}
}

func TestPageEscapes(t *testing.T) {
	p := Page(`A-1"><script>alert(1)</script>`)
	if strings.Contains(p, "<script>") || !strings.Contains(p, "&lt;script&gt;") || !strings.Contains(p, "&#34;&gt;") {
		t.Fatal(p)
	}
	if strings.Contains(Page(""), "<script") || strings.Contains(Page("A-1"), "<script") {
		t.Error("the page carries a script")
	}
}

func checkHeaders(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	want := map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Content-Security-Policy": CSP,
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           "no-store",
	}
	for k, v := range want {
		if got := rr.Header().Get(k); got != v {
			t.Errorf("%s: %q, want %q", k, got, v)
		}
	}
	if !strings.Contains(CSP, "default-src 'none'") || strings.Contains(CSP, "script-src") {
		t.Errorf("CSP %q", CSP)
	}
}

func TestFavicons(t *testing.T) {
	h := &Handler{Fallback: http.NotFoundHandler()}
	for path, want := range map[string]int{
		"/favicon.ico": 1201, "/favicon-32.png": 1201, "/favicon-180.png": 6093,
		"/apple-touch-icon.png": 6093, "/favicon-512.png": 26463,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Body.Len() != want {
			t.Errorf("%s: %d %s %d bytes, want 200 image/png %d", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len(), want)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/favicon.ico", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("POST /favicon.ico = %d, want the fallback 404", rec.Code)
	}
	if !strings.Contains(Page(""), `href="/favicon-32.png"`) || !strings.Contains(CSP, "img-src 'self'") {
		t.Error("page must link its favicon and the CSP must allow it")
	}
}
