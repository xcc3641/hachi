// Package app is the console's shell: the state of the window (the list
// of servers and a session per server: its connection, project, time
// range and router), the start-up flow, deep links, and the frame around
// the pages (sidebar, top bar with the server, project and source switchers,
// banners). desktop.go wires it to mygo.
package app

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/notify"
	"github.com/xcc3641/hachi/console/internal/pages/pair"
	"github.com/xcc3641/hachi/console/internal/servers"
	"github.com/xcc3641/hachi/console/internal/style"
)

// DefaultTZ is the query tz until /v1/server tells (D7).
const DefaultTZ = "Asia/Tokyo"

// BackgroundEvery is how many heartbeats pass between probes of the
// servers that are not shown (the shown one is probed every heartbeat).
const BackgroundEvery = 4

// Options of an App.
type Options struct {
	Pages   nav.Registry
	Home    string // the first page, "/overview"
	Secrets conn.Secrets
	Config  ConfigStore
	// Transport under the API client; nil = the real network.
	Transport http.RoundTripper
	// Dev lists the pages of nav.GroupDev in the sidebar.
	Dev bool
}

// App is the state of the console window. Its methods are for the main
// thread, but Post, OpenURL's callers and NotifySources.
type App struct {
	opts  Options
	pages nav.Registry
	cfg   Config
	sess  map[string]*session // by server id
	cur   *session

	postMu sync.Mutex
	post   func(func())
	early  []func()

	started    bool
	refreshGen int
	frame      int
	now        time.Time

	toasts []string
	clips  []string

	unknown     string      // a deep link's ?server= the list lacks
	unknownLink *nav.Target // and the link, to open once it is added

	// The servers as the notifier and the heartbeat see them, off the
	// main thread.
	snapMu sync.Mutex
	snap   []snapEntry

	switcher switcherState
	palette  paletteState

	// OnStateChange, if set, hears every state change of the current
	// server's connection, as the menu enabling 断开连接.
	OnStateChange func(conn.State)
	// OnThemeChange, if set, syncs the native window appearance (macOS titlebar)
	// when the user changes ThemeMode.
	OnThemeChange func(style.ThemeMode)
	// SystemDark reports whether the OS is currently in dark appearance.
	SystemDark func() bool
}

type snapEntry struct {
	addr, name string
	notify     bool
	current    bool
	conn       *conn.Conn
}

// New makes the app; Start begins the connections.
func New(o Options) *App {
	if err := o.Pages.Check(); err != nil {
		panic(err)
	}
	if o.Home == "" {
		o.Home = "/" + o.Pages[0].ID
	}
	if o.Config == nil {
		o.Config = &MemConfig{}
	}
	a := &App{opts: o, pages: o.Pages, sess: map[string]*session{}}
	cfg, err := o.Config.Load()
	if err != nil {
		log.Printf("hachi-console: config: %v", err)
	}
	migrated := Migrate(cfg)
	a.cfg = migrated
	for _, srv := range a.cfg.Servers {
		a.sess[srv.ID] = a.newSession(srv)
	}
	a.cur = a.sess[a.cfg.Cur().ID]
	if cfg.Server != "" || !cfg.Seeded {
		a.saveConfig() // the migrated list replaces the old file
	} else {
		a.sync()
	}
	return a
}

// Conn is the current server's connection.
func (a *App) Conn() *conn.Conn { return a.cur.conn }

// Router is the current server's router.
func (a *App) Router() *ui.Router { return a.cur.router }

// Config is a copy of what is saved, for tests.
func (a *App) Config() Config { return a.cfg }

// ThemeMode returns the saved appearance preference (default ThemeLight).
func (a *App) ThemeMode() style.ThemeMode { return style.ParseThemeMode(a.cfg.Theme) }

// SetThemeMode updates and persists the appearance preference.
func (a *App) SetThemeMode(m style.ThemeMode) {
	m = style.ParseThemeMode(string(m))
	if a.ThemeMode() == m && a.cfg.Theme == string(m) {
		return
	}
	a.cfg.Theme = string(m)
	a.saveConfig()
	if a.OnThemeChange != nil {
		a.OnThemeChange(m)
	}
}

// ToggleDark flips between light and dark appearance (escaping system mode).
func (a *App) ToggleDark() {
	if a.isDark() {
		a.SetThemeMode(style.ThemeLight)
	} else {
		a.SetThemeMode(style.ThemeDark)
	}
}

func (a *App) isDark() bool {
	switch a.ThemeMode() {
	case style.ThemeDark:
		return true
	case style.ThemeSystem:
		return a.SystemDark != nil && a.SystemDark()
	default:
		return false
	}
}

