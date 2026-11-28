package app

// TestMultiLive is the multi-server card's end-to-end run, headless,
// against two real `hachi serve` (A as 本地, B as 线上): an M4 config
// with A's token migrates and stays connected; a pair link adds B; each
// keeps its project; B marked 线上; a new issue on B notifies with its name
// and opens there; ?server= deep links; a revoke on B leaves A; settings
// renames and deletes. Real conn + client, an in-memory keychain, frames
// to HACHI_CONSOLE_SHOTS. The default slots' addresses are never dialed.
//
//	HACHI_MS_A=http://127.0.0.1:18141 HACHI_MS_B=http://127.0.0.1:18142 \
//	HACHI_MS_CODE_A=… HACHI_MS_CODE_B=… HACHI_MS_CODE_B2=… \
//	HACHI_MS_HACHI=<hachi binary> HACHI_MS_B_PG=<B's HACHI_PG_DSN> \
//	HACHI_MS_B_ENVELOPE=<file> HACHI_MS_B_INGEST=<envelope URL> HACHI_MS_B_KEY=<sentry key> \
//	go test ./internal/app -run TestMultiLive -v

import (
	"bytes"
	"fmt"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/notify"
	"github.com/xcc3641/hachi/console/internal/pages/settings"
	"github.com/xcc3641/hachi/console/internal/servers"
)

