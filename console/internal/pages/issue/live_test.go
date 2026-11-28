package issue_test

// TestLive drives the crash pages headless against a real `hachi serve`
// through the real shell, conn and pkg/api/client (M4-5 acceptance): the
// issue list and its filters, the issue detail (stack, folding, drag
// select + copy, Markdown, breadcrumbs / tags / contexts, an attachment,
// the user timeline), resolve in the next release and unresolve (checked
// with the hachi CLI), a viewer without the actions, and the releases
// page. Frames are written to HACHI_M45_SHOTS.
//
//	HACHI_M45_LIVE=http://127.0.0.1:18145 \
//	HACHI_M45_ADMIN=<hachi admin pair --role admin> HACHI_M45_VIEWER=<… --role viewer> \
//	HACHI_M45_HACHI=<hachi binary; HACHI_URL / HACHI_TOKEN set for it> \
//	HACHI_M45_SHOTS=<dir> go test ./internal/pages/issue -run TestLive -v

import (
	"context"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/app"
	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/pages"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

type secrets struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (s *secrets) Get(k string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.m[k]; ok {
		return v, nil
	}
	return nil, conn.ErrNoSecret
}

func (s *secrets) Set(k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}

func (s *secrets) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, k)
	return nil
}

type harness struct {
	t  *testing.T
	a  *app.App
	tt *ui.Tester
	mu sync.Mutex
	q  []func()
}

// start pairs with code and opens the app on the demo project.
func start(t *testing.T, server, code, name string) *harness {
	t.Helper()
	ctx := context.Background()
	pr, err := client.New(server, "", client.Options{}).Pair(ctx, api.PairRequest{Code: code, DeviceName: name})
	if err != nil {
		t.Fatalf("pair %s: %v", name, err)
	}
	sec := &secrets{m: map[string][]byte{conn.TokenKey(server): []byte(pr.Token)}}
	cfg := &app.MemConfig{C: app.Config{Server: server, Project: "demo"}}
	h := &harness{t: t}
	h.a = app.New(app.Options{Pages: pages.All, Home: pages.Home, Secrets: sec, Config: cfg})
	h.a.SetPost(func(fn func()) {
		h.mu.Lock()
		h.q = append(h.q, fn)
		h.mu.Unlock()
	})
	h.tt = ui.NewTesterWith(h.a.View, 1280, 820, ui.TesterOptions{})
	c, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	h.a.Start(c)
	h.until(10*time.Second, "online", func() bool { return h.a.Conn().Status().State == conn.Online })
	return h
}

