package app

import (
	"context"
	"net/url"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/buildinfo"
	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/pages/pair"
	"github.com/xcc3641/hachi/console/internal/servers"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// session is one server of the list in the window: its connection, its
// router, its pages (so their loaded data is by server) and the project
// and time range chosen on it. Only the current one shows; the others
// keep their token and state, and their pages stop (requests canceled).
type session struct {
	a      *App
	id     string
	conn   *conn.Conn
	router *ui.Router

	shell     *instance
	projects  kit.Resource[[]api.Project]
	icons     kit.ProjectIcons
	projOpen  bool // the sidebar's project switcher is open
	scopeOpen bool // the top bar's source / variant filter popover is open
	server    kit.Resource[*api.ServerInfo]
	project  string
	sources  map[string]api.Source // chosen in the source switcher, by page ID
	variants map[string]string     // chosen App variant (D34), by page ID
	rng      nav.TimeRange
	tz       *time.Location
	tzName   string

	insts    map[string]*instance
	pairInst *instance

	lastState conn.State
	lastPairs int
	pending   *nav.Target // a deep link waiting for the session
	pairQuery url.Values  // the pair page's prefill
	wantProj  string      // a deep link's project, until the list has it
	probing   bool
	restoring bool // start is reading the keychain in the background
	repair    bool // the pair page shows while paired (重新配对)
	errBar    error
}

func (a *App) newSession(srv servers.Server) *session {
	s := &session{a: a, id: srv.ID, insts: map[string]*instance{}, project: srv.Project, rng: nav.DefaultRange}
	if p := nav.Preset(srv.Range); p != "" && p != nav.Custom {
		s.rng.Preset = p
	}
	home := a.opts.Home
	if p, _, ok := a.pages.Match(srv.Path); ok && p.ID != pair.ID {
		home = srv.Path
	}
	s.router = ui.NewRouter(home)
	s.router.Transition = ui.TransitionAuto
	pageAnim := style.AnimPage()
	s.router.Animation = &pageAnim
	s.setTZ(DefaultTZ)
	s.conn = conn.New(conn.Options{
		Secrets:   a.opts.Secrets,
		Transport: a.opts.Transport,
		UserAgent: "hachi-console",
		OnChange:  func() { a.Post(func() {}) },
	})
	s.conn.Point(srv.Addr) // Unpaired, the address kept, until start
	s.lastState = conn.Unpaired
	s.shell = &instance{s: s}
	s.projects = kit.Resource[[]api.Project]{
		Fetch: func(ctx context.Context, cl *client.Client) ([]api.Project, error) {
			r, err := cl.Projects(ctx)
			if err != nil {
				return nil, err
			}
			return r.Projects, nil
		},
	}
	s.server = kit.Resource[*api.ServerInfo]{
		Fetch: func(ctx context.Context, cl *client.Client) (*api.ServerInfo, error) { return cl.Server(ctx) },
	}
	return s
}

// item is the session's entry of the list; nil once it was removed.
func (s *session) item() *servers.Server { return s.a.cfg.ByID(s.id) }

// name is the entry's name, for words.
func (s *session) name() string {
	if it := s.item(); it != nil {
		return it.Name
	}
	return conn.HostOf(s.conn.Status().Server)
}

// start reads the token of the entry's address and probes when there is
// one. The keychain is read off the main thread: macOS may ask the user
// to allow it and holds the call until they answer, and the window has to
// draw meanwhile (the startup hang of 2026-11-28). A read that fails or
// is refused ends Unpaired: the pair page.
func (s *session) start() {
	it := s.item()
	if it == nil || s.restoring {
		return
	}
	s.restoring = true
	addr := it.Addr
	go func() {
		st := s.conn.Restore(addr)
		s.a.Post(func() {
			s.restoring = false
			if st == conn.Checking {
				s.probe()
			}
		})
	}()
}

// probe asks /v1/me in the background.
func (s *session) probe() {
	if s.probing {
		return
	}
	s.probing = true
	go func() {
		_ = s.conn.Probe(context.Background())
		s.a.Post(func() { s.probing = false })
	}()
}

func (s *session) setTZ(name string) {
	if name == "" || name == s.tzName {
		return
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return
	}
	s.tz, s.tzName = loc, name
}

func (s *session) serverInfo() *api.ServerInfo {
	v, _ := s.server.Value()
	return v
}

func (s *session) projectList() []api.Project {
	v, _ := s.projects.Value()
	return v
}

// switchable is the project switcher's list: the enabled projects (a
// merged <app>-web is disabled, D33), or every one when none is.
func (s *session) switchable() []api.Project {
	var out []api.Project
	for _, p := range s.projectList() {
		if !p.Disabled {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return s.projectList()
	}
	return out
}

// projectSources is the current project's sources.
func (s *session) projectSources() []api.Source {
	for _, p := range s.projectList() {
		if p.Slug == s.project {
			return p.Sources
		}
	}
	return nil
}

// sourceOf is page p's source for the current project.
func (s *session) sourceOf(p *nav.Page) api.Source {
	if p == nil {
		return nav.SourceAll
	}
	var chosen *api.Source
	if v, ok := s.sources[p.ID]; ok {
		chosen = &v
	}
	return p.Sources.Pick(chosen, s.projectSources())
}

// projectVariants is the current project's App variants (D34).
func (s *session) projectVariants() []api.Variant {
	for _, p := range s.projectList() {
		if p.Slug == s.project {
			return p.Variants
		}
	}
	return nil
}

// variantOf is page p's App variant: the chosen one while its source is
// the App and the project has it, else "" (all).
func (s *session) variantOf(p *nav.Page) string {
	if p == nil || s.sourceOf(p) != api.SourceApp {
		return ""
	}
	v := s.variants[p.ID]
	for _, pv := range s.projectVariants() {
		if pv.Key == v {
			return v
		}
	}
	return ""
}

// scopeFilter combines source (全部来源 / App / Web) and App variant
// (全部版本 / 日文版 / 英文版) into one uncluttered dropdown button in the
// top bar so the time range picker has room and two "全部" controls
// never sit side by side.
func (s *session) scopeFilter(c *ui.Context, p *nav.Page) {
	if p == nil {
		return
	}
	choices := p.Sources.Choices(s.projectSources())
	hasSrc := len(choices) >= 2
	curSrc := s.sourceOf(p)
	vs := s.projectVariants()
	hasVar := len(vs) >= 2 && curSrc == api.SourceApp
	if !hasSrc && !hasVar {
		return
	}

	curVar := s.variantOf(p)
	varLabel := ""
	for _, v := range vs {
		if v.Key == curVar {
			varLabel = nav.VariantLabel(v)
			break
		}
	}

	var btnIcon *ui.SVG
	var btnText string
	switch {
	case hasSrc:
		btnIcon = kit.SourceIcon(curSrc)
		if curSrc == nav.SourceAll {
			btnText = "全部来源"
		} else {
			btnText = nav.SourceLabel(curSrc)
			if hasVar && varLabel != "" {
				btnText += " · " + varLabel
			}
		}
	default:
		btnIcon = kit.IconSlidersHorizontal
		if varLabel != "" {
			btnText = varLabel
		} else {
			btnText = "全部版本"
		}
	}

	t := c.Theme()
	btn := ui.Button(c, "").Label("筛选范围：" + btnText).Tooltip("切换来源或 App 版本").Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, btnIcon).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, btnText).FontSize(style.SizeSmall).FontWeight(500).NoWrap()
			kit.Chevron(c, s.scopeOpen)
		})
	})
	if btn.Clicked() {
		next := !s.scopeOpen
		s.a.closePopovers()
		s.scopeOpen = next
	}

	kit.Popover(c, btn, &s.scopeOpen, func() {
		pt := c.Theme()
		item := func(key string, ic *ui.SVG, label string, active bool, pick func()) {
			row := ui.Row(c.Key(key)).Gap(8).MinHeight(32).Padding(6, 10).Radius(style.RadiusChip).AlignItems(ui.Center).Cursor(ui.CursorPointer).
				Transition(style.TransitionHover())
			if active {
				row.Background(pt.SurfaceHover)
			} else if row.Hovered() {
				row.Background(pt.SurfaceHover.Alpha(0.6))
			}
			row.Role(ui.RoleButton).Label(label).OnClick(func() {
				pick()
				s.scopeOpen = false
			}).Children(func() {
				if ic != nil {
					ui.Icon(c, ic).Size(kit.IconSM, kit.IconSM).TextColor(pt.TextMuted).Shrink(0)
				}
				txt := ui.Text(c, label).FontSize(style.SizeSmall).Grow(1).SingleLine()
				if active {
					txt.FontWeight(600)
				}
				if active {
					ui.Icon(c, kit.IconCheck).Size(kit.IconSM, kit.IconSM).TextColor(style.AccentInkOf(pt)).Shrink(0)
				}
			})
		}
		ui.Scroll(c).MaxHeight(320).Shrink(1).Children(func() {
			ui.Column(c).Width(204).Gap(2).Children(func() {
				if hasSrc {
					ui.Text(c, "来源").FontSize(style.SizeTiny).FontWeight(600).TextColor(pt.TextMuted).Padding(2, 10, 4, 10)
					for _, ch := range choices {
						ch := ch
						lbl := nav.SourceLabel(ch)
						if ch == nav.SourceAll {
							lbl = "全部来源"
						}
						item("src-"+string(ch), kit.SourceIcon(ch), lbl, ch == curSrc, func() {
							if s.sources == nil {
								s.sources = map[string]api.Source{}
							}
							s.sources[p.ID] = ch
						})
					}
				}
				if hasSrc && hasVar {
					ui.Box(c).Height(1).Background(style.Hairline(pt)).Margin(4, 0)
				}
				if hasVar {
					ui.Text(c, "App 版本").FontSize(style.SizeTiny).FontWeight(600).TextColor(pt.TextMuted).Padding(2, 10, 4, 10)
					item("var-all", nil, "全部版本", curVar == "", func() {
						if s.variants == nil {
							s.variants = map[string]string{}
						}
						s.variants[p.ID] = ""
					})
					for _, v := range vs {
						v := v
						item("var-"+v.Key, nil, nav.VariantLabel(v), curVar == v.Key, func() {
							if s.variants == nil {
								s.variants = map[string]string{}
							}
							s.variants[p.ID] = v.Key
						})
					}
				}
			})
		})
	})
}