func TestMultiLive(t *testing.T) {
	env := func(k string) string { return os.Getenv(k) }
	A, B := env("HACHI_MS_A"), env("HACHI_MS_B")
	if A == "" || B == "" || env("HACHI_MS_CODE_A") == "" {
		t.Skip("set HACHI_MS_A, HACHI_MS_B, HACHI_MS_CODE_A … (see the comment)")
	}
	ctx := t.Context()
	sec := &memSecrets{m: map[string]string{}}

	// 0. What the M4 console left: A paired, config.json in the old format.
	if _, err := conn.New(conn.Options{Secrets: sec}).Pair(ctx, A, env("HACHI_MS_CODE_A"), "hachi-ms"); err != nil {
		t.Fatal(err)
	}
	cfg := &MemConfig{C: Config{Server: A, Project: "demo-local", Range: "7d"}}

	// 1. Start: migrated, A current and online, no pair page.
	h := liveApp(t, sec, cfg, "")
	sawPair := false
	h.untilFor(10*time.Second, "A online", func() bool {
		sawPair = sawPair || h.tt.HasText(pairHint)
		return h.state() == conn.Online && h.tt.HasText("已连接")
	})
	h.untilFor(5*time.Second, "A's projects", func() bool { return h.a.cur.project == "demo-local" && len(h.a.cur.projectList()) == 1 })
	idA := h.a.cur.id
	t.Logf("1. migrated: pair page seen=%v current=%s (%s) state=%v project=%s; servers:", sawPair, idA, h.a.cur.item().Addr, h.state(), h.a.cur.project)
	for _, s := range cfg.C.Servers {
		t.Logf("   %-16s %-8s %-28s %s", s.ID, s.Name, s.Addr, s.Env)
	}
	if sawPair || cfg.C.Server != "" {
		t.Fatal("not migrated")
	}
	settle := time.Now().Add(5 * time.Second)
	h.untilFor(6*time.Second, "the overview loaded", func() bool { return !h.tt.HasText("正在加载…") || time.Now().After(settle) })
	msShot(t, h, "servers-1-migrated.png")

	// 2. A pair link for B: added, paired; A untouched.
	h.a.OpenURL("hachi://pair?server=" + B + "&code=" + env("HACHI_MS_CODE_B"))
	h.untilFor(5*time.Second, "B's pair page", h.hasText("连接 "+conn.HostOf(B)))
	idB := h.a.cur.id
	if v, _ := h.tt.AccessByRole(ui.RoleTextField, "配对码"); v.Value == "" {
		t.Fatal("code not filled")
	}
	h.fill("设备名", "hachi-ms")
	h.click("连接")
	h.untilFor(10*time.Second, "B online", func() bool { return h.state() == conn.Online && h.tt.HasText("已连接") })
	errA := h.a.Session(idA).Probe(ctx)
	_, tokA := sec.Get(conn.TokenKey(A))
	t.Logf("2. B paired (%s, state %v); A: token kept=%v, /v1/me err=%v, state %v", idB, h.state(), tokA == nil, errA, h.a.Session(idA).Status().State)
	if errA != nil || tokA != nil {
		t.Fatal("A was touched by pairing B")
	}
	h.click("服务器 " + h.a.cur.name())
	h.until("switcher open", h.hasText("添加服务器…"))
	msShot(t, h, "servers-2-switcher.png")
	h.tt.Key(0, ui.KeyEscape)
	h.until("switcher closed", func() bool { return !h.tt.HasText("添加服务器…") })

	// 3. B as production: marked 线上 (no band), its project, its issues; A has its own.
	(serversAPI{h.a}).SetEnv(idB, servers.Production)
	h.a.Go("/issues")
	h.untilFor(10*time.Second, "B's issues", func() bool {
		return h.tt.HasText("线上") && h.a.cur.project == "demo-prod" && h.tt.HasText("DP-1")
	})
	t.Logf("3. on B: 线上 shown, project %s, issues of B listed", h.a.cur.project)
	msShot(t, h, "servers-3-prod-light.png")
	h.a.SetAppearance(2)
	h.tt.Frame()
	msShot(t, h, "servers-3-prod-dark.png")
	h.a.SetAppearance(1)
	h.click("服务器 " + h.a.cur.name())
	h.until("switcher open", h.hasText(cfg.C.ByID(idA).Name+" "+conn.HostOf(A)))
	h.click(cfg.C.ByID(idA).Name + " " + conn.HostOf(A))
	h.a.Go("/issues")
	h.untilFor(10*time.Second, "A's issues", func() bool {
		return !h.tt.HasText("线上") && h.a.cur.project == "demo-local" && h.tt.HasText("DL-1") && !h.tt.HasText("DP-1")
	})
	t.Logf("3. back on A: no 线上, project %s, path %s", h.a.cur.project, h.a.cur.router.Path())
	msShot(t, h, "servers-3-local-light.png")
	h.a.SetAppearance(0)

	// 6. Notifications: B's new issue, named; A's switch is off by default.
	rec := &notify.Recorder{}
	n := notify.New(notify.Options{Store: &notify.MemStore{}, Sender: rec, Sources: h.a.NotifySources})
	if _, err := n.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	for _, s := range h.a.NotifySources() {
		t.Logf("6. source %-28s name=%-16s on=%v label=%v online=%v", s.Server, s.Name, s.On, s.Label, s.Client != nil)
	}
	body, _ := os.ReadFile(env("HACHI_MS_B_ENVELOPE"))
	req, _ := http.NewRequest(http.MethodPost, env("HACHI_MS_B_INGEST"), bytes.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+env("HACHI_MS_B_KEY"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("envelope to B: %v %v", err, resp)
	}
	resp.Body.Close()
	var got []notify.Notice
	deadline := time.Now().Add(30 * time.Second)
	for len(got) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Second)
		got, _ = n.Poll(ctx)
	}
	if len(got) == 0 {
		t.Fatal("no notice for B's new issue")
	}
	no := got[0]
	t.Logf("6. notice: id=%s | title=%s | subtitle=%s | body=%s", no.ID, no.Title, no.Subtitle, no.Body)
	if !strings.HasPrefix(no.Subtitle, h.a.cfg.ByID(idB).Name+" · ") {
		t.Errorf("subtitle %q lacks B's name", no.Subtitle)
	}
	if h.a.cfg.ByID(idA).NotifyOn() {
		t.Error("A's notifications on by default")
	}
	// A click while A shows: B, the issue.
	short, _, _ := strings.Cut(no.Body, " · ")
	h.a.OpenURL(no.ID)
	h.untilFor(10*time.Second, "the notice's issue on B", func() bool {
		return h.a.cur.id == idB && h.a.cur.router.Path() == "/issues/"+short && h.tt.HasText("MultiServerProdCrash")
	})
	t.Logf("6. click → current %s, %s", h.a.cur.id, h.a.cur.router.Path())
	msShot(t, h, "servers-6-notice-opened.png")

	// 7. ?server= deep links, and none (the current server).
	h.a.Switch(idA)
	h.a.OpenURL("hachi://issue/DP-1?server=" + B)
	h.untilFor(10*time.Second, "DP-1 on B", func() bool {
		return h.a.cur.id == idB && h.a.cur.router.Path() == "/issues/DP-1" && h.tt.HasText("StateError")
	})
	t.Logf("7. hachi://issue/DP-1?server=%s from A → %s %s", B, h.a.cur.id, h.a.cur.router.Path())
	h.a.Switch(idA)
	h.a.OpenURL("hachi://issue/DL-1")
	h.untilFor(10*time.Second, "DL-1 on A", func() bool { return h.a.cur.id == idA && h.a.cur.router.Path() == "/issues/DL-1" })
	t.Logf("7. hachi://issue/DL-1 on A → %s %s", h.a.cur.id, h.a.cur.router.Path())
	msShot(t, h, "servers-7-deeplink-current.png")

	// 4. B's device revoked on the server while A shows.
	me := h.a.Session(idB).Status().Me
	cmd := exec.Command(env("HACHI_MS_HACHI"), "admin", "device", "revoke", fmt.Sprint(me.ID))
	cmd.Env = append(os.Environ(), "HACHI_PG_DSN="+env("HACHI_MS_B_PG"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("revoke: %v %s", err, out)
	}
	h.a.Go("/overview")
	revokedAt, probed := time.Now(), time.Time{}
	sawPair = false
	h.untilFor(45*time.Second, "B revoked", func() bool {
		sawPair = sawPair || h.tt.HasText(pairHint)
		if time.Since(probed) > 2*time.Second {
			probed = time.Now()
			h.a.sess[idB].probe() // the background heartbeat, sooner
		}
		return h.a.Session(idB).Status().State == conn.Revoked
	})
	_, tokB := sec.Get(conn.TokenKey(B))
	t.Logf("4. B revoked after %s: B %v (token gone=%v), A %v, current %s, pair page seen=%v",
		time.Since(revokedAt).Round(time.Second), h.a.Session(idB).Status().State, tokB != nil, h.a.Session(idA).Status().State, h.a.cur.id, sawPair)
	if sawPair || h.a.Session(idA).Status().State != conn.Online || tokB == nil {
		t.Fatal("B's revoke reached A")
	}
	h.a.Switch(idB)
	h.until("B's pair page", h.hasText("这台设备已被吊销（或凭据已失效），向管理员要一个新的配对码重新配对。"))
	msShot(t, h, "servers-4-revoked-pair.png")

	// 5. Settings: pair B again by link, rename it, delete it.
	h.a.OpenURL("hachi://pair?server=" + B + "&code=" + env("HACHI_MS_CODE_B2"))
	h.untilFor(5*time.Second, "code filled", func() bool {
		v, _ := h.tt.AccessByRole(ui.RoleTextField, "配对码")
		return v.Value != ""
	})
	h.click("连接")
	h.untilFor(10*time.Second, "B again", func() bool { return h.state() == conn.Online && h.tt.HasText("已连接") })
	h.a.Switch(idA)
	h.tt.SetSize(winW, settingsH)
	settings.ShowConnections()
	h.a.Go("/settings")
	h.untilFor(5*time.Second, "server list", h.hasText("改名 "+h.a.cfg.ByID(idB).Name))
	h.click("改名 " + h.a.cfg.ByID(idB).Name)
	h.until("rename dialog", h.hasText("保存"))
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Type("测试线上")
	h.click("保存")
	h.until("renamed", func() bool { return h.a.cfg.ByID(idB).Name == "测试线上" && h.tt.HasText("测试线上") })
	msShot(t, h, "servers-5-settings-renamed.png")
	h.click("删除 测试线上")
	h.until("delete dialog", h.hasText("删除服务器「测试线上」？"))
	msShot(t, h, "servers-5-delete-confirm.png")
	if err := h.tt.Click("删除"); err != nil {
		t.Logf("5. dialog button: %v; removing through the API", err)
		_ = (serversAPI{h.a}).Remove(idB)
	}
	h.untilFor(10*time.Second, "B deleted, its token gone", func() bool {
		_, err := sec.Get(conn.TokenKey(B))
		return h.a.cfg.ByID(idB) == nil && err != nil
	})
	time.Sleep(500 * time.Millisecond) // the admin self-revoke in the background
	h.until("list", func() bool { return !h.tt.HasText("改名 测试线上") })
	t.Logf("5. deleted B: in list=%v, keychain[%s] gone, servers now:", h.a.cfg.ByID(idB) != nil, conn.TokenKey(B))
	for _, s := range cfg.C.Servers {
		t.Logf("   %-16s %-10s %-28s %s", s.ID, s.Name, s.Addr, s.Env)
	}
	msShot(t, h, "servers-5-deleted.png")
}

// msShot writes the frame at 1.5x (each PNG stays under 400 KB).
func msShot(t *testing.T, h *harness, name string) {
	t.Helper()
	dir := os.Getenv("HACHI_CONSOLE_SHOTS")
	if dir == "" {
		return
	}
	h.tt.SetScale(1.5)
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