func (a *App) activeTheme() *ui.Theme {
	if a.isDark() {
		return style.Dark()
	}
	return style.Light()
}

// Session is the connection of the server with id, nil for none.
func (a *App) Session(id string) *conn.Conn {
	if s := a.sess[id]; s != nil {
		return s.conn
	}
	return nil
}

// NotifySources is every server for notify: the online ones with their
// client, labeled when more than one is paired. Safe from any goroutine.
func (a *App) NotifySources() []notify.Source {
	a.snapMu.Lock()
	snap := append([]snapEntry(nil), a.snap...)
	a.snapMu.Unlock()
	paired := 0
	sts := make([]conn.Status, len(snap))
	for i, e := range snap {
		sts[i] = e.conn.Status()
		if sts[i].State.Paired() {
			paired++
		}
	}
	var out []notify.Source
	for i, e := range snap {
		src := notify.Source{Server: e.addr, Name: e.name, Label: paired > 1, On: e.notify}
		if sts[i].State == conn.Online {
			src.Client = e.conn.API()
		}
		out = append(out, src)
	}
	return out
}

// sync refreshes what other goroutines see of the list.
func (a *App) sync() {
	snap := make([]snapEntry, 0, len(a.cfg.Servers))
	for _, srv := range a.cfg.Servers {
		if s := a.sess[srv.ID]; s != nil {
			snap = append(snap, snapEntry{addr: srv.Addr, name: srv.Name, notify: srv.NotifyOn(), current: s == a.cur, conn: s.conn})
		}
	}
	a.snapMu.Lock()
	a.snap = snap
	a.snapMu.Unlock()
}

// SetPost sets how work gets back to the main thread (Window.Update),
// and runs what was posted before.
func (a *App) SetPost(post func(func())) {
	a.postMu.Lock()
	a.post = post
	early := a.early
	a.early = nil
	a.postMu.Unlock()
	for _, fn := range early {
		post(fn)
	}
}

// Post runs fn on the main thread and redraws; from any goroutine.
func (a *App) Post(fn func()) {
	a.postMu.Lock()
	p := a.post
	if p == nil {
		a.early = append(a.early, fn)
		a.postMu.Unlock()
		return
	}
	a.postMu.Unlock()
	p(fn)
}

// Start reads each server's token and probes /v1/me where there is one;
// the heartbeat runs until ctx ends: the current server every
// conn.Heartbeat, the others every BackgroundEvery heartbeats (the
// notifier asks them too).
func (a *App) Start(ctx context.Context) {
	a.started = true
	for _, srv := range a.cfg.Servers {
		a.sess[srv.ID].start()
	}
	go a.heartbeat(ctx)
}

func (a *App) heartbeat(ctx context.Context) {
	t := time.NewTicker(conn.Heartbeat)
	defer t.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		a.snapMu.Lock()
		snap := append([]snapEntry(nil), a.snap...)
		a.snapMu.Unlock()
		for _, e := range snap {
			if (e.current || n%BackgroundEvery == 0) && e.conn.Status().State.Paired() {
				_ = e.conn.Probe(ctx)
			}
		}
	}
}

func (a *App) saveConfig() {
	if err := a.opts.Config.Save(a.cfg); err != nil {
		log.Printf("hachi-console: save config: %v", err)
	}
	a.sync()
}

func (a *App) toast(msg string) { a.toasts = append(a.toasts, msg) }

// --- actions (menus, buttons, deep links) ---

// Go pushes a page of the current server.
func (a *App) Go(path string) { a.cur.Go(path) }

// Refresh reloads every page's requests and probes the connection.
func (a *App) Refresh() {
	a.refreshGen++
	a.cur.errBar = nil
	if a.cur.conn.Status().State.Paired() {
		a.cur.probe()
	}
}

// SetProject switches the current server's project.
func (a *App) SetProject(slug string) { a.cur.SetProject(slug) }

// Disconnect forgets the current server's device token (an admin device
// revokes itself first); its pair page shows, the others stay.
func (a *App) Disconnect() {
	c := a.cur.conn
	go func() {
		if err := c.Disconnect(context.Background()); err != nil {
			a.Post(func() { a.toast("已断开；服务端吊销失败：" + conn.Message(err)) })
		}
	}()
}