// reset drops the pages and what the shell loaded: the token went or
// changed.
func (s *session) reset() {
	for k, in := range s.insts {
		in.stop()
		delete(s.insts, k)
	}
	s.shell.stop()
	s.projects.Reset()
	s.icons.Reset()
	s.server.Reset()
	s.errBar = nil
	if s.pairInst != nil {
		s.pairInst.stop()
		s.pairInst = nil
	}
}

// stopUnseen ends the visits of the pages that did not show this frame.
func (s *session) stopUnseen(frame int) {
	for _, in := range s.insts {
		if in.seen != frame && in.visit != nil {
			in.stop()
		}
	}
	if s.pairInst != nil && s.pairInst.seen != frame && s.pairInst.visit != nil {
		s.pairInst.stop()
	}
	if s.shell.seen != frame && s.shell.visit != nil {
		s.shell.stop()
	}
}

// Go pushes a page of the session's router.
func (s *session) Go(path string) {
	s.a.closePopovers()
	if s.router.Path() != path {
		s.router.Push(path)
	}
}

// starred is the entry's starred projects.
func (s *session) starred() []string {
	if it := s.item(); it != nil {
		return it.Starred
	}
	return nil
}

// isStarred says whether slug is starred on this server.
func (s *session) isStarred(slug string) bool { return slices.Contains(s.starred(), slug) }

