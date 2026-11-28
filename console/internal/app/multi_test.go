package app

// Two fake hachis in one window: the old single-server config migrates
// and stays connected, a pair link adds the second without touching the
// first, each keeps its project, a 401 on one leaves the other, deep
// links switch by ?server=, and deleting forgets the token. Flows over
// real HTTP, no pixels.

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/pages"
	"github.com/xcc3641/hachi/console/internal/servers"
)

func TestMultiServer(t *testing.T) {
	fa, fb := &fake{}, &fake{code: testCode}
	sa, sb := httptest.NewServer(fa), httptest.NewServer(fb)
	t.Cleanup(sa.Close)
	t.Cleanup(sb.Close)
	h := &harness{t: t, f: fa, srv: sa, sec: &memSecrets{m: map[string]string{conn.TokenKey(sa.URL): testToken}}, cfg: &MemConfig{}}
	h.cfg.C = Config{Server: sa.URL, Project: "clipapp"} // the M4 config
	h.a = New(Options{Pages: pages.All, Home: pages.Home, Secrets: h.sec, Config: h.cfg})
	h.a.SetPost(func(fn func()) {
		h.mu.Lock()
		h.q = append(h.q, fn)
		h.mu.Unlock()
	})
	h.tt = ui.NewTesterWith(h.a.View, winW, winH, ui.TesterOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.a.Start(ctx)

	// 1. Migrated: A current, online, its project kept, no pair page.
	sawPair := false
	h.until("A online", func() bool {
		sawPair = sawPair || h.tt.HasText(pairHint)
		return h.state() == conn.Online && h.tt.HasText("已连接")
	})
	h.until("A projects", func() bool { return len(h.a.cur.projectList()) == 2 })
	idA := h.a.cur.id
	if sawPair || h.a.cur.project != "clipapp" || h.cfg.C.Server != "" || len(h.cfg.C.Servers) != 3 {
		t.Fatalf("migration: pair page %v, project %q, config %+v", sawPair, h.a.cur.project, h.cfg.C)
	}

	// 2. A pair link for B: added, its pair page with the code; A untouched.
	h.a.OpenURL("hachi://pair?server=" + sb.URL + "&code=k7qx-4m9p")
	h.until("B pair page", h.hasText("连接 "+conn.HostOf(sb.URL)))
	idB := h.a.cur.id
	if v, _ := h.tt.AccessByRole(ui.RoleTextField, "配对码"); v.Value != testCode {
		t.Errorf("code %q", v.Value)
	}
	h.click("连接")
	h.until("B online", func() bool { return h.state() == conn.Online && h.tt.HasText("已连接") })
	if st := h.a.Session(idA).Status(); st.State != conn.Online {
		t.Fatalf("A after pairing B: %+v", st)
	}
	if _, err := h.sec.Get(conn.TokenKey(sa.URL)); err != nil {
		t.Fatal("A's token went")
	}

	// 3. Each keeps its project; production is marked 线上 in the switcher,
	// with no band (D33).
	h.until("B projects", func() bool { return len(h.a.cur.projectList()) == 2 })
	h.a.SetProject("demo")
	(serversAPI{h.a}).SetEnv(idB, servers.Production)
	h.until("线上 mark", func() bool { return h.tt.HasText("线上") && !h.tt.HasText("线上 · "+conn.HostOf(sb.URL)) })
	h.a.Switch(idA)
	h.until("A again", func() bool { return h.a.cur.project == "clipapp" && !h.tt.HasText("线上") })
	h.a.Switch(idB)
	h.until("B again", func() bool { return h.a.cur.project == "demo" })

	// 4. Deep links: ?server= switches; unknown offers to add.
	h.a.Switch(idA)
	h.a.OpenURL("hachi://issue/DEMO-1?server=" + sb.URL)
	h.until("issue on B", func() bool { return h.a.cur.id == idB && h.a.cur.router.Path() == "/issues/DEMO-1" })
	h.a.OpenURL("hachi://issue/DEMO-2")
	h.until("issue on the current one", func() bool { return h.a.cur.id == idB && h.a.cur.router.Path() == "/issues/DEMO-2" })
	h.a.OpenURL("hachi://issue/DEMO-3?server=https://nope.example.com")
	h.until("unknown server", h.hasText("添加这台服务器"))
	h.click("关闭")

	// 5. B revoked while A shows: B unpaired, A untouched, no pair page.
	h.a.Switch(idA)
	fb.mu.Lock()
	fb.revoked = true
	fb.mu.Unlock()
	h.a.sess[idB].probe()
	h.until("B revoked", func() bool { return h.a.Session(idB).Status().State == conn.Revoked })
	h.until("A main window", func() bool { return h.tt.HasText("已连接") && !h.tt.HasText(pairHint) })
	if h.a.Session(idA).Status().State != conn.Online {
		t.Fatal("A left")
	}
	h.a.Switch(idB)
	h.until("B's pair page", h.hasText("这台设备已被吊销（或凭据已失效），向管理员要一个新的配对码重新配对。"))

	// 6. Notify sees both, labeled; only online ones get a client.
	srcs := h.a.NotifySources()
	online := 0
	for _, s := range srcs {
		if s.Client != nil {
			online++
		}
	}
	if len(srcs) != 4 || online != 1 {
		t.Errorf("sources %d, online %d", len(srcs), online)
	}

	// 7. Delete A (an admin: revokes itself), the current one moves on.
	h.a.Switch(idA)
	if err := (serversAPI{h.a}).Remove(idA); err != nil {
		t.Fatal(err)
	}
	h.until("A's token gone", func() bool { _, err := h.sec.Get(conn.TokenKey(sa.URL)); return err != nil })
	fa.mu.Lock()
	revoked := fa.revoked
	fa.mu.Unlock()
	if !revoked || h.cfg.C.ByID(idA) != nil || h.a.cur.id == idA {
		t.Errorf("after delete: revoked %v, current %s", revoked, h.a.cur.id)
	}
}
