package httpd

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/pkg/api"
)

type fakeAuth struct {
	tokens  map[string]auth.Principal
	blocked bool
	fails   int
}

func (f *fakeAuth) Authenticate(_ context.Context, raw string) (auth.Principal, error) {
	if p, ok := f.tokens[raw]; ok {
		return p, nil
	}
	return auth.Principal{}, auth.ErrUnauthorized
}

func (f *fakeAuth) AuthBlocked(*http.Request) (time.Duration, bool) { return 1500 * time.Millisecond, f.blocked }
func (f *fakeAuth) AuthFailed(*http.Request)                        { f.fails++ }

func newFake() *fakeAuth {
	return &fakeAuth{tokens: map[string]auth.Principal{
		"viewer": {TokenID: 1, Kind: api.TokenDevice, Role: api.RoleViewer, Name: "v"},
		"member": {TokenID: 2, Kind: api.TokenCLI, Role: api.RoleMember, Name: "m"},
		"admin":  {TokenID: 3, Kind: api.TokenDevice, Role: api.RoleAdmin, Name: "a"},
		"upload": {TokenID: 4, Kind: api.TokenUpload, ProjectIDs: []int64{1}, Name: "ci"},
		"scoped": {TokenID: 5, Kind: api.TokenCLI, Role: api.RoleAdmin, ProjectIDs: []int64{1}, Name: "s"},
	}}
}

// allRoutes registers every route of api.Routes through Handle with a
// handler that answers 200 and echoes the principal's token id.
func allRoutes(a Authenticator) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range api.Routes {
		HandleFunc(mux, a, rt, func(w http.ResponseWriter, r *http.Request) {
			p, _ := PrincipalFrom(r.Context())
			WriteJSON(w, http.StatusOK, map[string]int64{"token_id": p.TokenID})
		})
	}
	mux.HandleFunc("/", NotFound)
	return Handler(mux, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func urlOf(rt api.Route) string { return api.Expand(rt.Path, "1", "2", "3") }

func call(h http.Handler, rt api.Route, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(rt.Method, urlOf(rt), nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func errCode(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	var body api.ErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body.Error == nil {
		t.Fatalf("not an error body: %s", rr.Body.String())
	}
	return string(body.Error.Code)
}

func TestEveryRoleRouteNeedsAToken(t *testing.T) {
	f := newFake()
	h := allRoutes(f)
	n := 0
	for _, rt := range api.Routes {
		if rt.MinRole == "" {
			continue
		}
		n++
		for _, tok := range []string{"", "nonsense"} {
			rr := call(h, rt, tok)
			if rr.Code != http.StatusUnauthorized || errCode(t, rr) != "unauthorized" {
				t.Errorf("%s token=%q: %d %s", rt.Pattern(), tok, rr.Code, rr.Body.String())
			}
			if rr.Header().Get("X-Hachi") != "1" {
				t.Errorf("%s: no X-Hachi", rt.Pattern())
			}
		}
	}
	if n < 30 {
		t.Fatalf("only %d role routes", n)
	}
	if f.fails != n { // the bad token counts as a failure, the missing one does not
		t.Fatalf("AuthFailed called %d times, want %d", f.fails, n)
	}
}

func TestRoleMatrix(t *testing.T) {
	h := allRoutes(newFake())
	for _, rt := range api.Routes {
		if rt.Auth != api.AuthToken {
			continue
		}
		for _, role := range []api.Role{api.RoleViewer, api.RoleMember, api.RoleAdmin} {
			want := http.StatusForbidden
			if role.Allows(rt.MinRole) {
				want = http.StatusOK
			}
			rr := call(h, rt, string(role))
			if rr.Code != want {
				t.Errorf("%s as %s: %d, want %d (%s)", rt.Pattern(), role, rr.Code, want, rr.Body.String())
			}
			if want == http.StatusForbidden && errCode(t, rr) != "forbidden" {
				t.Errorf("%s as %s: code %s", rt.Pattern(), role, errCode(t, rr))
			}
		}
	}
}

func TestUploadTokensOnlyOnAPI0(t *testing.T) {
	h := allRoutes(newFake())
	for _, rt := range api.Routes {
		switch rt.Auth {
		case api.AuthToken:
			if rr := call(h, rt, "upload"); rr.Code != http.StatusForbidden {
				t.Errorf("upload token on %s: %d", rt.Pattern(), rr.Code)
			}
		case api.AuthUpload:
			if !strings.HasPrefix(rt.Path, "/api/0/") {
				t.Fatalf("upload route outside /api/0/: %s", rt.Path)
			}
			if rr := call(h, rt, "upload"); rr.Code != http.StatusOK {
				t.Errorf("upload token on %s: %d", rt.Pattern(), rr.Code)
			}
			for _, tok := range []string{"admin", "member"} {
				if rr := call(h, rt, tok); rr.Code != http.StatusForbidden {
					t.Errorf("%s token on %s: %d", tok, rt.Pattern(), rr.Code)
				}
			}
			if rr := call(h, rt, ""); rr.Code != http.StatusUnauthorized {
				t.Errorf("no token on %s: %d", rt.Pattern(), rr.Code)
			}
		}
	}
}

func TestBlockedSourceGets429(t *testing.T) {
	f := newFake()
	f.blocked = true
	rr := call(allRoutes(f), Route(http.MethodGet, api.PathMe), "admin")
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") != "2" || errCode(t, rr) != "rate_limited" {
		t.Fatalf("%d retry=%q %s", rr.Code, rr.Header().Get("Retry-After"), rr.Body.String())
	}
}

func TestRequireProject(t *testing.T) {
	f := newFake()
	scoped := WithPrincipal(context.Background(), f.tokens["scoped"])
	if err := RequireProject(scoped, 1); err != nil {
		t.Fatal(err)
	}
	var ae *api.Error
	if err := RequireProject(scoped, 2); err == nil || !asAPI(err, &ae) || ae.Code != api.CodeForbidden {
		t.Fatalf("out of scope: %v", err)
	}
	if err := RequireProject(WithPrincipal(context.Background(), f.tokens["admin"]), 2); err != nil {
		t.Fatalf("unscoped: %v", err)
	}
	if err := RequireProject(context.Background(), 1); err == nil || !asAPI(err, &ae) || ae.Code != api.CodeUnauthorized {
		t.Fatalf("no principal: %v", err)
	}
}

func asAPI(err error, out **api.Error) bool {
	e, ok := err.(*api.Error)
	*out = e
	return ok
}

func TestHandleRejectsRoutesNotInTable(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic for a tampered route")
		}
	}()
	Handle(http.NewServeMux(), newFake(), api.Route{Method: "POST", Path: api.PathProjects, Auth: api.AuthToken, MinRole: api.RoleViewer},
		http.NotFoundHandler())
}