// OpenURL follows a hachi:// deep link. ?server= picks the server first
// (an unknown one offers to add it); without, the current one. A link
// opens now when that server is connected, after pairing otherwise.
// hachi://pair adds or finds its server and fills its pair page.
func (a *App) OpenURL(raw string) {
	t, err := a.pages.ParseLink(raw)
	if err != nil {
		log.Printf("hachi-console: %v", err)
		a.toast("打不开这个链接：" + raw)
		return
	}
	if t.Page.ID == pair.ID {
		a.openPair(t)
		return
	}
	s := a.cur
	if t.Server != "" {
		srv := a.cfg.Resolve(t.Server)
		if srv == nil {
			a.unknown, a.unknownLink = t.Server, &t
			a.toast("列表里没有服务器 " + t.Server)
			return
		}
		s = a.sess[srv.ID]
		a.Switch(srv.ID)
	}
	switch s.conn.Status().State {
	case conn.Online, conn.Offline:
		s.follow(t)
	default:
		s.pending = &t
	}
}

// openPair: the link's server, found in the list or added, shows its
// pair page with the code filled; the user clicks 连接 (it is not sent by
// itself: a link must not replace a working token unasked). The other
// servers are not touched.
func (a *App) openPair(t nav.Target) {
	s := a.cur
	if t.Server != "" {
		id, err := a.cfg.Add(t.Server, "")
		if err != nil {
			a.toast("配对链接里的地址不对：" + err.Error())
			return
		}
		s = a.ensureSession(id)
		a.Switch(id)
	}
	q := url.Values{}
	for k, v := range t.Query {
		q[k] = v
	}
	if it := s.item(); it != nil {
		q.Set("server", it.Addr)
	}
	s.pairQuery = q
	if s.conn.Status().State.Paired() {
		s.repair = true
	}
}

// ensureSession makes the session of a server just added to the list.
func (a *App) ensureSession(id string) *session {
	if s := a.sess[id]; s != nil {
		return s
	}
	s := a.newSession(*a.cfg.ByID(id))
	a.sess[id] = s
	if a.started {
		s.start()
	}
	a.saveConfig()
	return s
}

// closePopovers dismisses every open dropdown popover so two floating
// panels never stack on top of each other.
func (a *App) closePopovers() {
	a.switcher.open = false
	if a.cur != nil {
		a.cur.projOpen = false
		a.cur.scopeOpen = false
	}
}

// Switch shows another server, as it was left: its project, range and
// page. The one left keeps its connection; its pages stop.
func (a *App) Switch(id string) {
	s := a.sess[id]
	if s == nil || s == a.cur {
		return
	}
	a.closePopovers()
	a.palette.open = false
	a.cur = s
	a.cfg.Current = id
	a.saveConfig()
	if st := s.conn.Status(); st.State == conn.Offline {
		s.probe()
	}
	if a.OnStateChange != nil {
		a.OnStateChange(s.conn.Status().State)
	}
}

// moveAddr follows a pairing at another address than the entry's: the
// entry moves there (an entry already there is dropped), and the old
// address's token goes.
func (a *App) moveAddr(s *session, addr string) {
	it := s.item()
	old := it.Addr
	if dropped := a.cfg.SetAddr(s.id, addr); dropped != "" {
		if d := a.sess[dropped]; d != nil {
			d.reset()
			delete(a.sess, dropped)
		}
	}
	if a.cfg.ByAddr(old) == nil && a.opts.Secrets != nil {
		_ = a.opts.Secrets.Delete(conn.TokenKey(old))
	}
	a.saveConfig()
}

// --- the nav.Servers of every page ---

type serversAPI struct{ a *App }

var _ nav.Servers = serversAPI{}

func (x serversAPI) view(srv servers.Server) nav.ServerView {
	v := nav.ServerView{Server: srv}
	if s := x.a.sess[srv.ID]; s != nil {
		st := s.conn.Status()
		v.State, v.Me, v.Current = st.State, st.Me, s == x.a.cur
	}
	return v
}

func (x serversAPI) List() []nav.ServerView {
	out := make([]nav.ServerView, 0, len(x.a.cfg.Servers))
	for _, srv := range x.a.cfg.Servers {
		out = append(out, x.view(srv))
	}
	return out
}

func (x serversAPI) Current() nav.ServerView {
	if it := x.a.cur.item(); it != nil {
		return x.view(*it)
	}
	return nav.ServerView{}
}

func (x serversAPI) Switch(id string) { x.a.Switch(id) }

func (x serversAPI) Add(addr, name string) error {
	a := x.a
	norm, err := conn.NormalizeServer(addr)
	if err != nil {
		return err
	}
	had := a.cfg.ByAddr(norm) != nil
	id, err := a.cfg.Add(norm, name)
	if err != nil {
		return err
	}
	a.ensureSession(id)
	a.Switch(id)
	if had {
		a.toast("列表里已有这台：" + a.cfg.ByID(id).Name)
	}
	if a.unknownLink != nil {
		if srv := a.cfg.Resolve(a.unknown); srv != nil && srv.ID == id {
			a.sess[id].pending = a.unknownLink
		}
	}
	a.unknown, a.unknownLink = "", nil
	return nil
}