func (h *harness) until(d time.Duration, what string, cond func() bool) {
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

func (h *harness) text(s string) func() bool { return func() bool { return h.tt.HasText(s) } }

func (h *harness) wait(s string) { h.t.Helper(); h.until(10*time.Second, s, h.text(s)) }

func (h *harness) click(label string) {
	h.t.Helper()
	if err := h.tt.Click(label); err != nil {
		h.t.Fatalf("click %q: %v; texts %q", label, err, h.tt.Texts())
	}
	h.tt.Frame()
}

// settle runs the queue a few frames, for a request that may come back.
func (h *harness) settle() {
	until := time.Now().Add(400 * time.Millisecond)
	h.until(2*time.Second, "settle", func() bool { return time.Now().After(until) })
}

func (h *harness) shot(name string) {
	h.t.Helper()
	dir := os.Getenv("HACHI_M45_SHOTS")
	if dir == "" {
		return
	}
	h.tt.Frame()
	h.tt.SetScale(1.5)
	defer h.tt.SetScale(1)
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(f, h.tt.Image()); err != nil {
		h.t.Fatal(err)
	}
}

func cli(t *testing.T, args ...string) string {
	t.Helper()
	bin := os.Getenv("HACHI_M45_HACHI")
	if bin == "" {
		return "(HACHI_M45_HACHI not set)"
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("hachi %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestLive(t *testing.T) {
	server, admin, viewer := os.Getenv("HACHI_M45_LIVE"), os.Getenv("HACHI_M45_ADMIN"), os.Getenv("HACHI_M45_VIEWER")
	if server == "" || admin == "" || viewer == "" {
		t.Skip("set HACHI_M45_LIVE, HACHI_M45_ADMIN and HACHI_M45_VIEWER")
	}
	cli(t, "issues", "unresolve", "DEMO-2") // a failed run may have left it resolved
	h := start(t, server, admin, "m45-admin")

	// 1. The list: unresolved (regressions included) by default.
	h.a.Go("/issues")
	h.wait("DEMO-1")
	h.wait("回归")
	if h.tt.HasText("DEMO-3") {
		t.Error("resolved DEMO-3 in the default list")
	}
	t.Logf("list (default): DEMO-1 regressed shown, DEMO-3 (resolved) hidden; %s", strings.Join(rowIDs(h), " "))
	h.shot("m45-1-list-light")
	h.click("已解决")
	h.until(10*time.Second, "resolved list", func() bool { return h.tt.HasText("DEMO-3") && !h.tt.HasText("DEMO-2") })
	t.Logf("list (已解决): %s", strings.Join(rowIDs(h), " "))
	h.shot("m45-1-list-resolved")
	h.click("未解决")
	h.wait("DEMO-2")
	h.click("搜索 issue")
	h.tt.Type("coupon")
	h.tt.Advance(time.Second) // the debounce runs on the frame clock
	h.until(10*time.Second, "search", func() bool { return h.tt.HasText("DEMO-2") && !h.tt.HasText("DEMO-1") })
	t.Logf("search %q: %s", "coupon", strings.Join(rowIDs(h), " "))
	h.shot("m45-1-list-search")
	h.click("搜索 issue")
	h.tt.Key(ui.Cmd, ui.KeyA)
	h.tt.Key(0, ui.KeyBackspace)
	h.tt.Advance(time.Second)
	h.wait("DEMO-1")
	h.a.SetAppearance(2)
	h.settle()
	h.shot("m45-5-list-dark")
	h.a.SetAppearance(1)

	// 2. The detail of DEMO-1: the stack, all frames, a run opened.
	h.a.Go("/issues/DEMO-1")
	h.wait("PaymentValidator.validateAmount")
	h.wait("lib/main.dart:11:7")
	h.click("全部帧")
	h.until(10*time.Second, "folded runs", func() bool { return anyText(h, "个系统帧") })
	h.shot("m45-2-stack")
	runs := 0
	for _, s := range h.tt.Texts() {
		if strings.Contains(s, "个系统帧") && strings.HasPrefix(s, "▸") {
			runs++
		}
	}
	first := firstText(h, "▸")
	h.click(first)
	h.until(5*time.Second, "an open run", func() bool { return anyText(h, "▾") })
	t.Logf("stack: %d folded runs of system frames; opened %q", runs, first)
	h.shot("m45-2-stack-open")

	// Drag over two in-app frames, ⌘C: the clipboard has their text.
	a, ok1 := h.tt.Find("PaymentValidator.validateAmount")
	b, ok2 := h.tt.Find("CheckoutService.submitOrder")
	if !ok1 || !ok2 {
		t.Fatal("frames not found")
	}
	h.tt.Press(a.X+1, a.Y+a.H/2)
	h.tt.Move(a.X+40, a.Y+a.H/2)
	h.tt.Move(b.X+b.W-1, b.Y+b.H/2)
	h.tt.Release(b.X+b.W-1, b.Y+b.H/2)
	h.tt.Frame()
	h.tt.Key(ui.Cmd, ui.KeyC)
	h.tt.Frame()
	sel := h.tt.Clipboard()
	if !strings.Contains(sel, "PaymentValidator.validateAmount") || !strings.Contains(sel, "CheckoutService.submitOrder") {
		t.Errorf("drag + ⌘C copied %q", sel)
	}
	t.Logf("drag select + ⌘C → clipboard %q", sel)
	h.shot("m45-2-stack-selected")
	h.click("复制为 Markdown")
	h.settle()
	md := h.tt.Clipboard()
	if !strings.HasPrefix(md, "### DEMO-1") || !strings.Contains(md, "PaymentValidator.validateAmount") {
		t.Errorf("markdown %q", md)
	}
	if dir := os.Getenv("HACHI_M45_SHOTS"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "m45-markdown.txt"), []byte(md), 0o644)
	}
	t.Logf("复制为 Markdown: %d bytes, first line %q", len(md), strings.SplitN(md, "\n", 2)[0])

	// Breadcrumbs, tags, contexts.
	h.click("面包屑 · Tags · Contexts")
	h.wait("distinct_id")
	h.wait("app.lifecycle")
	h.click("复制 tag event.origin")
	h.settle()
	if got := h.tt.Clipboard(); got != "flutter" {
		t.Errorf("tag copy %q", got)
	}
	h.shot("m45-2-detail")

	// The text attachment, inline: on the event before the regression.
	h.click("附件")
	h.wait("这个事件没有附件")
	h.click("下一条")
	h.until(10*time.Second, "the second event", func() bool { return anyText(h, "第 2 / 5 条") })
	h.wait("diagnostics.txt")
	t.Logf("event switcher: %s", firstText(h, "第 2 / 5 条"))
	h.click("查看")
	h.until(10*time.Second, "attachment text", func() bool { return anyText(h, "hachi demo diagnostics") })
	h.shot("m45-2-attachment")

	// The user before the crash (X1).
	h.click("用户时间线")
	h.until(10*time.Second, "timeline", func() bool {
		return h.tt.HasText("payment_submit") || h.tt.HasText("用户时间线暂不可用（服务端还没有这个接口）")
	})
	h.shot("m45-2-timeline")
	h.click("历史")
	h.wait("回归")
	h.shot("m45-2-history")
	h.click("堆栈")
	h.a.SetAppearance(2)
	h.settle()
	h.shot("m45-5-issue-dark")
	h.a.SetAppearance(1)

	// 3. Resolve DEMO-2 in the next release, then unresolve.
	h.a.Go("/issues/DEMO-2")
	h.wait("CheckoutRejectedException")
	h.click("解决")
	if err := h.tt.ChooseMenuItem("下个版本解决"); err != nil {
		t.Fatalf("menu: %v (%q)", err, h.tt.Menu())
	}
	h.until(10*time.Second, "resolved next", func() bool {
		_, ok := h.tt.Find("取消解决")
		return ok && h.tt.HasText("已解决（下个版本）")
	})
	t.Logf("after 下个版本解决: hachi issues show DEMO-2 →\n%s", head(cli(t, "issues", "show", "DEMO-2"), 6))
	h.shot("m45-3-resolved-next")
	h.click("取消解决")
	h.until(10*time.Second, "unresolved", func() bool { _, ok := h.tt.Find("忽略"); return ok })
	t.Logf("after 取消解决: hachi issues show DEMO-2 →\n%s", head(cli(t, "issues", "show", "DEMO-2"), 6))

	// 4. Releases: one with every debug file, one missing.
	h.a.Go("/releases")
	h.wait("tide 1.4.1+22")
	h.wait("缺 1 个")
	h.wait("齐")
	tide, ok := h.tt.Find("com.acme.tide@1.4.1+22")
	if !ok {
		t.Fatal("no tide 2.6.1 row")
	}
	h.tt.ClickAt(tide.X+tide.W+200, tide.Y+tide.H/2) // its 首个事件 cell: selects the row
	h.tt.Frame()
	h.until(5*time.Second, "missing list", h.text("任何类型都没上传"))
	h.shot("m45-4-releases")
	h.click("看这个版本的 issue")
	h.until(10*time.Second, "issues of the release", func() bool { return h.tt.HasText("DEMO-4") && !h.tt.HasText("DEMO-1") })
	t.Logf("releases → issues of com.acme.tide@1.4.1+22: %s", strings.Join(rowIDs(h), " "))

	// A crash of the release without debug files: addresses and 缺符号.
	h.a.Go("/issues/DEMO-7")
	h.wait("StateError: Bad state: checkout total mismatch #3 (cents=-3)")
	h.until(30*time.Second, "the event (re-symbolicated on read)", h.text("全部帧"))
	h.click("全部帧")
	h.until(5*time.Second, "a folded run", func() bool { return anyText(h, "▸") })
	h.click(firstText(h, "▸")) // frames without symbols are not in-app: all folded
	h.until(10*time.Second, "frames without symbols", func() bool { return h.tt.HasText("缺符号") && anyText(h, "缺 1 个符号文件") })
	t.Logf("DEMO-7: %s", firstText(h, "缺 1 个符号文件"))
	h.shot("m45-2-stack-missing")

	// 3b. A viewer: no actions.
	v := start(t, server, viewer, "m45-viewer")
	v.a.Go("/issues/DEMO-2")
	v.wait("CheckoutRejectedException")
	v.settle()
	for _, s := range []string{"解决", "忽略", "取消解决"} {
		if _, ok := v.tt.Find(s); ok {
			t.Errorf("viewer sees %q", s)
		}
	}
	v.shot("m45-3-viewer")
	v.a.Go("/issues")
	v.wait("DEMO-1")
	if anyText(v, "勾选") {
		t.Error("viewer sees the bulk actions")
	}
	t.Log("viewer: no 解决 / 忽略 / 取消解决, no bulk bar")
}

func rowIDs(h *harness) []string {
	var out []string
	for _, s := range h.tt.Texts() {
		if strings.HasPrefix(s, "DEMO-") && len(s) <= 7 {
			out = append(out, s)
		}
	}
	return out
}

func anyText(h *harness, sub string) bool { return firstText(h, sub) != "" }

func firstText(h *harness, sub string) string {
	for _, s := range h.tt.Texts() {
		if strings.Contains(s, sub) {
			return s
		}
	}
	return ""
}

func head(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}
