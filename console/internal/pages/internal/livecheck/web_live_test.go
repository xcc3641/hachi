package livecheck

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/app"
	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/pages"
)

// webStats is each stat card's title, value and change, from the frame's
// texts (the cards come first on the page).
func webStats(h *harness) []string {
	texts := h.tt.Texts()
	var out []string
	for _, title := range []string{"浏览量", "访客", "访问次数", "跳出率", "平均访问时长"} {
		for i, s := range texts {
			if s == title && i+2 < len(texts) {
				out = append(out, title+" "+texts[i+1]+" "+texts[i+2])
				break
			}
		}
	}
	return out
}

// TestWebLive is M7-4's end-to-end run of the 网站 page against a real
// `hachi serve` with a seeded website project (HACHI_CONSOLE_WEB, default
// site-demo) and one without web data (HACHI_CONSOLE_NOWEB, default
// app-only). Same environment as TestAnalyticsLive; the window is tall so
// one shot holds the whole page.
func TestWebLive(t *testing.T) {
	server, code := os.Getenv("HACHI_CONSOLE_LIVE"), os.Getenv("HACHI_CONSOLE_CODE")
	if server == "" || code == "" {
		t.Skip("set HACHI_CONSOLE_LIVE and HACHI_CONSOLE_CODE")
	}
	site, noWeb := os.Getenv("HACHI_CONSOLE_WEB"), os.Getenv("HACHI_CONSOLE_NOWEB")
	if site == "" {
		site = "site-demo"
	}
	if noWeb == "" {
		noWeb = "app-only"
	}
	h := &harness{t: t, dir: os.Getenv("HACHI_CONSOLE_SHOTS")}
	if h.dir != "" {
		if err := os.MkdirAll(h.dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.a = app.New(app.Options{Pages: pages.All, Home: pages.Home, Secrets: &secrets{m: map[string]string{}}, Config: &app.MemConfig{}})
	h.a.SetPost(func(fn func()) {
		h.mu.Lock()
		h.q = append(h.q, fn)
		h.mu.Unlock()
	})
	h.tt = ui.NewTesterWith(h.a.View, 1280, 1760, ui.TesterOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.a.Start(ctx)
	if _, err := h.a.Conn().Pair(ctx, server, code, "m74"); err != nil {
		t.Fatal(err)
	}
	h.until("online", func() bool { return h.a.Conn().Status().State == conn.Online && h.tt.HasText("已连接") })
	h.a.SetProject(site)
	h.a.SetAppearance(1)

	// 1. The whole page.
	h.a.Go("/web")
	h.until("web", h.has("浏览量", "跳出率", "平均访问时长", "页面", "直接访问"))
	h.settle(time.Second)
	t.Logf("web stats: %q", webStats(h))
	t.Logf("pages CSV:\n%s", h.clipboardAfter("复制 页面 CSV"))
	h.shot("web-overview-light.png")

	// 2. Filter by the first page, then take it off.
	h.click("过滤 页面 /")
	h.until("chip", h.has("页面 = /"))
	h.settle(time.Second)
	t.Logf("web stats, path = /: %q", webStats(h))
	t.Logf("pages CSV, path = /:\n%s", h.clipboardAfter("复制 页面 CSV"))
	h.shot("web-filter-light.png")
	h.click("移除过滤 页面 = /")
	h.until("chip gone", func() bool { return !h.tt.HasText("页面 = /") })
	h.settle(time.Second)
	t.Logf("web stats, chip removed: %q", webStats(h))

	// 3. UTM tabs, countries, devices; then dark.
	h.click("活动")
	h.until("utm campaign", h.has("launch", "bf2026"))
	h.settle(300 * time.Millisecond)
	t.Logf("utm campaign CSV:\n%s", h.clipboardAfter("复制 UTM CSV"))
	t.Logf("countries CSV:\n%s", h.clipboardAfter("复制 国家/地区 CSV"))
	t.Logf("devices CSV:\n%s", h.clipboardAfter("复制 设备 CSV"))
	h.shot("web-utm-campaign-light.png")
	h.a.SetAppearance(2)
	h.settle(500 * time.Millisecond)
	h.shot("web-overview-dark.png")
	h.a.SetAppearance(1)

	// 4. A project without web data.
	h.a.SetProject(noWeb)
	h.until("empty", h.has("这个项目还没有网站数据"))
	h.settle(300 * time.Millisecond)
	t.Logf("empty: %q", h.texts("script.js"))
	h.shot("web-empty-light.png")
	h.a.SetAppearance(0)
}
