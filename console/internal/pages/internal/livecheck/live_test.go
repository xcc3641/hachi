// Package livecheck drives the analytics pages headless against a real
// `hachi serve` (M4-4): the whole shell, the real conn and client, an
// in-memory keychain, frames rendered off screen. It is not a UI test
// suite; it is the card's end-to-end run, skipped unless pointed at a
// server:
//
//	HACHI_CONSOLE_LIVE=http://127.0.0.1:18148 \
//	HACHI_CONSOLE_CODE=<hachi admin pair --role admin> \
//	HACHI_CONSOLE_SHOTS=<dir> \
//	go test ./internal/pages/internal/livecheck -run TestAnalyticsLive -v
package livecheck

import (
	"bytes"
	"context"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/app"
	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/pages"
	"github.com/xcc3641/hachi/pkg/api"
)

const winW, winH = 1280, 900

type secrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *secrets) Get(k string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	if !ok {
		return nil, conn.ErrNoSecret
	}
	return []byte(v), nil
}
func (s *secrets) Set(k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = string(v)
	return nil
}
func (s *secrets) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, k)
	return nil
}

type harness struct {
	t   *testing.T
	a   *app.App
	tt  *ui.Tester
	mu  sync.Mutex
	q   []func()
	dir string
}

// step runs posted work, moves the clock 50 ms and draws.
func (h *harness) step() {
	h.mu.Lock()
	q := h.q
	h.q = nil
	h.mu.Unlock()
	for _, fn := range q {
		fn()
	}
	h.tt.Advance(50 * time.Millisecond)
	h.tt.Frame()
}

func (h *harness) until(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		h.step()
		if cond() {
			// Let the frames after the answer settle (layout widths
			// come from the frame before).
			for range 6 {
				h.step()
				time.Sleep(10 * time.Millisecond)
			}
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s; texts %q", what, h.tt.Texts())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// settle steps for d of real time (the debounce, requests in flight).
func (h *harness) settle(d time.Duration) {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		h.step()
		time.Sleep(20 * time.Millisecond)
	}
}

func (h *harness) has(s ...string) func() bool {
	return func() bool {
		for _, x := range s {
			if !h.tt.HasText(x) {
				return false
			}
		}
		return true
	}
}

func (h *harness) click(label string) {
	h.t.Helper()
	if err := h.tt.Click(label); err != nil {
		h.t.Fatalf("click %q: %v; texts %q", label, err, h.tt.Texts())
	}
	h.step()
}

// fill types into a field, replacing what is there; enter presses Return
// after (tokens), else Escape closes suggestions.
func (h *harness) fill(label, text string, enter bool) {
	h.t.Helper()
	h.click(label)
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Key(0, ui.KeyBackspace)
	if text != "" {
		h.tt.Type(text)
	}
	h.step()
	if enter {
		h.tt.Key(0, ui.KeyEnter)
	} else {
		h.tt.Key(0, ui.KeyEscape)
	}
	h.step()
}

// shot writes the frame at 2x, or 1.5x when 2x is over 400 KB.
func (h *harness) shot(name string) {
	h.t.Helper()
	if h.dir == "" {
		return
	}
	var buf bytes.Buffer
	for _, scale := range []float32{2, 1.5, 1.25} {
		h.tt.SetScale(scale)
		h.tt.Frame()
		buf.Reset()
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, h.tt.Image()); err != nil {
			h.t.Fatal(err)
		}
		if buf.Len() <= 400<<10 {
			break
		}
	}
	h.tt.SetScale(1)
	h.tt.Frame()
	if err := os.WriteFile(filepath.Join(h.dir, name), buf.Bytes(), 0o644); err != nil {
		h.t.Fatal(err)
	}
	h.t.Logf("shot %s (%d KB)", name, buf.Len()>>10)
}

