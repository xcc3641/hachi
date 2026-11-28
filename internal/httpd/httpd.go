// Package httpd is the HTTP front: middleware and response helpers on top of
// the standard library ServeMux (Go 1.22+ method patterns). No web framework.
package httpd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sync/atomic"
	"time"
)

// Handler wraps mux with the middleware every origin response goes through,
// outermost first: X-Hachi header, request id, access log, panic recover.
func Handler(mux http.Handler, log *slog.Logger) http.Handler {
	h := recoverPanic(mux, log)
	h = accessLog(h, log)
	h = requestID(h)
	return hachiHeader(h)
}

// NotFound is a JSON 404 for the catch-all "/" route.
func NotFound(w http.ResponseWriter, r *http.Request) {
	WriteError(w, http.StatusNotFound, "not_found", "no such route")
}

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes {"error":{"code":…,"message":…}}. code is a stable
// machine-readable enum; message is for humans.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	type body struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	WriteJSON(w, status, struct {
		Error body `json:"error"`
	}{body{code, message}})
}

// --- request id ---

type ctxKey struct{}

// RequestID returns the id assigned to the request, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if !validID(id) {
			var b [8]byte
			_, _ = rand.Read(b[:])
			id = hex.EncodeToString(b[:])
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, id)))
	})
}

func validID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// --- X-Hachi ---

// hachiHeader marks every origin response so clients can tell hachi from a
// Cloudflare / proxy error page.
func hachiHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Hachi", "1")
		next.ServeHTTP(w, r)
	})
}

// --- access log ---

type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach Flush / deadlines underneath.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// accessLog writes one JSON line per request. Privacy rule: it never logs the
// client address — not RemoteAddr, X-Forwarded-For, X-Real-IP or
// CF-Connecting-IP — and logs the path without the query string (query
// strings can carry keys such as sentry_key).
func accessLog(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		log.LogAttrs(r.Context(), slog.LevelInfo, "http",
			slog.String("request_id", RequestID(r.Context())),
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", rec.status),
			slog.Int64("bytes", rec.bytes),
			slog.Float64("dur_ms", float64(time.Since(start).Microseconds())/1000),
		)
	})
}

// --- panic recover ---

// PanicHook is told about every recovered handler panic except
// http.ErrAbortHandler (D20 uses it to cut connections). It runs in the
// recovering deferred call, on the panicking goroutine, after the 500 is
// written; recovered is the panic value, stack is debug.Stack().
type PanicHook func(ctx context.Context, recovered any, stack []byte)

var panicHook atomic.Pointer[PanicHook]

// SetPanicHook installs h for every Handler in the process (nil removes
// it). `hachi serve` sets it to the self-monitoring reporter.
func SetPanicHook(h PanicHook) {
	if h == nil {
		panicHook.Store(nil)
		return
	}
	panicHook.Store(&h)
}

func recoverPanic(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			stack := debug.Stack()
			log.LogAttrs(r.Context(), slog.LevelError, "panic",
				slog.String("request_id", RequestID(r.Context())),
				slog.Any("panic", v),
				slog.String("stack", string(stack)),
			)
			// If the handler already started the response this is a no-op on
			// the status line; the client sees a truncated body.
			WriteError(w, http.StatusInternalServerError, "internal", "internal error")
			if h := panicHook.Load(); h != nil {
				(*h)(r.Context(), v, stack)
			}
		}()
		next.ServeHTTP(w, r)
	})
}
