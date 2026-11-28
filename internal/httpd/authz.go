package httpd

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/pkg/api"
)

// Authenticator is what the auth middleware needs; *auth.Service has it.
type Authenticator interface {
	Authenticate(ctx context.Context, raw string) (auth.Principal, error)
	// AuthBlocked / AuthFailed: per-source limit on failed authentications.
	AuthBlocked(r *http.Request) (retryAfter time.Duration, blocked bool)
	AuthFailed(r *http.Request)
}

// Option tunes one route registered with Handle.
type Option func(*routeConfig)

type routeConfig struct {
	bodyLimit int64
}

// DefaultBodyLimit caps a /v1 JSON request body, compressed and decompressed.
const DefaultBodyLimit int64 = 1 << 20

// BodyLimit sets the request body cap ReadJSON enforces on this route.
func BodyLimit(n int64) Option { return func(c *routeConfig) { c.bodyLimit = n } }

// Handle registers h for route on mux and wraps it with the route's
// credential check, so no /v1 handler can forget authorization:
//
//   - AuthToken: Bearer device / CLI token, role ≥ route.MinRole, else 401 /
//     403; the Principal is in the request context (PrincipalFrom).
//   - AuthUpload: Bearer upload token only (RequireUpload).
//   - AuthNone, AuthIngestKey, AuthDSN, AuthPairCode: the handler checks its
//     own credential.
//
// Token and pair-code routes also get gzip responses (Accept-Encoding) and
// ReadJSON's body cap. route must be an entry of api.Routes, unchanged;
// anything else panics at startup.
func Handle(mux *http.ServeMux, a Authenticator, route api.Route, h http.Handler, opts ...Option) {
	want, ok := api.LookupRoute(route.Method, route.Path)
	if !ok || want != route {
		panic("httpd.Handle: not an api.Routes entry: " + route.Pattern())
	}
	cfg := routeConfig{bodyLimit: DefaultBodyLimit}
	for _, o := range opts {
		o(&cfg)
	}
	switch route.Auth {
	case api.AuthToken:
		h = requireToken(a, route, h)
	case api.AuthUpload:
		h = RequireUpload(a)(h)
	}
	if route.Auth == api.AuthToken || route.Auth == api.AuthPairCode {
		h = Gzip(h)
	}
	limit := cfg.bodyLimit
	inner := h
	h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), bodyLimitKey{}, limit)))
	})
	mux.Handle(route.Pattern(), h)
}

// HandleFunc is Handle for a function.
func HandleFunc(mux *http.ServeMux, a Authenticator, route api.Route, f http.HandlerFunc, opts ...Option) {
	Handle(mux, a, route, f, opts...)
}

// Route returns the api.Routes entry for method + path pattern; it panics
// when there is none (a typo caught at startup).
func Route(method, path string) api.Route {
	r, ok := api.LookupRoute(method, path)
	if !ok {
		panic("httpd.Route: not in api.Routes: " + method + " " + path)
	}
	return r
}

func requireToken(a Authenticator, route api.Route, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := authenticate(a, w, r)
		if !ok {
			return
		}
		if p.Kind == api.TokenUpload {
			WriteError(w, http.StatusForbidden, string(api.CodeForbidden), "upload tokens can only access /api/0/")
			return
		}
		if !p.Can(route.MinRole) {
			WriteError(w, http.StatusForbidden, string(api.CodeForbidden),
				"role "+string(p.Role)+" cannot "+route.Method+" "+route.Path)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
	})
}

// RequireUpload admits only upload tokens (hk_up_… / tindra_…); device and
// CLI tokens get 403. For the sentry-cli endpoints under /api/0/ (M3-2). The
// handler must still check the token's project (RequireProject).
func RequireUpload(a Authenticator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := authenticate(a, w, r)
			if !ok {
				return
			}
			if p.Kind != api.TokenUpload {
				WriteError(w, http.StatusForbidden, string(api.CodeForbidden), "only upload tokens can access /api/0/")
				return
			}
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
		})
	}
}

func authenticate(a Authenticator, w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	if retry, blocked := a.AuthBlocked(r); blocked {
		WriteRateLimited(w, retry)
		return auth.Principal{}, false
	}
	raw, ok := bearer(r)
	if !ok {
		WriteError(w, http.StatusUnauthorized, string(api.CodeUnauthorized), "missing bearer token")
		return auth.Principal{}, false
	}
	p, err := a.Authenticate(r.Context(), raw)
	switch {
	case errors.Is(err, auth.ErrUnavailable):
		w.Header().Set("Retry-After", "5")
		WriteError(w, http.StatusServiceUnavailable, string(api.CodeUnavailable), "auth database unavailable")
		return auth.Principal{}, false
	case err != nil:
		a.AuthFailed(r)
		WriteError(w, http.StatusUnauthorized, string(api.CodeUnauthorized), "token is unknown, revoked or expired")
		return auth.Principal{}, false
	}
	return p, true
}

func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok = strings.TrimSpace(tok)
	return tok, tok != ""
}

// WriteRateLimited writes 429 rate_limited with Retry-After in whole seconds.
func WriteRateLimited(w http.ResponseWriter, retry time.Duration) {
	secs := int(math.Ceil(retry.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	WriteError(w, http.StatusTooManyRequests, string(api.CodeRateLimited), "too many requests, retry later")
}

// --- principal in context ---

type principalKey struct{}

// WithPrincipal puts p in ctx (the middleware does this; tests may too).
func WithPrincipal(ctx context.Context, p auth.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the authenticated principal of the request.
func PrincipalFrom(ctx context.Context) (auth.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(auth.Principal)
	return p, ok
}

// RequireProject returns nil when the request's principal may access the
// project, else a 403 forbidden *api.Error (401 when there is no principal).
// Every handler that takes a project (query `project`, path, JSON body)
// resolves it to an id and calls this before touching data.
func RequireProject(ctx context.Context, projectID int64) error {
	p, ok := PrincipalFrom(ctx)
	if !ok {
		return api.Errorf(api.CodeUnauthorized, "no credentials")
	}
	if !p.CanProject(projectID) {
		return api.Errorf(api.CodeForbidden, "this token cannot access project %d", projectID)
	}
	return nil
}

// WriteAPIError writes err as the hachi error body: an *api.Error with its
// own code and status; anything else is logged and becomes 500 internal.
func WriteAPIError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *api.Error
	if errors.As(err, &ae) {
		status := ae.Status
		if status == 0 {
			status = ae.Code.Status()
		}
		if ae.Code == api.CodeUnavailable {
			w.Header().Set("Retry-After", "5")
		}
		WriteError(w, status, string(ae.Code), ae.Message)
		return
	}
	slog.Default().LogAttrs(r.Context(), slog.LevelError, "handler error",
		slog.String("request_id", RequestID(r.Context())),
		slog.String("path", r.URL.Path),
		slog.String("err", err.Error()))
	WriteError(w, http.StatusInternalServerError, string(api.CodeInternal), "internal error")
}
