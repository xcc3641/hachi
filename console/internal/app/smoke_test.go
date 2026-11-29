package app

// Smoke check for agents, without a window: every page builds in both
// themes without panicking, the pair form normalizes what is typed, and
// the start-up / pairing / revoke / deep-link flows run against a fake
// hachi over real HTTP. Not a UI test suite: no snapshots, no pixels.
// HACHI_CONSOLE_SHOTS=<dir> also writes a few frames for a human to look at.

import (
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/pages"
	"github.com/xcc3641/hachi/pkg/api"
)

const (
	winW, winH = 1280, 820
	testToken  = "hk_dev_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testCode   = "K7QX4M9P"
	// pairHint is a line of every pair page (its title names the server).
	pairHint = "在服务器上运行 hachi admin pair --role admin 得到 8 位配对码，10 分钟内有效。"
)

// fake is a hachi with two projects, one pair code and one device.
type fake struct {
	mu      sync.Mutex
	code    string
	revoked bool
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set(api.HeaderHachi, api.HachiHeaderValue)
	send := func(v any) { json.NewEncoder(w).Encode(v) }
	fail := func(code api.ErrorCode) {
		w.WriteHeader(code.Status())
		send(api.ErrorResponse{Error: &api.Error{Code: code, Message: string(code)}})
	}
	if r.URL.Path == api.PathPair {
		var req api.PairRequest
		json.NewDecoder(r.Body).Decode(&req)
		if req.Code == "" || req.Code != f.code {
			fail(api.CodePairCodeInvalid)
			return
		}
		f.code, f.revoked = "", false
		send(api.PairResponse{Token: testToken, Device: api.Device{ID: 3, Name: req.DeviceName, Role: api.RoleAdmin}})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken || f.revoked {
		fail(api.CodeUnauthorized)
		return
	}
	switch {
	case r.URL.Path == api.PathMe:
		send(api.Me{Kind: api.TokenDevice, ID: 3, Name: "m42", Role: api.RoleAdmin})
	case r.URL.Path == api.PathServer:
		send(api.ServerInfo{Version: "0.1.0-smoke", Commit: "abc1234", TimeMs: time.Now().UnixMilli(), TZ: "Asia/Tokyo"})
	case r.URL.Path == api.PathProjects:
		send(api.ProjectListResponse{Projects: []api.Project{
			{ID: 1, Slug: "demo", Name: "Demo App", ShortPrefix: "DEMO"},
			{ID: 2, Slug: "clipapp", Name: "Clipapp", ShortPrefix: "CLIPAPP"},
		}})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/devices/"):
		f.revoked = true
		send(api.Device{ID: 3, RevokedMs: 1})
	default:
		fail(api.CodeNotFound)
	}
}

type memSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSecrets) Get(k string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	if !ok {
		return nil, conn.ErrNoSecret
	}
	return []byte(v), nil
}
func (s *memSecrets) Set(k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = string(v)
	return nil
}
func (s *memSecrets) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, k)
	return nil
}

type harness struct {
	t    *testing.T
	a    *App
	tt   *ui.Tester
	f    *fake
	srv  *httptest.Server
	sec  *memSecrets
	cfg  *MemConfig
	mu   sync.Mutex
	q    []func()
	dark bool
}

// newHarness starts an app against a fake server; paired puts its token
// in the keychain first.
func newHarness(t *testing.T, paired, dark bool) *harness {
	t.Helper()
	h := &harness{t: t, f: &fake{code: testCode}, sec: &memSecrets{m: map[string]string{}}, cfg: &MemConfig{}, dark: dark}
	h.srv = httptest.NewServer(h.f)
	t.Cleanup(h.srv.Close)
	h.cfg.C.Server = h.srv.URL
	if paired {
		h.sec.m[conn.TokenKey(h.srv.URL)] = testToken
	}
	h.a = New(Options{Pages: pages.All, Home: pages.Home, Secrets: h.sec, Config: h.cfg, Dev: true})
	h.a.SetPost(func(fn func()) {
		h.mu.Lock()
		h.q = append(h.q, fn)
		h.mu.Unlock()
	})
	h.tt = ui.NewTesterWith(h.a.View, winW, winH, ui.TesterOptions{Dark: dark})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.a.Start(ctx)
	return h
}

