package httpd

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTestHandler(buf *bytes.Buffer) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) { WriteJSON(w, 200, map[string]bool{"ok": true}) })
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	mux.HandleFunc("/", NotFound)
	return Handler(mux, slog.New(slog.NewJSONHandler(buf, nil)))
}

func TestMiddleware(t *testing.T) {
	var logs bytes.Buffer
	h := newTestHandler(&logs)

	cases := []struct {
		path   string
		status int
		code   string
	}{
		{"/ok", 200, ""},
		{"/boom", 500, "internal"},
		{"/nope", 404, "not_found"},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", c.path+"?sentry_key=secretkey", nil)
		req.RemoteAddr = "203.0.113.7:5555"
		req.Header.Set("X-Forwarded-For", "198.51.100.9")
		req.Header.Set("CF-Connecting-IP", "192.0.2.44")
		req.Header.Set("X-Real-IP", "192.0.2.45")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)

		if rr.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.path, rr.Code, c.status)
		}
		if rr.Header().Get("X-Hachi") != "1" {
			t.Errorf("%s: missing X-Hachi", c.path)
		}
		if rr.Header().Get("X-Request-Id") == "" {
			t.Errorf("%s: missing X-Request-Id", c.path)
		}
		if c.code != "" {
			var body struct {
				Error struct{ Code, Message string }
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body.Error.Code != c.code {
				t.Errorf("%s: error body %q (err %v), want code %q", c.path, rr.Body, err, c.code)
			}
		}
	}

	out := logs.String()
	for _, leak := range []string{"203.0.113.7", "198.51.100.9", "192.0.2.44", "192.0.2.45", "secretkey", "remote", "forwarded"} {
		if strings.Contains(strings.ToLower(out), leak) {
			t.Errorf("access log leaks %q:\n%s", leak, out)
		}
	}
	if n := strings.Count(out, `"msg":"http"`); n != len(cases) {
		t.Errorf("want %d access log lines, got %d:\n%s", len(cases), n, out)
	}
}

// TestPanicHook: a handler panic reaches the hook (value, stack, request id
// in ctx) after the 500; http.ErrAbortHandler never does and still aborts.
func TestPanicHook(t *testing.T) {
	type call struct {
		v     any
		stack string
		reqID string
	}
	var calls []call
	SetPanicHook(func(ctx context.Context, v any, stack []byte) {
		calls = append(calls, call{v, string(stack), RequestID(ctx)})
	})
	t.Cleanup(func() { SetPanicHook(nil) })

	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	mux.HandleFunc("GET /abort", func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) })
	h := Handler(mux, slog.New(slog.DiscardHandler))

	req := httptest.NewRequest("GET", "/boom", nil)
	req.Header.Set("X-Request-Id", "req-1")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != 500 || len(calls) != 1 || calls[0].v != "boom" || calls[0].reqID != "req-1" ||
		!strings.Contains(calls[0].stack, "httpd_test.go") {
		t.Fatalf("boom: status %d calls %+v", rr.Code, calls)
	}

	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Errorf("abort: recovered %v, want http.ErrAbortHandler re-panicked", v)
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/abort", nil))
	}()
	if len(calls) != 1 {
		t.Errorf("ErrAbortHandler reached the hook: %+v", calls)
	}
}

func TestRequestIDPassthrough(t *testing.T) {
	var logs bytes.Buffer
	h := newTestHandler(&logs)
	for in, keep := range map[string]bool{"abc-123_X": true, "bad id!": false, strings.Repeat("a", 65): false} {
		req := httptest.NewRequest("GET", "/ok", nil)
		req.Header.Set("X-Request-Id", in)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if got := rr.Header().Get("X-Request-Id"); (got == in) != keep {
			t.Errorf("X-Request-Id %q -> %q, keep=%v", in, got, keep)
		}
	}
}