// setStarred stars or unstars slug, remembered on the entry.
func (s *session) setStarred(slug string, on bool) {
	if it := s.item(); it != nil && it.Star(slug, on) {
		s.a.saveConfig()
		if on {
			s.a.toast("已特别关注 " + slug + "，在「总览」里看")
		}
	}
}

// SetProject switches the session's project, remembered on its entry.
func (s *session) SetProject(slug string) {
	if slug == s.project {
		return
	}
	s.project = slug
	if it := s.item(); it != nil {
		it.Project = slug
		s.a.saveConfig()
	}
}

func (s *session) follow(t nav.Target) {
	if t.Project != "" {
		s.wantProj = t.Project
		s.pickProject()
	}
	s.Go(t.Path)
}

// pickProject keeps the current project one the list has: a deep link's
// first, else the saved one, else the first.
func (s *session) pickProject() {
	list := s.switchable()
	if len(list) == 0 {
		return
	}
	has := func(slug string) bool {
		for _, p := range list {
			if p.Slug == slug {
				return true
			}
		}
		return false
	}
	if s.wantProj != "" {
		want := s.wantProj
		s.wantProj = ""
		if has(want) {
			s.SetProject(want)
			return
		}
		s.a.toast("没有项目 " + want + "，或这台设备看不到它")
	}
	if !has(s.project) {
		s.SetProject(list[0].Slug)
	}
}

