package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

type env struct {
	svc *auth.Service
	srv *httptest.Server
}

func setup(t *testing.T, opt auth.Options) *env {
	t.Helper()
	pool := testutil.PG(t)
	ctx := context.Background()
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, opt)
	if err := svc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	New(svc, Options{Version: "0.1.0", Commit: "test", PublicHost: "sentry.example.com"}).Register(mux)
	mux.HandleFunc("/", httpd.NotFound)
	srv := httptest.NewServer(httpd.Handler(mux, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)
	return &env{svc: svc, srv: srv}
}

func (e *env) client(token string) *client.Client {
	return client.New(e.srv.URL, token, client.Options{})
}

// pair makes a pair code on the server side and redeems it over HTTP.
func (e *env) pair(t *testing.T, role api.Role, pids []int64, name string) *api.PairResponse {
	t.Helper()
	code, _, err := e.svc.CreatePairCode(context.Background(), auth.ServerActor, role, pids, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.client("").Pair(context.Background(), api.PairRequest{Code: code, DeviceName: name})
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	return res
}

func wantCode(t *testing.T, err error, code api.ErrorCode) {
	t.Helper()
	if !client.IsCode(err, code) {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func TestPairMeRevokeFlow(t *testing.T) {
	e := setup(t, auth.Options{})
	ctx := context.Background()
	code, _, err := e.svc.CreatePairCode(ctx, auth.ServerActor, api.RoleAdmin, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	anon := e.client("")
	res, err := anon.Pair(ctx, api.PairRequest{Code: code, DeviceName: "MacBook Pro"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Token, "hk_dev_") || res.Device.Role != api.RoleAdmin || res.Server.Version != "0.1.0" {
		t.Fatalf("pair response %+v", res)
	}
	_, err = anon.Pair(ctx, api.PairRequest{Code: code, DeviceName: "again"})
	wantCode(t, err, api.CodePairCodeInvalid)

	dev := e.client(res.Token)
	me, err := dev.Me(ctx)
	if err != nil || me.Kind != api.TokenDevice || me.Name != "MacBook Pro" || me.Role != api.RoleAdmin || me.ID != res.Device.ID {
		t.Fatalf("me %+v %v", me, err)
	}
	ds, err := dev.Devices(ctx)
	if err != nil || len(ds.Devices) != 1 || !ds.Devices[0].Current {
		t.Fatalf("devices %+v %v", ds, err)
	}
	renamed, err := dev.RenameDevice(ctx, res.Device.ID, "Studio Mac mini")
	if err != nil || renamed.Name != "Studio Mac mini" || !renamed.Current {
		t.Fatalf("rename %+v %v", renamed, err)
	}
	revoked, err := dev.RevokeDevice(ctx, res.Device.ID)
	if err != nil || revoked.RevokedMs == 0 {
		t.Fatalf("revoke %+v %v", revoked, err)
	}
	_, err = dev.Me(ctx)
	wantCode(t, err, api.CodeUnauthorized)
}

func TestRolesAndScope(t *testing.T) {
	e := setup(t, auth.Options{})
	ctx := context.Background()
	a, err := e.svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: "clipapp", ShortPrefix: "CLIPAPP"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: "yak", ShortPrefix: "YAK"}); err != nil {
		t.Fatal(err)
	}

	admin := e.client(e.pair(t, api.RoleAdmin, nil, "admin").Token)
	viewer := e.client(e.pair(t, api.RoleViewer, nil, "viewer").Token)
	scoped := e.client(e.pair(t, api.RoleAdmin, []int64{a.ID}, "scoped").Token)

	_, err = viewer.CreateProject(ctx, api.ProjectCreate{Slug: "x", ShortPrefix: "X"})
	wantCode(t, err, api.CodeForbidden)
	_, err = e.client("").Projects(ctx)
	wantCode(t, err, api.CodeUnauthorized)
	_, err = viewer.Keys(ctx, api.KeyListRequest{})
	wantCode(t, err, api.CodeForbidden)

	created, err := admin.CreateProject(ctx, api.ProjectCreate{Slug: "notepad", ShortPrefix: "NOTEPAD"})
	if err != nil || created.DSN != "https://"+created.DSNPublicKey+"@sentry.example.com/"+created.SentryProject {
		t.Fatalf("create %+v %v", created, err)
	}
	_, err = admin.CreateProject(ctx, api.ProjectCreate{Slug: "notepad2", ShortPrefix: "NOTEPAD"})
	wantCode(t, err, api.CodeConflict)

	// Scoped admin: sees and manages only clipapp.
	ps, err := scoped.Projects(ctx)
	if err != nil || len(ps.Projects) != 1 || ps.Projects[0].Slug != "clipapp" {
		t.Fatalf("scoped projects %+v %v", ps, err)
	}
	_, err = scoped.Project(ctx, "yak")
	wantCode(t, err, api.CodeForbidden)
	_, err = scoped.CreateKey(ctx, api.KeyCreate{Project: "yak", Name: "x"})
	wantCode(t, err, api.CodeForbidden)
	_, err = scoped.CreateProject(ctx, api.ProjectCreate{Slug: "z", ShortPrefix: "Z"})
	wantCode(t, err, api.CodeForbidden)
	_, err = scoped.CreatePairCode(ctx, api.PairCodeCreate{Role: api.RoleViewer, Projects: []string{"yak"}})
	wantCode(t, err, api.CodeForbidden)
	pc, err := scoped.CreatePairCode(ctx, api.PairCodeCreate{Role: api.RoleViewer})
	if err != nil || len(pc.Projects) != 1 || pc.Projects[0] != "clipapp" {
		t.Fatalf("scoped pair code inherits scope: %+v %v", pc, err)
	}
	ks, err := scoped.Keys(ctx, api.KeyListRequest{})
	if err != nil || len(ks.Keys) != 1 || ks.Keys[0].Project != "clipapp" {
		t.Fatalf("scoped keys %+v %v", ks, err)
	}
	ds, err := scoped.Devices(ctx)
	if err != nil || len(ds.Devices) != 1 || ds.Devices[0].Name != "scoped" {
		t.Fatalf("scoped sees only devices inside its scope: %+v %v", ds, err)
	}

	// Keys: create, disable over HTTP, resolver refuses at once.
	k, err := admin.CreateKey(ctx, api.KeyCreate{Project: "yak", Name: "yak ios"})
	if err != nil || !strings.HasPrefix(k.Key, "hk_pub_") {
		t.Fatalf("create key %+v %v", k, err)
	}
	if _, err := e.svc.IngestKey(ctx, k.Key); err != nil {
		t.Fatal(err)
	}
	disabled := true
	if _, err := admin.UpdateKey(ctx, k.ID, api.KeyPatch{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.IngestKey(ctx, k.Key); err != auth.ErrDisabled {
		t.Fatalf("disabled over HTTP: %v", err)
	}

	// Tokens: CLI token works on /v1, revoked one does not.
	tc, err := admin.CreateToken(ctx, api.TokenCreate{Kind: api.TokenCLI, Name: "lake", Role: api.RoleViewer, Projects: []string{"yak"}})
	if err != nil {
		t.Fatal(err)
	}
	cli := e.client(tc.Secret)
	if me, err := cli.Me(ctx); err != nil || me.Kind != api.TokenCLI || len(me.Projects) != 1 || me.Projects[0] != "yak" {
		t.Fatalf("cli me %+v %v", me, err)
	}
	ts, err := admin.Tokens(ctx)
	if err != nil || len(ts.Tokens) != 1 || ts.Tokens[0].Prefix != tc.Secret[:12] {
		t.Fatalf("tokens %+v %v", ts, err)
	}
	if _, err := admin.RevokeToken(ctx, tc.Token.ID); err != nil {
		t.Fatal(err)
	}
	_, err = cli.Me(ctx)
	wantCode(t, err, api.CodeUnauthorized)

	// Upload tokens never pass on /v1.
	up, err := admin.CreateToken(ctx, api.TokenCreate{Kind: api.TokenUpload, Name: "ci", Projects: []string{"clipapp"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.client(up.Secret).Me(ctx)
	wantCode(t, err, api.CodeForbidden)

	// Project patch.
	crash := 120
	p, err := admin.UpdateProject(ctx, "clipapp", api.ProjectPatch{CrashRetentionDays: &crash})
	if err != nil || p.Settings.CrashRetentionDays != 120 {
		t.Fatalf("patch %+v %v", p, err)
	}
	srv, err := viewer.Server(ctx)
	if err != nil || srv.TZ != "Asia/Tokyo" || srv.TimeMs == 0 {
		t.Fatalf("server %+v %v", srv, err)
	}
}

func TestPairEndpointRateLimit(t *testing.T) {
	e := setup(t, auth.Options{PairPerMinute: 3, FailBurst: 100})
	body, _ := json.Marshal(api.PairRequest{Code: "22222222", DeviceName: "x"})
	codes := []int{}
	for i := 0; i < 4; i++ {
		resp, err := http.Post(e.srv.URL+api.PathPair, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		codes = append(codes, resp.StatusCode)
		if i == 3 && resp.Header.Get("Retry-After") == "" {
			t.Fatal("429 without Retry-After")
		}
	}
	if got := strconv.Itoa(codes[0]) + strconv.Itoa(codes[2]) + strconv.Itoa(codes[3]); got != "401401429" {
		t.Fatalf("statuses %v", codes)
	}
}

func TestFailedAuthIsLimitedPerSource(t *testing.T) {
	e := setup(t, auth.Options{FailBurst: 3, FailPerMinute: 1})
	bad := e.client("hk_dev_" + strings.Repeat("0", 64))
	for i := 0; i < 3; i++ {
		_, err := bad.Me(context.Background())
		wantCode(t, err, api.CodeUnauthorized)
	}
	_, err := bad.Me(context.Background())
	wantCode(t, err, api.CodeRateLimited)
}

func TestProjectIcon(t *testing.T) {
	e := setup(t, auth.Options{})
	ctx := context.Background()
	a, err := e.svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: "clipapp", ShortPrefix: "CLIPAPP"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: "yak", ShortPrefix: "YAK"})
	if err != nil {
		t.Fatal(err)
	}
	viewer := e.client(e.pair(t, api.RoleViewer, nil, "viewer").Token)
	scoped := e.client(e.pair(t, api.RoleViewer, []int64{b.ID}, "scoped").Token)

	_, err = viewer.ProjectIcon(ctx, "clipapp", "")
	wantCode(t, err, api.CodeNotFound)

	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 2 2"><rect width="2" height="2" fill="#E8692E"/></svg>`)
	p, err := e.svc.SetProjectIcon(ctx, auth.ServerActor, "clipapp", svg)
	if err != nil || p.Icon == "" {
		t.Fatalf("set: %+v %v", p, err)
	}
	// The list carries the version, never the bytes; other settings stay.
	ps, err := viewer.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range ps.Projects {
		if (x.Slug == "clipapp") != (x.Icon == p.Icon) {
			t.Fatalf("list icon %s = %q", x.Slug, x.Icon)
		}
	}
	got, err := viewer.ProjectIcon(ctx, "clipapp", p.Icon)
	if err != nil || got.ContentType != "image/svg+xml" || !bytes.Equal(got.Data, svg) {
		t.Fatalf("get: %+v %v", got, err)
	}
	_, err = scoped.ProjectIcon(ctx, "clipapp", "")
	wantCode(t, err, api.CodeForbidden)

	// Caching: the version in ?v= is kept for good, the ETag revalidates.
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/v1/projects/clipapp/icon?v="+p.Icon, nil)
	tok := e.pair(t, api.RoleViewer, nil, "raw").Token
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") || resp.Header.Get("ETag") != `"`+p.Icon+`"` {
		t.Fatalf("headers %v", resp.Header)
	}
	req.URL.RawQuery = ""
	req.Header.Set("If-None-Match", `"`+p.Icon+`"`)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified || resp.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("revalidate %d %v", resp.StatusCode, resp.Header)
	}

	// A settings patch keeps the icon; clearing removes it.
	geo := false
	up, err := e.svc.UpdateProject(ctx, auth.ServerActor, strconv.FormatInt(a.ID, 10), api.ProjectPatch{GeoEnabled: &geo})
	if err != nil || up.Icon != p.Icon || up.Settings.GeoEnabled {
		t.Fatalf("patch: %+v %v", up, err)
	}
	if _, err := e.svc.SetProjectIcon(ctx, auth.ServerActor, "clipapp", []byte("not an image")); err == nil {
		t.Fatal("garbage accepted")
	}
	cl, err := e.svc.SetProjectIcon(ctx, auth.ServerActor, "clipapp", nil)
	if err != nil || cl.Icon != "" {
		t.Fatalf("clear: %+v %v", cl, err)
	}
	_, err = viewer.ProjectIcon(ctx, "clipapp", "")
	wantCode(t, err, api.CodeNotFound)
}
