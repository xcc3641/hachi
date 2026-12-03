package app

import (
	"context"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
)

const paletteSearchDelay = 220 * time.Millisecond

// paletteState holds the ⌘K command palette's open flag, query, cursor, and
// debounced cross-project issue search state.
type paletteState struct {
	open     bool
	query    string
	edited   time.Time
	sent     string // last query sent to GET /v1/issues
	gen      int
	loading  bool
	issues   []api.Issue
	cursor   int
	needAuto bool // focus the search box on the first frame after opening
}

// OpenPalette opens the ⌘K command palette with an empty query.
func (a *App) OpenPalette() {
	if !a.cur.conn.Status().State.Paired() || a.cur.repair {
		return
	}
	a.closePopovers()
	a.palette.open = true
	a.palette.query = ""
	a.palette.sent = ""
	a.palette.issues = nil
	a.palette.loading = false
	a.palette.cursor = 0
	a.palette.needAuto = true
	a.palette.gen++
}

// TogglePalette opens the ⌘K command palette or closes it if already open.
func (a *App) TogglePalette() {
	if a.palette.open {
		a.palette.open = false
		return
	}
	a.OpenPalette()
}

var digitKeys = [9]ui.Key{
	ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5,
	ui.Key6, ui.Key7, ui.Key8, ui.Key9,
}

// handleShortcuts registers the window-level keyboard shortcuts:
//   - ⌘K: toggle the command palette
//   - ⌘1–9: jump directly to the first 9 sidebar pages
//   - ⌘,: open 设置
//   - ⌘R: refresh
//   - ⌘[ / ⌘]: router back / forward
func (a *App) handleShortcuts(c *ui.Context, st conn.Status) {
	if !st.State.Paired() || a.cur.repair {
		return
	}
	c.OnWindowShortcut(ui.Cmd, ui.KeyK, a.TogglePalette)
	if a.palette.open {
		return
	}
	c.OnWindowShortcut(ui.Cmd, ui.KeyR, a.Refresh)
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyD, a.ToggleDark)
	c.OnWindowShortcut(ui.Cmd, ui.KeyComma, func() { a.Go("/settings") })
	c.OnWindowShortcut(ui.Cmd, ui.KeyBracketLeft, func() { a.Router().Back() })
	c.OnWindowShortcut(ui.Cmd, ui.KeyBracketRight, func() { a.Router().Forward() })
	scPages := ShortcutPages(a.pages, a.opts.Dev)
	for i, p := range scPages {
		if i >= len(digitKeys) {
			break
		}
		path := p.Pattern()
		c.OnWindowShortcut(ui.Cmd, digitKeys[i], func() { a.Go(path) })
	}
}

func (a *App) paletteSearch(c *ui.Context) {
	p := &a.palette
	q := strings.TrimSpace(p.query)
	if len(q) < 2 {
		if p.sent != "" || len(p.issues) > 0 || p.loading {
			p.sent, p.issues, p.loading = "", nil, false
			p.gen++
		}
		return
	}
	if q == p.sent {
		return
	}
	left := paletteSearchDelay - c.Now().Sub(p.edited)
	if left > 0 {
		c.After(left)
		return
	}
	cl := a.cur.conn.API()
	if cl == nil {
		return
	}
	p.sent = q
	p.loading = true
	p.gen++
	gen := p.gen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		r, err := cl.Issues(ctx, api.IssueListRequest{
			Status: api.IssueStatusAll,
			Query:  q,
			Limit:  6,
		})
		a.Post(func() {
			if gen != a.palette.gen {
				return
			}
			a.palette.loading = false
			if err != nil {
				a.palette.issues = nil
				return
			}
			a.palette.issues = r.Issues
		})
	}()
}

func (a *App) executePaletteItem(it PaletteItem) {
	s := a.cur
	a.palette.open = false
	switch it.Kind {
	case PaletteIssueDirect:
		s.Go("/issues/" + it.ShortID)
	case PaletteIssue:
		if it.IssuePr != "" {
			s.SetProject(it.IssuePr)
		}
		s.Go("/issues/" + it.ShortID)
	case PalettePage:
		s.Go(it.Path)
	case PaletteProject:
		s.SetProject(it.Project.Slug)
		if cur, _ := s.current(); cur != nil && cur.Global {
			s.Go("/overview")
		}
	case PaletteTheme:
		a.SetThemeMode(it.Theme)
		a.toast("外观已切换为" + it.Theme.Label())
	}
}