// onState handles a change of the session's connection, seen at the
// start of a frame: for every session, the current one or not.
func (s *session) onState(st conn.Status) {
	a := s.a
	if it := s.item(); it != nil && st.State.Paired() && st.Server != "" && st.Server != it.Addr {
		a.moveAddr(s, st.Server) // paired at another address than the entry's
	}
	repaired := st.Pairs != s.lastPairs
	s.lastPairs = st.Pairs
	if st.State == s.lastState && !repaired {
		return
	}
	was := s.lastState
	s.lastState = st.State
	if s == a.cur && a.OnStateChange != nil {
		a.OnStateChange(st.State)
	}
	if st.State == conn.Online {
		if it := s.item(); it != nil {
			it.SeenMs = time.Now().UnixMilli()
			a.saveConfig()
		}
	}
	switch {
	case !st.State.Paired():
		s.reset()
	case !was.Paired() || repaired:
		// Paired (again): a new token, so the pages start over; start on
		// the home page or where a deep link waits.
		s.reset()
		s.pairQuery, s.repair = nil, false
		if !was.Paired() {
			s.router.Replace(a.opts.Home)
		}
		if a.cur == s {
			a.sync()
		}
		fallthrough
	default:
		if st.State != conn.Checking && s.pending != nil {
			t := *s.pending
			s.pending = nil
			s.follow(t)
		}
	}
}

// --- the view ---

func (s *session) splash(c *ui.Context) {
	if s.restoring {
		kit.Splash(c, "正在读取凭据…")
		return
	}
	kit.Splash(c, "正在连接 "+s.name()+"（"+conn.HostOf(s.conn.Status().Server)+"）…")
}

// pairView is the session's pair page under a strip with the server
// switcher, so another server is a click away.
func (s *session) pairView(c *ui.Context) {
	a := s.a
	t := c.Theme()
	if s.pairInst == nil {
		s.pairInst = &instance{s: s, page: a.pages.ByID(pair.ID), path: "/" + pair.ID}
	}
	q := url.Values{}
	for k, v := range s.pairQuery {
		q[k] = v
	}
	if s.pending != nil {
		q.Set("next", s.pending.Path)
	}
	s.pairInst.query = q
	ui.Column(c).Grow(1).Children(func() {
		ui.Row(c).Padding(12, style.S6).Gap(10).AlignItems(ui.Center).MinHeight(60).BorderWidth(0, 0, 1, 0).BorderColor(style.Hairline(t)).Children(func() {
			kit.Wordmark(c, 24)
			ui.Spacer(c)
			a.serverSwitcher(c)
		})
		a.unknownBar(c)
		s.pairInst.show(c)
	})
}

// instanceFor finds or builds the instance of the page at path.
func (s *session) instanceFor(p *nav.Page, path string) *instance {
	if in, ok := s.insts[path]; ok {
		return in
	}
	params, _ := nav.MatchPattern(p.Pattern(), path)
	in := &instance{s: s, page: p, path: path, params: params}
	s.insts[path] = in
	return in
}

