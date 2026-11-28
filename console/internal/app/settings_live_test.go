package app

// TestSettingsLive drives the settings page headless against a real
// `hachi serve` (M4-6 acceptance): pair, make an ingest key, make a pair
// code and redeem it with curl, revoke that device, make and revoke a CLI
// token, look at the page as the viewer that code made, and poll the
// notifier once. Same env as TestLive (HACHI_CONSOLE_LIVE, _CODE, _HACHI,
// _SHOTS); `hachi admin key list` needs HACHI_PG_DSN.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/notify"
	"github.com/xcc3641/hachi/console/internal/pages/settings"
	"github.com/xcc3641/hachi/pkg/api"
)

const settingsH = 1000

func TestSettingsLive(t *testing.T) {
	server, code, bin := os.Getenv("HACHI_CONSOLE_LIVE"), os.Getenv("HACHI_CONSOLE_CODE"), os.Getenv("HACHI_CONSOLE_HACHI")
	if server == "" || code == "" || bin == "" {
		t.Skip("set HACHI_CONSOLE_LIVE, HACHI_CONSOLE_CODE and HACHI_CONSOLE_HACHI")
	}
	sec := &memSecrets{m: map[string]string{}}
	settings.Notifier = notify.New(notify.Options{Store: &notify.MemStore{}})
	defer func() { settings.Notifier = nil }()

	h := liveApp(t, sec, &MemConfig{}, "")
	h.tt.SetSize(winW, settingsH)
	h.until("pair page", h.hasText(pairHint))
	h.fill("服务器地址", server)
	h.fill("配对码", code)
	h.fill("设备名", "m46-admin")
	h.click("连接")
	h.untilFor(10*time.Second, "main window", func() bool { return h.state() == conn.Online && h.tt.HasText("已连接") })
	h.untilFor(5*time.Second, "projects", func() bool { return len(h.a.cur.projectList()) >= 2 })

	// 1. Projects: a new ingest key.
	h.a.Go("/settings")
	h.untilFor(5*time.Second, "projects tab", h.hasText("复制 DSN"))
	h.untilFor(5*time.Second, "keys", h.hasText("hachi_flutter 用它写分析事件；本来就公开，明文显示。"))
	h.click("新建 key")
	h.until("key dialog", h.hasText("创建 key"))
	keyName := fmt.Sprintf("m46-key-%d", time.Now().Unix()%100000)
	h.tt.Type(keyName)
	shot(t, h, "settings-key-new.png")
	h.click("创建 key")
	h.untilFor(5*time.Second, "the new key", func() bool { return h.tt.HasText(keyName) && !h.tt.HasText("创建 key") })
	shot(t, h, "settings-projects.png")
	out, err := exec.Command(bin, "admin", "key", "list").CombinedOutput()
	t.Logf("hachi admin key list:\n%s", out)
	if err != nil || !strings.Contains(string(out), keyName) {
		t.Fatalf("key list: %v", err)
	}

	// 2. Devices: a viewer pair code, redeemed with curl.
	h.click("设备")
	h.untilFor(5*time.Second, "devices", h.hasText("m46-admin"))
	h.click("新增设备")
	h.until("pair code form", h.hasText("生成配对码"))
	h.click("生成配对码")
	h.untilFor(5*time.Second, "pair code", h.hasText("复制配对码"))
	h.click("复制配对码")
	h.tt.Frame()
	pcode := strings.ReplaceAll(h.tt.Clipboard(), "-", "")
	h.click("复制配对链接")
	h.tt.Frame()
	link := h.tt.Clipboard()
	t.Logf("pair code %s, link %s", pcode, link)
	if len(pcode) != 8 || !strings.HasPrefix(link, "hachi://pair?code="+pcode+"&server=") {
		t.Fatalf("code %q link %q", pcode, link)
	}
	shot(t, h, "settings-pair-code.png")
	body := fmt.Sprintf(`{"code":%q,"device_name":"m46-viewer"}`, pcode)
	out, err = exec.Command("curl", "-s", "-X", "POST", "-H", "Content-Type: application/json", "--data-binary", body, server+api.PathPair).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	var paired api.PairResponse
	if err := json.Unmarshal(out, &paired); err != nil || paired.Token == "" {
		t.Fatalf("curl POST /v1/console/pair: %v %s", err, out)
	}
	t.Logf("curl POST /v1/console/pair → device %d %q role %s, token %s…", paired.Device.ID, paired.Device.Name, paired.Device.Role, paired.Token[:10])
	h.click("完成")
	h.untilFor(5*time.Second, "the viewer device", h.hasText("m46-viewer"))
	shot(t, h, "settings-devices.png")

	// 3. The viewer's settings page: management is not offered.
	vsec := &memSecrets{m: map[string]string{conn.TokenKey(server): paired.Token}}
	v := liveApp(t, vsec, &MemConfig{C: Config{Server: server}}, "")
	v.tt.SetSize(winW, settingsH)
	v.untilFor(10*time.Second, "viewer online", func() bool { return v.state() == conn.Online && v.tt.HasText("viewer") })
	v.a.Go("/settings")
	v.untilFor(5*time.Second, "viewer projects", v.hasText("ingest key 需要 admin 设备"))
	if v.tt.HasText("新建项目") || v.tt.HasText("保存设置") || v.tt.HasText("新建 key") {
		t.Error("a viewer sees management actions")
	}
	shot(t, v, "settings-viewer-projects.png")
	v.click("设备")
	v.until("viewer devices", v.hasText("设备管理需要 admin 设备"))
	shot(t, v, "settings-viewer-devices.png")

	// 4. Revoke the viewer device; its token then gets 401.
	h.click("吊销 m46-viewer")
	h.until("revoke alert", h.hasText("吊销「m46-viewer」？"))
	shot(t, h, "settings-revoke-confirm.png")
	h.tt.Key(0, ui.KeyEnter)
	h.untilFor(5*time.Second, "revoked", h.hasText("已吊销 m46-viewer"))
	status := 0
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest("GET", server+api.PathMe, nil)
		req.Header.Set("Authorization", "Bearer "+paired.Token)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			status = resp.StatusCode
			resp.Body.Close()
			if status == 401 {
				break
			}
		}
		time.Sleep(2 * time.Second)
	}
	t.Logf("GET /v1/me with the revoked device token → %d", status)
	if status != 401 {
		t.Fatalf("revoked device: /v1/me %d", status)
	}

	// 5. Tokens: a CLI token, its secret only in the dialog, then revoked.
	h.click("Token")
	h.untilFor(5*time.Second, "tokens", h.hasText("新建 token"))
	h.click("新建 token")
	h.until("token form", h.hasText("创建"))
	tokName := fmt.Sprintf("m46-cli-%d", time.Now().Unix()%100000)
	h.tt.Type(tokName)
	h.click("创建")
	h.untilFor(5*time.Second, "secret", h.hasText("明文只显示这一次：现在复制并存好。关掉后再也看不到，丢了只能吊销重建。"))
	h.click("复制 token")
	h.tt.Frame()
	secret := h.tt.Clipboard()
	if !regexp.MustCompile(`^hk_cli_[0-9a-f]{64}$`).MatchString(secret) {
		t.Fatalf("copied %q", secret)
	}
	t.Logf("token secret shown once, copied %s…", secret[:12])
	shot(t, h, "settings-token-secret.png")
	h.click("我已保存")
	h.untilFor(5*time.Second, "token list", h.hasText(tokName))
	for _, s := range h.tt.Texts() {
		if strings.Contains(s, secret) || s == "token 明文" {
			t.Fatal("the secret shows after the dialog closed")
		}
	}
	shot(t, h, "settings-tokens.png")
	h.click("吊销 " + tokName)
	h.until("token revoke alert", h.hasText("吊销「"+tokName+"」？"))
	h.tt.Key(0, ui.KeyEnter)
	h.untilFor(5*time.Second, "token revoked", h.hasText("已吊销 "+tokName))
	shot(t, h, "settings-token-revoked.png")
	status = 0
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		req, _ := http.NewRequest("GET", server+api.PathMe, nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			status = resp.StatusCode
			resp.Body.Close()
			if status == 401 {
				break
			}
		}
	}
	t.Logf("GET /v1/me with the revoked CLI token → %d", status)
	if status != 401 {
		t.Fatalf("revoked token: /v1/me %d", status)
	}
	out, _ = exec.Command(bin, "admin", "token", "list").CombinedOutput()
	t.Logf("hachi admin token list:\n%s", out)

	// 6. The other tabs, and the dark overview.
	h.click("告警规则")
	h.untilFor(5*time.Second, "alerts", func() bool { return h.tt.HasText("新建规则") || h.tt.HasText("服务端尚未支持告警规则") })
	shot(t, h, "settings-alerts.png")
	h.click("摄入状态")
	h.untilFor(5*time.Second, "ingest", h.hasText("队列 analytics"))
	shot(t, h, "settings-ingest.png")
	h.click("连接")
	h.untilFor(5*time.Second, "about", h.hasText("新 issue 和回归时通知"))
	shot(t, h, "settings-connection.png")
	h.click("连接") // the tab keeps the focus: Home goes to 项目
	h.tt.Key(0, ui.KeyHome)
	h.until("projects again", h.hasText("复制 DSN"))
	h.a.SetAppearance(2)
	h.tt.Frame()
	shot(t, h, "settings-projects-dark.png")
	h.a.SetAppearance(0)

	// 7. The notifier polls the real server once.
	rec := &notify.Recorder{}
	n := notify.New(notify.Options{Store: &notify.MemStore{}, Sender: rec, Sources: h.a.NotifySources})
	sent, err := n.Poll(t.Context())
	t.Logf("notify poll: err=%v sent=%d state=%+v", err, len(sent), n.State(h.a.Conn().Status().Server))
	if err != nil && err != notify.ErrNoIssueAPI {
		t.Fatal(err)
	}
}
