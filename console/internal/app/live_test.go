package app

// TestLive runs the console's whole connection story headless against a
// real `hachi serve`, through the real conn + pkg/api/client, the shell
// and the pages: failures of the pair form, pairing, a restart that
// needs no pairing, deep links (warm and cold), a revoke on the server
// that sends the window back to the pair page, and a reused code.
// The keychain is the in-memory Secrets (the real one is checked by hand,
// not in this repository). Frames go to HACHI_CONSOLE_SHOTS.
//
//	HACHI_CONSOLE_LIVE=http://127.0.0.1:18140 \
//	HACHI_CONSOLE_CODE=<hachi admin pair --role admin> \
//	HACHI_CONSOLE_HACHI=<path of the hachi binary, for admin device revoke> \
//	go test ./internal/app -run TestLive -v

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/pages"
)

// liveApp starts an app on the shared keychain and config, as a launch of
// the console; link, if set, is the URL a cold start brings.
func liveApp(t *testing.T, sec *memSecrets, cfg *MemConfig, link string) *harness {
	t.Helper()
	h := &harness{t: t, sec: sec, cfg: cfg}
	h.a = New(Options{Pages: pages.All, Home: pages.Home, Secrets: sec, Config: cfg})
	h.a.SetPost(func(fn func()) {
		h.mu.Lock()
		h.q = append(h.q, fn)
		h.mu.Unlock()
	})
	if link != "" {
		h.a.OpenURL(link) // before Start, as OnOpenURL before Run
	}
	h.tt = ui.NewTesterWith(h.a.View, winW, winH, ui.TesterOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.a.Start(ctx)
	return h
}

// untilFor is until with a longer limit.
func (h *harness) untilFor(d time.Duration, what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(d)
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
		time.Sleep(20 * time.Millisecond)
	}
}

func (h *harness) fill(label, text string) {
	h.t.Helper()
	if err := h.tt.Click(label); err != nil {
		h.t.Fatal(err)
	}
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type(text)
}

func (h *harness) click(label string) {
	h.t.Helper()
	if err := h.tt.Click(label); err != nil {
		h.t.Fatalf("click %q: %v; texts %q", label, err, h.tt.Texts())
	}
}

// alert is the pair form's error line.
func (h *harness) alert() string {
	a, ok := h.tt.AccessByRole(ui.RoleAlert, "")
	if !ok {
		return ""
	}
	return a.Name
}