// current is the page the router shows.
func (s *session) current() (*nav.Page, string) {
	path := s.router.Path()
	p, _, ok := s.a.pages.Match(path)
	if !ok {
		return nil, path
	}
	return p, path
}

func (s *session) mainView(c *ui.Context, st conn.Status) {
	a := s.a
	// The shell's own requests: the projects and the server's tz.
	key := st.Server
	s.projects.Use(c, s.shell, key)
	s.server.Use(c, s.shell, key)
	if s.projects.Phase() == kit.Ready {
		s.pickProject()
		s.icons.Sync(s.shell, s.projectList())
	}
	if v := s.serverInfo(); v != nil {
		s.setTZ(v.TZ)
	}
	s.shell.seen = a.frame
	// The page shown is remembered on the entry.
	if it := s.item(); it != nil && it.Path != s.router.Path() {
		if p, _ := s.current(); p != nil {
			it.Path = s.router.Path()
			a.saveConfig()
		}
	}

	t := c.Theme()
	ui.Row(c).Grow(1).AlignItems(ui.Stretch).Children(func() {
		s.sidebar(c, st)
		ui.Column(c.Key("main-content")).Grow(1).MinWidth(0).Background(style.Canvas(t)).Children(func() {
			s.topBar(c)
			s.banners(c, st)
			s.router.View(c, func(r *ui.Route) {
				path := r.Path()
				p, _, ok := a.pages.Match(path)
				if !ok || p.ID == pair.ID {
					kit.EmptyState(c, "没有这个页面："+path)
					return
				}
				r.Title(p.Title)
				ui.Column(c.Key(path)).Grow(1).Children(func() {
					s.instanceFor(p, path).show(c)
				})
			})
		})
	})
}

func (s *session) sidebar(c *ui.Context, st conn.Status) {
	a := s.a
	t := c.Theme()
	cur, _ := s.current()
	sel := ""
	if cur != nil {
		if cur.Parent != "" {
			if pp := a.pages.ByID(cur.Parent); pp != nil {
				sel = pp.Pattern()
			}
		} else {
			sel = cur.Pattern()
		}
	}
	ui.Themed(c, style.Sidebar(t)).Width(236).Background(style.SidebarCanvas(t)).BorderWidth(0, 1, 0, 0).BorderColor(style.Hairline(t)).Children(func() {
		ui.Row(c).Padding(18, 18, 14, 18).Children(func() { kit.Wordmark(c, 26) })
		ui.Column(c).Padding(0, 12, 6, 12).Children(func() {
			if _, loaded := s.projects.Value(); loaded {
				ui.Column(c.Key("proj-ready")).Transition(style.TransitionReveal()).Children(func() {
					slug := s.project
					wasOpen := s.projOpen
					if kit.ProjectSwitcher(c, s.switchable(), &slug, &s.projOpen, s.icons.Get, s.isStarred, s.setStarred) {
						s.SetProject(slug)
					}
					if !wasOpen && s.projOpen {
						s.scopeOpen = false
						s.a.switcher.open = false
					}
				})
			} else {
				style.SkeletonPulse(ui.Box(c.Key("proj-skel")).Height(46).Radius(style.RadiusControl).Background(style.Skeleton(t)))
			}
		})
		side := ui.Sidebar(c, &sel, func() {
			navIcon := func(p *nav.Page) *ui.SVG {
				if sel == p.Pattern() {
					return kit.ActiveIcon(p.Icon)
				}
				return p.Icon
			}
			for _, g := range nav.Groups {
				if g == nav.GroupDev && !a.opts.Dev {
					continue
				}
				var items []*nav.Page
				for i := range a.pages {
					if a.pages[i].Group == g {
						items = append(items, &a.pages[i])
					}
				}
				if len(items) == 0 {
					continue
				}
				if g == nav.GroupHome {
					for _, p := range items {
						ui.SidebarItem(c, p.Pattern(), navIcon(p), p.Title).Transition(style.TransitionHover())
					}
					continue
				}
				ui.SidebarSection(c, g.Title(), nil, func() {
					for _, p := range items {
						ui.SidebarItem(c, p.Pattern(), navIcon(p), p.Title).Transition(style.TransitionHover())
					}
				})
			}
		}).Grow(1).Background(ui.Transparent)
		if side.Changed() {
			s.Go(sel)
		}
		s.statusFooter(c, st)
	})
}