// texts are the frame's texts that contain any of subs.
func (h *harness) texts(subs ...string) []string {
	var out []string
	for _, s := range h.tt.Texts() {
		for _, x := range subs {
			if strings.Contains(s, x) {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

func (h *harness) clipboardAfter(label string) string {
	h.t.Helper()
	h.click(label)
	h.step()
	clip := h.tt.Clipboard()
	h.tt.Advance(6 * time.Second) // the toast goes
	h.step()
	return clip
}

func TestAnalyticsLive(t *testing.T) {
	server, code := os.Getenv("HACHI_CONSOLE_LIVE"), os.Getenv("HACHI_CONSOLE_CODE")
	if server == "" || code == "" {
		t.Skip("set HACHI_CONSOLE_LIVE and HACHI_CONSOLE_CODE")
	}
	h := &harness{t: t, dir: os.Getenv("HACHI_CONSOLE_SHOTS")}
	if h.dir != "" {
		if err := os.MkdirAll(h.dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &app.MemConfig{}
	h.a = app.New(app.Options{Pages: pages.All, Home: pages.Home, Secrets: &secrets{m: map[string]string{}}, Config: cfg})
	h.a.SetPost(func(fn func()) {
		h.mu.Lock()
		h.q = append(h.q, fn)
		h.mu.Unlock()
	})
	h.tt = ui.NewTesterWith(h.a.View, winW, winH, ui.TesterOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.a.Start(ctx)
	if _, err := h.a.Conn().Pair(ctx, server, code, "m44"); err != nil {
		t.Fatal(err)
	}
	h.until("online", func() bool { return h.a.Conn().Status().State == conn.Online && h.tt.HasText("已连接") })
	cl := h.a.Conn().API()

	// 1. 概览.
	h.until("overview", h.has("今日", "事件 Top 10", "DEMO-1", "人崩溃", "摄入健康", "admin（全部）"))
	h.settle(time.Second)
	t.Logf("overview: %q", h.texts("活跃用户", "今日", "事件量", "新 issue", "回归", "▲", "▼", "人崩溃", "积压"))
	h.shot("analytics-overview-light.png")

	// 2. 趋势: two events, then by platform, then against last period.
	h.a.Go("/trends")
	h.until("trends", h.has("所有事件 · 事件数"))
	h.fill("选择事件", "app_open", true)
	h.tt.Type("export_done")
	h.tt.Key(0, ui.KeyEnter)
	h.until("two events", h.has("app_open、export_done · 事件数"))
	h.settle(800 * time.Millisecond)
	h.shot("analytics-trends-events-light.png")
	t.Logf("trends 2 events CSV:\n%s", h.clipboardAfter("复制为 CSV"))

	h.fill("按属性拆分", "platform", false)
	h.until("breakdown", h.has("按 platform 拆分"))
	h.settle(800 * time.Millisecond)
	h.shot("analytics-trends-breakdown-light.png")
	t.Logf("trends by platform CSV:\n%s", h.clipboardAfter("复制为 CSV"))

	h.fill("按属性拆分", "", false)
	h.click("上一周期对比")
	h.until("compare", func() bool { return !h.tt.HasText("按 platform 拆分") && h.tt.HasText("上一周期") })
	h.settle(800 * time.Millisecond)
	h.shot("analytics-trends-compare-light.png")
	h.a.SetAppearance(2)
	h.settle(300 * time.Millisecond)
	h.shot("analytics-trends-dark.png")
	h.a.SetAppearance(1)
	h.click("上一周期对比")

	// 2b. The filter bar: platform = ios, then person:plan = pro.
	h.fill("选择事件", "", false)
	h.tt.Key(0, ui.KeyBackspace) // the second token
	h.tt.Key(0, ui.KeyBackspace)
	h.fill("选择事件", "app_open", true)
	h.until("app_open only", h.has("app_open · 事件数"))
	h.settle(800 * time.Millisecond)
	t.Logf("app_open, no filter:\n%s", h.clipboardAfter("复制为 CSV"))
	h.click("添加过滤")
	h.fill("过滤属性 1", "platform", false)
	h.fill("过滤值 1", "ios", false)
	h.settle(1200 * time.Millisecond)
	t.Logf("app_open, platform = ios:\n%s", h.clipboardAfter("复制为 CSV"))
	h.click("添加过滤")
	h.fill("过滤属性 2", "person:plan", false)
	h.fill("过滤值 2", "pro", false)
	h.settle(1200 * time.Millisecond)
	h.shot("analytics-trends-filter-light.png")
	t.Logf("app_open, platform = ios, person:plan = pro:\n%s", h.clipboardAfter("复制为 CSV"))

	// 4. An illegal filter: the server's 400 in words, not a crash.
	h.fill("过滤属性 2", "a`b", false)
	h.until("error state", h.has("请求参数不对", "invalid_request"))
	t.Logf("illegal filter → %q", h.texts("请求参数不对", "invalid_request"))
	h.shot("analytics-trends-error-light.png")
	h.click("删除过滤 2")
	h.click("删除过滤 1")

	// 3. 漏斗, 3 steps.
	h.a.Go("/funnel")
	h.until("funnel", h.has("第 1 步"))
	h.fill("第 1 步事件", "app_open", false)
	h.fill("第 2 步事件", "export_start", false)
	h.click("＋ 添加步骤")
	h.fill("第 3 步事件", "export_done", false)
	h.until("funnel result", h.has("总转化", "3. export_done"))
	h.settle(500 * time.Millisecond)
	t.Logf("funnel: %q", h.texts("app_open", "export_", "%", "总转化"))
	h.shot("analytics-funnel-light.png")

	// 5. 留存 over 30 days.
	h.click("30 天")
	h.a.Go("/retention")
	h.until("retention", h.has("选一个起始事件"))
	h.fill("选择起始事件", "app_open", false)
	h.until("retention grid", h.has("加权平均", "按群组"))
	h.settle(500 * time.Millisecond)
	t.Logf("retention: %q", h.texts("加权平均", "%")[:min(40, len(h.texts("加权平均", "%")))])
	h.shot("analytics-retention-light.png")
	h.a.SetAppearance(2)
	h.settle(300 * time.Millisecond)
	h.shot("analytics-retention-dark.png")
	h.a.SetAppearance(1)
	h.click("7 天")

	// 6. 事件流: select a row, then scroll to the end for page 2.
	h.a.Go("/events")
	h.until("events", h.has("已加载 50 行"))
	r, ok := h.tt.Find("事件表")
	if !ok {
		t.Fatal("no table")
	}
	h.tt.ClickAt(r.X+60, r.Y+48)
	h.until("detail", h.has("复制 JSON", "事件 id"))
	h.shot("analytics-events-light.png")
	js := h.clipboardAfter("复制 JSON")
	t.Logf("selected row JSON: %s", strings.ReplaceAll(js, "\n", " "))
	h.click("关闭详情")
	h.tt.Scroll(r.X+200, r.Y+200, 0, 1600)
	h.until("page 2", h.has("已加载 100 行"))
	t.Logf("events after scrolling to the end once: %q", h.texts("已加载"))
	for i := 0; i < 60 && !h.tt.HasText("已到最早"); i++ {
		h.tt.Scroll(r.X+200, r.Y+200, 0, 3000)
		h.settle(100 * time.Millisecond)
	}
	h.until("the end", h.has("已到最早"))
	t.Logf("events scrolled to the oldest: %q", h.texts("已加载"))
	// The same two pages straight from the server: no id twice.
	to := time.Now()
	p1, err := cl.Events(ctx, api.EventsRequest{Filter: api.Filter{Project: "demo", FromMs: to.Add(-7 * 24 * time.Hour).UnixMilli(), ToMs: to.UnixMilli()}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := cl.Events(ctx, api.EventsRequest{Filter: api.Filter{Project: "demo", FromMs: to.Add(-7 * 24 * time.Hour).UnixMilli(), ToMs: to.UnixMilli()}, Limit: 50, Cursor: p1.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, e := range slices.Concat(p1.Events, p2.Events) {
		if ids[e.ID] {
			t.Errorf("event %s on both pages", e.ID)
		}
		ids[e.ID] = true
	}
	t.Logf("server pages 1+2: %d events, %d distinct", len(p1.Events)+len(p2.Events), len(ids))

	// $exception rows link to their issue.
	h.fill("选择事件", "$exception", true)
	h.until("exceptions", h.has("已加载 3 行"))
	h.tt.ClickAt(r.X+60, r.Y+48)
	h.until("exception detail", h.has("打开 issue DEMO-1"))
	h.shot("analytics-events-exception-light.png")
	h.click("关闭详情")
	h.fill("选择事件", "", false)
	h.tt.Key(0, ui.KeyBackspace)

	// 7. 用户 and one person's timeline.
	h.a.Go("/users")
	h.until("users", h.has("已加载"))
	h.settle(300 * time.Millisecond)
	t.Logf("users: %q", h.texts("已加载"))
	h.shot("analytics-users-light.png")
	h.a.Go("/users/user-004")
	h.until("timeline", h.has("DEMO-1", "崩溃", "画像属性", "来自匿名 id"))
	h.settle(300 * time.Millisecond)
	t.Logf("user-004: %q", h.texts("事件数", "崩溃数", "DEMO-1", "条"))
	h.shot("analytics-user-timeline-light.png")

	// Dark overview last.
	h.a.Go("/overview")
	h.a.SetAppearance(2)
	h.until("overview dark", h.has("今日", "事件 Top 10"))
	h.settle(500 * time.Millisecond)
	h.shot("analytics-overview-dark.png")
	h.a.SetAppearance(0)
}
