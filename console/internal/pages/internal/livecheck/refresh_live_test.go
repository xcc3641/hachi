package livecheck

import (
	"bytes"
	"context"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/app"
	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/pages"
)

// TestRefreshShotsLive draws the pages the console refresh is judged on,
// at 2x, against a real `hachi serve`: the overview light and dark, the
// issue list and the settings' project list. HACHI_CONSOLE_PREFIX names
// the files (refresh-after- by default). Same environment as
// TestAnalyticsLive; HACHI_CONSOLE_SOURCES picks the project (clipapp).
func TestRefreshShotsLive(t *testing.T) {
	server, code := os.Getenv("HACHI_CONSOLE_LIVE"), os.Getenv("HACHI_CONSOLE_CODE")
	if server == "" || code == "" {
		t.Skip("set HACHI_CONSOLE_LIVE and HACHI_CONSOLE_CODE")
	}
	project := os.Getenv("HACHI_CONSOLE_SOURCES")
	if project == "" {
		project = "clipapp"
	}
	prefix := os.Getenv("HACHI_CONSOLE_PREFIX")
	if prefix == "" {
		prefix = "refresh-after-"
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
	h.tt = ui.NewTesterWith(h.a.View, winW, winH, ui.TesterOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.a.Start(ctx)
	if _, err := h.a.Conn().Pair(ctx, server, code, "refresh-shots"); err != nil {
		t.Fatal(err)
	}
	h.until("online", func() bool { return h.a.Conn().Status().State == conn.Online })
	h.a.SetProject(project)
	h.a.SetAppearance(1)

	shot := func(name string) {
		t.Helper()
		if h.dir == "" {
			return
		}
		h.tt.SetScale(2)
		h.tt.Frame()
		var buf bytes.Buffer
		if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, h.tt.Image()); err != nil {
			t.Fatal(err)
		}
		h.tt.SetScale(1)
		h.tt.Frame()
		if err := os.WriteFile(filepath.Join(h.dir, prefix+name), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("shot %s%s (%d KB)", prefix, name, buf.Len()>>10)
	}

	h.a.Go("/overview")
	h.until("overview", h.has("事件量"))
	h.settle(4 * time.Second)
	shot("overview-light.png")

	h.a.SetAppearance(2)
	h.settle(time.Second)
	shot("overview-dark.png")
	h.a.SetAppearance(1)

	h.a.Go("/issues")
	h.until("issues", h.has("最近出现"))
	h.settle(3 * time.Second)
	shot("issues-light.png")

	h.a.Go("/settings")
	h.until("settings", h.has("notepad", "yak"))
	h.settle(3 * time.Second)
	shot("settings-projects-light.png")
}

// TestHomeLive is the 总览 page against a real `hachi serve`: the guide
// with nothing starred, then clipapp, yak and notepad starred from it
// (HACHI_CONSOLE_STARS overrides), light and dark. Same environment as
// TestRefreshShotsLive.
func TestHomeLive(t *testing.T) {
	server, code := os.Getenv("HACHI_CONSOLE_LIVE"), os.Getenv("HACHI_CONSOLE_CODE")
	if server == "" || code == "" {
		t.Skip("set HACHI_CONSOLE_LIVE and HACHI_CONSOLE_CODE")
	}
	stars := strings.Split(cmpOr(os.Getenv("HACHI_CONSOLE_STARS"), "clipapp,yak,notepad"), ",")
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
	h.tt = ui.NewTesterWith(h.a.View, winW, winH, ui.TesterOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.a.Start(ctx)
	if _, err := h.a.Conn().Pair(ctx, server, code, "refresh-shots"); err != nil {
		t.Fatal(err)
	}
	h.until("online", func() bool { return h.a.Conn().Status().State == conn.Online })
	h.a.SetAppearance(1)
	h.a.Go("/home")
	h.until("guide", h.has("还没有特别关注的项目"))
	h.settle(time.Second)
	h.shot("home-empty-light.png")
	// The first from the guide, the rest from 设置 → 项目.
	h.click("特别关注 " + stars[0])
	h.a.Go("/settings")
	h.until("settings", h.has(stars[1:]...))
	for _, s := range stars[1:] {
		h.click("特别关注 " + s)
	}
	h.a.Go("/home")
	h.until("cards", func() bool { return len(h.texts("今日")) >= len(stars) })
	h.settle(3 * time.Second)
	t.Logf("alerts: %q", h.texts("骤", "回归", "无崩溃用户率", "一切正常"))
	h.shot("home-light.png")
	h.a.SetAppearance(2)
	h.settle(time.Second)
	h.shot("home-dark.png")
	// A card's arrow opens the project's 概览.
	h.click("打开 " + stars[0] + " 的概览")
	h.until("overview", func() bool { return h.a.Router().Path() == "/overview" })
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