func (s *session) statusFooter(c *ui.Context, st conn.Status) {
	t := c.Theme()
	label, color, textColor := "已连接", t.Success, t.TextMuted
	switch st.State {
	case conn.Offline:
		label, color, textColor = "离线", t.Danger, t.Danger
	case conn.Checking:
		label, color, textColor = "正在连接", t.Warning, t.Warning
	}
	host := conn.HostOf(st.Server)
	tip := host
	if name := s.name(); name != host {
		tip = name + " · " + host
	}
	ui.Column(c).Gap(6).Padding(12, 18, 12, 18).BorderWidth(1, 0, 0, 0).BorderColor(style.Hairline(t)).Children(func() {
		ui.Column(c).Gap(3).Tooltip(tip).Label("连接状态").Children(func() {
			ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
				kit.Dot(c, color)
				ui.Text(c, label).FontSize(style.SizeSmall).FontWeight(500).TextColor(textColor)
				ui.Spacer(c)
				if me := st.Me; me != nil {
					ui.Text(c, string(me.Role)).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
				}
			})
			sub := ""
			if st.State == conn.Online {
				if me := st.Me; me != nil && me.Name != "" {
					sub = me.Name
				}
			} else {
				sub = host
			}
			if sub != "" {
				ui.Text(c, sub).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
			}
		})
		bi := buildinfo.Current()
		srv := s.serverInfo()
		verBox := ui.Column(c.Key("version-info")).Gap(1).Cursor(ui.CursorPointer).
			Role(ui.RoleButton).Label("版本信息").Tooltip(bi.HoverTooltip(nil))
		verColor := t.TextMuted
		if verBox.Hovered() {
			verColor = t.Text
		}
		verBox.OnClick(func() {
			s.a.clips = append(s.a.clips, bi.CopyText(srv, nil))
			s.a.toast("已复制版本信息")
		}).Children(func() {
			ui.Text(c, "App "+bi.AppLabel()).FontSize(10.5).FontFeatures(style.Tnum).TextColor(verColor).SingleLine()
			ui.Text(c, "服务 "+buildinfo.ServerLabel(srv)).FontSize(10.5).FontFeatures(style.Tnum).TextColor(verColor).SingleLine()
		})
	})
}