func TestLive(t *testing.T) {
	server, code, bin := os.Getenv("HACHI_CONSOLE_LIVE"), os.Getenv("HACHI_CONSOLE_CODE"), os.Getenv("HACHI_CONSOLE_HACHI")
	if server == "" || code == "" || bin == "" {
		t.Skip("set HACHI_CONSOLE_LIVE, HACHI_CONSOLE_CODE and HACHI_CONSOLE_HACHI")
	}
	sec := &memSecrets{m: map[string]string{}}
	cfg := &MemConfig{}
	key := conn.TokenKey(server)

	// 1. A first launch: the pair page, and how it fails.
	h := liveApp(t, sec, cfg, "")
	h.until("pair page", h.hasText(pairHint))
	fails := []struct{ server, code, shot, want string }{
		{server, "abcd-2345", "4-pair-invalid-code", "配对码无效"},
		{"http://127.0.0.1:18149", code, "4-pair-refused", "拒绝连接"},
		{"https://127.0.0.1:18140", code, "4-pair-tls", "TLS"},
		{"https://hachi-nope.invalid", code, "4-pair-dns", "找不到服务器"},
	}
	for _, f := range fails {
		h.fill("服务器地址", f.server)
		h.fill("配对码", f.code)
		h.click("连接")
		h.untilFor(15*time.Second, f.want, func() bool { return strings.Contains(h.alert(), f.want) })
		t.Logf("%-28s → %s", f.server, h.alert())
		shot(t, h, f.shot+".png")
	}

	// 2. Pairing, the code typed loosely.
	h.fill("服务器地址", server)
	h.fill("配对码", strings.ToLower(code[:4])+"-"+strings.ToLower(code[4:]))
	h.fill("设备名", "m42")
	h.click("连接")
	h.until("main window", func() bool { return h.state() == conn.Online && h.tt.HasText("已连接") })
	h.untilFor(5*time.Second, "overview", func() bool { return h.tt.HasText("admin（全部）") && h.tt.HasText("默认时区") })
	st := h.a.Conn().Status()
	tok, _ := sec.Get(key)
	t.Logf("paired: state=%v server=%s device id=%d role=%s keychain[%s]=%s…", st.State, st.Server, st.Me.ID, st.Me.Role, key, string(tok)[:12])
	shot(t, h, "1-paired-overview-light.png")

	// 6. The project switcher and the time range.
	h.until("projects", func() bool { return len(h.a.cur.projectList()) >= 2 })
	h.click("项目")
	h.until("project options", h.hasText("clipapp"))
	shot(t, h, "6-project-switcher.png")
	h.click("Clipapp · clipapp")
	h.click("30 天")
	h.until("switched", func() bool { return h.tt.HasText("近 30 天") && h.a.cur.project == "clipapp" })
	t.Logf("projects %d, current %s, range %s, config %+v", len(h.a.cur.projectList()), h.a.cur.project, h.a.cur.rng.Key(), cfg.C)
	shot(t, h, "6-switched-light.png")
	h.click("自定义")
	h.until("custom", h.hasText("开始日期"))
	shot(t, h, "6-custom-range-light.png")
	h.click("7 天")
	h.a.SetAppearance(2)
	h.tt.Frame()
	shot(t, h, "6-overview-dark.png")
	h.a.SetAppearance(0)

	// 5a. A deep link while the app runs.
	h.a.OpenURL("hachi://issue/DEMO-1")
	h.until("issue page", func() bool {
		return h.a.cur.router.Path() == "/issues/DEMO-1" && h.tt.HasText("DEMO-1")
	})
	shot(t, h, "5-deeplink-warm.png")

	// 2. A restart: the token from the keychain, no pair page.
	h2 := liveApp(t, sec, cfg, "")
	sawPair := false
	h2.untilFor(5*time.Second, "main window after restart", func() bool {
		sawPair = sawPair || h2.tt.HasText(pairHint)
		return h2.state() == conn.Online && h2.tt.HasText("已连接")
	})
	if sawPair {
		t.Error("the restart showed the pair page")
	}
	h2.untilFor(5*time.Second, "overview", h2.hasText("admin（全部）"))
	t.Logf("restart: state=%v without the pair page, project %s (saved)", h2.state(), h2.a.cur.project)
	shot(t, h2, "2-restart-overview.png")

	// 5b. A cold start by a deep link.
	h3 := liveApp(t, sec, cfg, "hachi://issue/DEMO-1")
	h3.untilFor(5*time.Second, "issue page on a cold start", func() bool {
		return h3.a.cur.router.Path() == "/issues/DEMO-1" && h3.tt.HasText("DEMO-1")
	})
	t.Logf("cold start: router at %s", h3.a.cur.router.Path())
	shot(t, h3, "5-deeplink-cold.png")

	// 3. Revoked on the server; refresh until the 30 s token cache lets go.
	out, err := exec.Command(bin, "admin", "device", "revoke", fmt.Sprint(st.Me.ID)).CombinedOutput()
	if err != nil {
		t.Fatalf("revoke: %v %s", err, out)
	}
	t.Logf("hachi admin device revoke %d: %s", st.Me.ID, strings.TrimSpace(string(out)))
	revokedAt, refreshed := time.Now(), time.Now()
	h2.untilFor(45*time.Second, "the pair page with the revoked notice", func() bool {
		if h2.tt.HasText("这台设备已被吊销（或凭据已失效），向管理员要一个新的配对码重新配对。") {
			return true
		}
		if time.Since(refreshed) > 2*time.Second { // the 刷新 button, every 2 s
			refreshed = time.Now()
			h2.click("刷新")
		}
		return false
	})
	if _, err := sec.Get(key); err == nil {
		t.Error("the token is still in the keychain")
	}
	t.Logf("revoked: back to the pair page after %s, state=%v, keychain entry gone", time.Since(revokedAt).Round(time.Second), h2.state())
	shot(t, h2, "3-revoked.png")

	// 4. The same code again.
	h2.fill("服务器地址", server)
	h2.fill("配对码", code)
	h2.click("连接")
	const invalid = "配对码无效、已用过或已过期（10 分钟内有效，只能用一次）"
	h2.untilFor(10*time.Second, "reused code", h2.hasText(invalid))
	t.Logf("reused code → %s", invalid)
	shot(t, h2, "4-pair-reused-code.png")
}