// until runs posted work and frames until cond holds, for at most 3 s
// of real time (requests go over real HTTP).
func (h *harness) until(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.mu.Lock()
		q := h.q
		h.q = nil
		h.mu.Unlock()
		for _, fn := range q {
			fn()
		}
		h.tt.Frame()
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s; texts %q", what, h.tt.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) hasText(s string) func() bool { return func() bool { return h.tt.HasText(s) } }

func (h *harness) state() conn.State { return h.a.Conn().Status().State }

func TestPagesBuild(t *testing.T) {
	for _, dark := range []bool{false, true} {
		h := newHarness(t, true, dark)
		h.until("online", func() bool { return h.state() == conn.Online && h.tt.HasText("已连接") })
		h.until("projects", func() bool { return len(h.a.cur.projectList()) == 2 })
		for _, p := range pages.All {
			if p.ID == "pair" {
				continue
			}
			path, want := p.Pattern(), p.Title
			if p.ID == "issue" {
				path, want = "/issues/DEMO-1", "DEMO-1"
			}
			t.Run(fmt.Sprintf("%s/dark=%v", p.ID, dark), func(t *testing.T) {
				h.a.Go(path)
				h.until(path, h.hasText(want))
				if h.a.cur.router.Path() != path {
					t.Errorf("router at %q", h.a.cur.router.Path())
				}
			})
		}
		// The overview's requests reached the server.
		h.a.Go("/overview")
		h.until("server version", h.hasText("0.1.0-smoke"))
		h.until("role", h.hasText("admin（全部）"))
		shot(t, h, fmt.Sprintf("main-overview-%s.png", theme(dark)))
	}
}

func TestPairForm(t *testing.T) {
	h := newHarness(t, false, false)
	h.until("pair page", h.hasText(pairHint))
	// The address: select what is there and type ours.
	if err := h.tt.Click("服务器地址"); err != nil {
		t.Fatal(err)
	}
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type(h.srv.URL)
	// A wrong code first, typed loosely.
	if err := h.tt.Click("配对码"); err != nil {
		t.Fatal(err)
	}
	h.tt.Type("wr0ng")
	h.until("look-alike warning", h.hasText("配对码只含数字 2–9 和大写字母（没有 0、O、1、I、L）"))
	if v, _ := h.tt.AccessByRole(ui.RoleTextField, "配对码"); v.Value != "WRNG" {
		t.Errorf("code field %q, want WRNG", v.Value)
	}
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("abcd-2345")
	h.tt.Click("连接")
	h.until("invalid code", h.hasText("配对码无效、已用过或已过期（10 分钟内有效，只能用一次）"))
	shot(t, h, "pair-invalid-light.png")
	// The right one, pasted with a hyphen and in lower case.
	h.tt.Click("配对码")
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("k7qx-4m9p")
	if v, _ := h.tt.AccessByRole(ui.RoleTextField, "配对码"); v.Value != testCode {
		t.Errorf("code field %q, want %s", v.Value, testCode)
	}
	h.tt.Click("连接")
	h.until("main window", func() bool { return h.state() == conn.Online && h.tt.HasText("已连接") })
	if v, _ := h.sec.Get(conn.TokenKey(h.srv.URL)); string(v) != testToken {
		t.Error("token not in the keychain")
	}
	if cur := h.cfg.C.Cur(); cur.Addr != h.srv.URL || h.cfg.C.Server != "" {
		t.Errorf("config: current %+v, old field %q", cur, h.cfg.C.Server)
	}
}

func TestRevokedAndDisconnect(t *testing.T) {
	h := newHarness(t, true, false)
	h.until("online", h.hasText("已连接"))
	h.f.mu.Lock()
	h.f.revoked = true
	h.f.mu.Unlock()
	h.a.Refresh()
	h.until("revoked notice", h.hasText("这台设备已被吊销（或凭据已失效），向管理员要一个新的配对码重新配对。"))
	if _, err := h.sec.Get(conn.TokenKey(h.srv.URL)); err == nil {
		t.Error("token still in the keychain")
	}
	shot(t, h, "pair-revoked-light.png")

	// Pair again, then disconnect: an admin revokes itself.
	h.f.mu.Lock()
	h.f.code = testCode
	h.f.mu.Unlock()
	if _, err := h.a.Conn().Pair(t.Context(), h.srv.URL, testCode, "m42"); err != nil {
		t.Fatal(err)
	}
	h.until("online again", h.hasText("已连接"))
	h.a.Disconnect()
	h.until("pair page", h.hasText(pairHint))
	h.f.mu.Lock()
	revoked := h.f.revoked
	h.f.mu.Unlock()
	if h.state() != conn.Unpaired || !revoked {
		t.Errorf("after disconnect: %v, server revoked %v", h.state(), revoked)
	}
}

func TestOffline(t *testing.T) {
	h := newHarness(t, true, false)
	h.srv.Close()
	h.until("offline banner", func() bool { return h.state() == conn.Offline && h.tt.HasText("离线") })
	if _, err := h.sec.Get(conn.TokenKey(h.srv.URL)); err != nil {
		t.Error("offline dropped the token")
	}
	h.until("retry", h.hasText("重试"))
}

func TestDeepLinks(t *testing.T) {
	// Before pairing: the link waits, then opens.
	h := newHarness(t, false, false)
	h.a.OpenURL("hachi://pair?server=" + h.srv.URL + "&code=k7qx-4m9p")
	h.a.OpenURL("hachi://issue/DEMO-1")
	h.until("pair page with the link", h.hasText("配对后打开 /issues/DEMO-1"))
	if v, _ := h.tt.AccessByRole(ui.RoleTextField, "配对码"); v.Value != testCode {
		t.Errorf("prefilled code %q", v.Value)
	}
	h.tt.Click("连接")
	h.until("issue page", func() bool { return h.a.cur.router.Path() == "/issues/DEMO-1" && h.tt.HasText("DEMO-1") })

	// Paired: a project link switches the project and opens its issues.
	h.until("projects", func() bool { return len(h.a.cur.projectList()) == 2 })
	h.a.OpenURL("hachi://project/clipapp/issues")
	h.until("clipapp issues", func() bool { return h.a.cur.router.Path() == "/issues" && h.cfg.C.Cur().Project == "clipapp" })
	h.a.OpenURL("hachi://project/nope/issues")
	h.until("unknown project toast", h.hasText("没有项目 nope，或这台设备看不到它"))
	h.a.OpenURL("hachi://bogus/1")
	h.until("bad link toast", h.hasText("打不开这个链接：hachi://bogus/1"))
}

func TestAppearance(t *testing.T) {
	h := newHarness(t, true, false)
	var got []int
	h.a.OnTheme = func(i int) { got = append(got, i) }
	h.until("online", h.hasText("已连接"))
	h.a.SetAppearance(2)
	h.tt.Frame()
	h.a.SetAppearance(0)
	h.tt.Frame()
	if len(got) < 2 || got[len(got)-2] != 2 || got[len(got)-1] != 0 || h.cfg.C.Appearance != 0 {
		t.Errorf("OnTheme heard %v, config %d", got, h.cfg.C.Appearance)
	}
}

func theme(dark bool) string {
	if dark {
		return "dark"
	}
	return "light"
}

// shot writes the frame to HACHI_CONSOLE_SHOTS, at 2x.
func shot(t *testing.T, h *harness, name string) {
	dir := os.Getenv("HACHI_CONSOLE_SHOTS")
	if dir == "" {
		return
	}
	h.tt.Advance(500 * time.Millisecond)
	h.tt.SetScale(2)
	h.tt.Frame()
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, h.tt.Image()); err != nil {
		t.Fatal(err)
	}
	h.tt.SetScale(1)
}