// --- bodies ---

func jsonRoute(t *testing.T, limit int64) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	var opts []Option
	if limit > 0 {
		opts = append(opts, BodyLimit(limit))
	}
	HandleFunc(mux, newFake(), Route(http.MethodPost, api.PathProjects), func(w http.ResponseWriter, r *http.Request) {
		var v api.ProjectCreate
		if !ReadJSON(w, r, &v) {
			return
		}
		WriteJSON(w, http.StatusCreated, v)
	}, opts...)
	return mux
}

func post(h http.Handler, body []byte, gz, acceptGzip bool) *httptest.ResponseRecorder {
	if gz {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		zw.Write(body)
		zw.Close()
		body = b.Bytes()
	}
	req := httptest.NewRequest(http.MethodPost, api.PathProjects, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer admin")
	if gz {
		req.Header.Set("Content-Encoding", "gzip")
	}
	if acceptGzip {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestReadJSON(t *testing.T) {
	h := jsonRoute(t, 0)
	body := []byte(`{"slug":"notepad","short_prefix":"NOTEPAD","unknown_field":1}`)
	for _, gz := range []bool{false, true} {
		rr := post(h, body, gz, false)
		if rr.Code != http.StatusCreated || !strings.Contains(rr.Body.String(), `"slug":"notepad"`) {
			t.Fatalf("gzip=%v: %d %s", gz, rr.Code, rr.Body.String())
		}
	}
	for _, c := range []struct {
		body []byte
		gz   bool
		code int
		ec   string
	}{
		{[]byte(`{"slug":`), false, 400, "invalid_request"},
		{[]byte(``), false, 400, "invalid_request"},
		{[]byte(`{"name":"` + strings.Repeat("x", 2<<20) + `"}`), false, 413, "too_large"},
		{[]byte(`{"name":"` + strings.Repeat("x", 2<<20) + `"}`), true, 413, "too_large"}, // small compressed, big inflated
	} {
		rr := post(h, c.body, c.gz, false)
		if rr.Code != c.code || errCode(t, rr) != c.ec {
			t.Errorf("len=%d gzip=%v: %d %s", len(c.body), c.gz, rr.Code, rr.Body.String())
		}
	}
	small := jsonRoute(t, 16)
	if rr := post(small, body, false, false); rr.Code != 413 {
		t.Fatalf("route limit 16: %d", rr.Code)
	}
}

func TestGzipResponse(t *testing.T) {
	h := jsonRoute(t, 0)
	rr := post(h, []byte(`{"slug":"a","name":"`+strings.Repeat("y", 4000)+`"}`), false, true)
	if rr.Code != http.StatusCreated || rr.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d %q", rr.Code, rr.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(rr.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if !bytes.Contains(plain, []byte(`"slug":"a"`)) {
		t.Fatalf("inflated %q", plain[:40])
	}
	if rr := post(h, []byte(`{"slug":"a"}`), false, false); rr.Header().Get("Content-Encoding") != "" {
		t.Fatal("gzipped without Accept-Encoding")
	}
	if acceptsGzip("gzip;q=0") || !acceptsGzip("br, gzip;q=0.8") || acceptsGzip("identity") {
		t.Fatal("acceptsGzip")
	}
}
