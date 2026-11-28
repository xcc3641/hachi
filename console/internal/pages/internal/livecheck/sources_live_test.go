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

// TestSourcesLive is D33's end-to-end run of the source switcher against a
// real `hachi serve` whose project HACHI_CONSOLE_SOURCES (default clipapp)
// has an App and a Web source: the overview on App (the default), 全部 (one
// card per source, never a sum) and Web, the trends page on Web, and the
// settings' source cards. Same environment as TestAnalyticsLive.
func TestSourcesLive(t *testing.T) {
	server, code := os.Getenv("HACHI_CONSOLE_LIVE"), os.Getenv("HACHI_CONSOLE_CODE")
	if server == "" || code == "" {
		t.Skip("set HACHI_CONSOLE_LIVE and HACHI_CONSOLE_CODE")
	}
	project := os.Getenv("HACHI_CONSOLE_SOURCES")
	if project == "" {
		project = "clipapp"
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
	h.tt = ui.NewTesterWith(h.a.View, 1280, 900, ui.TesterOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.a.Start(ctx)
	if _, err := h.a.Conn().Pair(ctx, server, code, "d32"); err != nil {
		t.Fatal(err)
	}
	h.until("online", func() bool { return h.a.Conn().Status().State == conn.Online && h.tt.HasText("已连接") })
	h.a.SetProject(project)
	h.a.SetAppearance(1)

	// 1. Overview, App by default: one 活跃用户 card, the crash blocks.
	h.a.Go("/overview")
	h.until("overview app", h.has("来源", "全部", "App", "Web", "无崩溃用户率 · 最新版本"))
	h.settle(2 * time.Second)
	t.Logf("app: %q", h.texts("活跃用户 · "))
	h.shot("sources-1-overview-app.png")

	// 2. 全部: a card per source, no total.
	h.click("全部")
	h.until("overview all", func() bool {
		return len(h.texts("活跃用户 · App · ")) > 0 && len(h.texts("活跃用户 · Web · ")) > 0
	})
	h.settle(2 * time.Second)
	t.Logf("all: %q", h.texts("活跃用户 · "))
	h.shot("sources-2-overview-all.png")

	// 3. Web: the site's visitors, no crash blocks.
	h.click("Web")
	h.until("overview web", func() bool { return !h.tt.HasText("无崩溃用户率 · 最新版本") && len(h.texts("活跃用户 · App · ")) == 0 })
	h.settle(2 * time.Second)
	t.Logf("web: %q", h.texts("活跃用户 · "))
	h.shot("sources-3-overview-web.png")

	// 4. Trends keeps its own source: App until switched.
	h.a.Go("/trends")
	h.until("trends", h.has("来源", "趋势图"))
	h.click("Web")
	h.settle(3 * time.Second)
	h.shot("sources-4-trends-web.png")

	// 4b. App variants (D34), when HACHI_CONSOLE_VARIANT names one (日文版):
	// the overview under App, then that variant.
	if label := os.Getenv("HACHI_CONSOLE_VARIANT"); label != "" {
		h.a.Go("/overview")
		h.until("overview", h.has("来源"))
		h.click("App")
		h.until("variants", h.has(label))
		h.click(label)
		h.settle(3 * time.Second)
		t.Logf("%s: %q", label, h.texts("活跃用户 · "))
		h.shot("sources-6-variant.png")
	}

	// 5. Settings: the project's sources, each with its keys.
	h.a.Go("/settings")
	h.until("settings", h.has("来源 · App", "来源 · Web"))
	h.settle(time.Second)
	h.shot("sources-5-settings.png")
}