func (x serversAPI) Rename(id, name string) error {
	if err := x.a.cfg.Rename(id, name); err != nil {
		return err
	}
	x.a.saveConfig()
	return nil
}

func (x serversAPI) SetEnv(id string, e servers.Env) {
	x.a.cfg.SetEnv(id, e)
	x.a.saveConfig()
}

func (x serversAPI) SetNotify(id string, on bool) {
	x.a.cfg.SetNotify(id, on)
	x.a.saveConfig()
}

func (x serversAPI) Remove(id string) error {
	a := x.a
	s := a.sess[id]
	gone, err := a.cfg.Remove(id)
	if err != nil {
		return err
	}
	if s != nil {
		delete(a.sess, id)
		s.reset()
		c := s.conn
		go func() {
			// Forget the token; an admin device revokes itself first.
			if err := c.Disconnect(context.Background()); err != nil {
				a.Post(func() { a.toast("已删除 " + gone.Name + "；服务端吊销失败：" + conn.Message(err)) })
			}
		}()
	}
	if a.cur == s {
		a.cur = a.sess[a.cfg.Cur().ID]
		if a.OnStateChange != nil {
			a.OnStateChange(a.cur.conn.Status().State)
		}
	}
	a.saveConfig()
	a.toast("已删除服务器 " + gone.Name)
	return nil
}

func (x serversAPI) Repair(id string) {
	a := x.a
	s := a.sess[id]
	if s == nil {
		return
	}
	a.Switch(id)
	s.repair = s.conn.Status().State.Paired()
	s.pairQuery = nil
}

func (x serversAPI) CancelRepair() { x.a.cur.repair = false }

func (x serversAPI) Repairing() bool { return x.a.cur.repair }

// --- the view ---

// View builds the window.
func (a *App) View(c *ui.Context) {
	c.SetTheme(a.activeTheme())
	a.frame++
	a.now = c.Now()
	for _, s := range a.clips {
		c.WriteClipboard(s)
	}
	for _, s := range a.toasts {
		c.Toast(s)
	}
	a.clips, a.toasts = nil, nil

	for _, srv := range a.cfg.Servers {
		if s := a.sess[srv.ID]; s != nil {
			s.onState(s.conn.Status())
		}
	}
	s := a.cur
	st := s.conn.Status()
	a.handleShortcuts(c, st)
	t := c.Theme()
	ui.Column(c).Fill().Background(style.Canvas(t)).Children(func() {
		ui.Column(c.Key("server:" + s.id)).Grow(1).Children(func() {
			switch {
			case s.restoring, st.State == conn.Checking && !s.repair:
				s.splash(c)
			case st.State.Paired() && !s.repair:
				s.mainView(c, st)
			default:
				s.pairView(c)
			}
		})
	})
	a.addDialog(c)
	a.paletteDialog(c)
	for _, ss := range a.sess {
		ss.stopUnseen(a.frame)
	}
}

// unknownBar offers to add the server a deep link named.
func (a *App) unknownBar(c *ui.Context) {
	if a.unknown == "" {
		return
	}
	t := c.Theme()
	_, addrErr := conn.NormalizeServer(a.unknown)
	ui.Row(c.Key("banner-unknown")).Gap(8).Padding(8, style.S6).AlignItems(ui.Center).Background(t.Background).
		BorderWidth(0, 0, 1, 0).BorderColor(style.Hairline(t)).
		Transition(style.TransitionCollapse()).Children(func() {
		ui.Icon(c, kit.IconIssues).Size(kit.IconSM, kit.IconSM).TextColor(t.Warning).Shrink(0)
		ui.Text(c, "链接要打开的服务器 "+a.unknown+" 不在列表里").FontSize(12).TextColor(t.Text).Grow(1).Role(ui.RoleAlert)
		if addrErr == nil && ui.Button(c, "添加这台服务器").Clicked() {
			if err := (serversAPI{a}).Add(a.unknown, ""); err != nil {
				a.toast(err.Error())
			}
		}
		if ui.Button(c, "关闭").Clicked() {
			a.unknown, a.unknownLink = "", nil
		}
	})
}

// serverOf is the name shown with a page's toasts while more than one
// server is in the list, so a change is never taken for the other's.
func (a *App) serverOf(s *session) string {
	if len(a.cfg.Servers) < 2 {
		return ""
	}
	return s.name()
}