func (s *session) topBar(c *ui.Context) {
	a := s.a
	t := c.Theme()
	title := ""
	cur, _ := s.current()
	if p, path := s.current(); p != nil {
		title = p.Title
		if p.Path != "" {
			if params, ok := nav.MatchPattern(p.Pattern(), path); ok {
				for _, v := range params {
					title += " " + v
				}
			}
		}
	}
	ui.Row(c).Padding(10, style.S6).Gap(style.S2).AlignItems(ui.Center).Wrap().MinHeight(56).BorderWidth(0, 0, 1, 0).BorderColor(style.Hairline(t)).Children(func() {
		global := cur != nil && cur.Global
		ui.Row(c).Gap(8).AlignItems(ui.Center).Grow(1).MinWidth(72).Children(func() {
			if cur != nil && cur.Parent != "" {
				if parent := a.pages.ByID(cur.Parent); parent != nil {
					back := ui.ButtonBase(c).Label("返回 " + parent.Title).Tooltip("返回 " + parent.Title + "（⌘[）").
						MinHeight(30).Padding(5, 10).Gap(5).Radius(style.RadiusChip).AlignItems(ui.Center).
						Background(t.Surface).Border(1, style.Hairline(t)).Transition(style.TransitionHover())
					if back.Pressed() {
						back.Background(t.SurfacePressed)
					} else if back.Hovered() {
						back.Background(t.SurfaceHover)
					}
					back.Children(func() {
						ui.Icon(c, kit.IconArrowLeft).Size(12, 12).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, parent.Title).FontSize(style.SizeSmall).FontWeight(500).TextColor(t.TextMuted).NoWrap()
					})
					if back.Clicked() {
						if s.router.CanGoBack() {
							s.router.Back()
						} else {
							s.Go(parent.Pattern())
						}
					}
				}
			}
			ui.Text(c, title).FontSize(style.SizeTitle).FontWeight(650).LetterSpacing(-0.3).SingleLine().MinWidth(0)
			if !global && s.project != "" {
				if _, loaded := s.projects.Value(); loaded {
					on := s.isStarred(s.project)
					if kit.StarButton(c, on, s.project) {
						s.setStarred(s.project, !on)
					}
				}
			}
		})
		if _, loaded := s.projects.Value(); loaded {
			s.scopeFilter(c, cur)
		}
		if (!global || (cur != nil && cur.ShowRange)) && kit.RangePicker(c, &s.rng, a.now) {
			if it := s.item(); it != nil && s.rng.Preset != nav.Custom && string(s.rng.Preset) != it.Range {
				it.Range = string(s.rng.Preset)
				a.saveConfig()
			}
		}
		ui.Row(c).Gap(style.S2).AlignItems(ui.Center).Shrink(0).Children(func() {
			if ui.Button(c, "").Label("快速跳转").Tooltip("命令面板 ⌘K").MinHeight(30).Children(func() {
				ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, kit.IconZap).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
					ui.Text(c, "⌘K").FontSize(style.SizeTiny).Font("monospace").TextColor(t.TextMuted).NoWrap()
				})
			}).Clicked() {
				a.TogglePalette()
			}
			themeIcon := kit.IconMoon
			themeTip := "切换为深色模式（⌘⇧D）"
			if a.isDark() {
				themeIcon = kit.IconSun
				themeTip = "切换为浅色模式（⌘⇧D）"
			}
			if ui.Button(c, "").Label("切换外观").Tooltip(themeTip).MinHeight(30).MinWidth(32).Children(func() {
				ui.Icon(c, themeIcon).Size(kit.IconMD, kit.IconMD).TextColor(t.TextMuted)
			}).Clicked() {
				a.ToggleDark()
			}
			if ui.Button(c, "").Label("刷新").Tooltip("刷新 ⌘R").MinHeight(30).MinWidth(32).Children(func() { ui.Icon(c, kit.IconRefresh).Size(kit.IconMD, kit.IconMD) }).Clicked() {
				a.Refresh()
			}
			ui.Box(c).Size(1, 20).Background(style.Hairline(t)).Margin(0, 2)
			a.serverSwitcher(c)
		})
	})
}

func (s *session) banners(c *ui.Context, st conn.Status) {
	t := c.Theme()
	bar := func(key string, color ui.Color, text, action string, fn func()) {
		ui.Row(c.Key(key)).Gap(8).Padding(8, style.S6).AlignItems(ui.Center).Background(t.Background).
			BorderWidth(0, 0, 1, 0).BorderColor(style.Hairline(t)).
			Transition(style.TransitionCollapse()).Children(func() {
			ui.Icon(c, kit.IconAlert).Size(kit.IconSM, kit.IconSM).TextColor(color).Shrink(0)
			ui.Text(c, text).FontSize(12).TextColor(t.Text).Grow(1).Role(ui.RoleAlert)
			if action != "" && ui.Button(c, action).Clicked() {
				fn()
			}
		})
	}
	if st.State == conn.Offline {
		msg := "离线"
		if st.Err != nil {
			msg = "离线：" + conn.Message(st.Err)
		}
		bar("banner-offline", t.Danger, msg, "重试", s.a.Refresh)
	}
	if s.errBar != nil {
		bar("banner-err", t.Danger, conn.Message(s.errBar), "关闭", func() { s.errBar = nil })
	}
	s.a.unknownBar(c)
}