func (a *App) paletteDialog(c *ui.Context) {
	p := &a.palette
	if !p.open {
		return
	}
	s := a.cur
	if !s.conn.Status().State.Paired() || s.repair {
		p.open = false
		return
	}
	a.paletteSearch(c)
	items := BuildPaletteItems(p.query, a.pages, a.opts.Dev, s.router.Path(), s.switchable(), s.project, p.issues)
	p.cursor = ClampCursor(p.cursor, len(items))

	t := c.Theme()
	kit.Modal(c, &p.open, func() {
		box := ui.Column(c).Width(560).Gap(10)
		box.OnShortcut(0, ui.KeyEscape, func() { p.open = false })
		box.OnShortcut(0, ui.KeyDown, func() { p.cursor = MoveCursor(p.cursor, 1, len(items)) })
		box.OnShortcut(0, ui.KeyUp, func() { p.cursor = MoveCursor(p.cursor, -1, len(items)) })
		box.OnShortcut(0, ui.KeyEnter, func() {
			if p.cursor >= 0 && p.cursor < len(items) {
				a.executePaletteItem(items[p.cursor])
			}
		})
		box.Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, kit.IconZap).Size(kit.IconMD, kit.IconMD).TextColor(t.TextMuted).Shrink(0)
				in := ui.TextInput(c, &p.query).
					Placeholder("切项目、跳页面或搜 Issue 短 ID（如 CLIPAPP-26）…").
					Label("命令面板搜索").
					Grow(1)
				if p.needAuto {
					in.AutoFocus()
					p.needAuto = false
				}
				if in.Changed() {
					p.edited = c.Now()
					p.cursor = 0
				}
				if in.Submitted() && p.cursor >= 0 && p.cursor < len(items) {
					a.executePaletteItem(items[p.cursor])
				}
				if p.loading {
					ui.Spinner(c)
				}
			})
			ui.Box(c).Height(1).Background(style.Hairline(t))
			if len(items) == 0 {
				ui.Column(c).Padding(style.S6, 0).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "没有匹配的项目、页面或 Issue").FontSize(style.SizeSmall).TextColor(t.TextMuted)
				})
			} else {
				ui.Scroll(c).MaxHeight(380).Children(func() {
					ui.Column(c).Gap(2).Children(func() {
						lastSection := ""
						for i, it := range items {
							it := it
							sec := it.Kind.SectionTitle()
							if sec != lastSection {
								if lastSection != "" {
									ui.Box(c).Height(1).Background(style.Hairline(t)).Margin(4, 0)
								}
								ui.Text(c, sec).FontSize(style.SizeTiny).FontWeight(600).TextColor(t.TextMuted).Padding(4, 8, 2, 8)
								lastSection = sec
							}
							selected := i == p.cursor
							row := ui.Row(c.Key("pal-"+it.Key)).Gap(10).MinHeight(34).Padding(7, 10).Radius(style.RadiusChip).
								AlignItems(ui.Center).Cursor(ui.CursorPointer).
								Transition(style.TransitionHover())
							if selected {
								row.Background(t.SurfaceHover)
							} else if row.Hovered() {
								row.Background(t.SurfaceHover.Alpha(0.6))
							}
							row.Role(ui.RoleButton).Label(it.Title).OnClick(func() {
								a.executePaletteItem(it)
							}).Children(func() {
								if it.Kind == PaletteProject {
									kit.ProjectAvatar(c, it.Project, s.icons.Get(it.Project.Slug), 20)
								} else if it.Icon != nil {
									ui.Icon(c, it.Icon).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
								}
								ui.Text(c, it.Title).FontSize(style.SizeBody).FontWeight(500).SingleLine().Grow(1).MinWidth(0)
								if it.Subtitle != "" {
									ui.Text(c, it.Subtitle).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine().Shrink(0)
								}
								if it.Active {
									ui.Icon(c, kit.IconCheck).Size(kit.IconSM, kit.IconSM).TextColor(style.AccentInkOf(t)).Shrink(0)
								}
								if it.Shortcut != "" {
									ui.Text(c, it.Shortcut).FontSize(style.SizeTiny).Font("monospace").TextColor(t.TextMuted).NoWrap().Shrink(0)
								}
							})
						}
					})
				})
			}
			ui.Box(c).Height(1).Background(style.Hairline(t))
			ui.Row(c).Gap(style.S3).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "↑↓ 选择 · ↵ 打开 · Esc 关闭").FontSize(style.SizeTiny).TextColor(t.TextMuted)
				ui.Spacer(c)
				ui.Text(c, "⌘1–9 直达侧栏页面").FontSize(style.SizeTiny).TextColor(t.TextMuted)
			})
		})
	})
}
