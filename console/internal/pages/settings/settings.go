// Package settings is the settings page (M4-6): projects and their ingest
// keys, paired devices and pair codes, CLI and upload tokens, alert rules,
// the ingest status, and the connection (server, system notifications,
// disconnect).
//
// Management needs an admin device: for member and viewer devices the
// admin-only parts are not asked for and say so, and a 403 the server
// gives anyway shows in the error bar in words. Every write refreshes the
// list it changed. Secrets (a new token, a pair code) live only in the
// dialog that shows them, never in a log or on disk.
package settings

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/notify"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// Notifier is the system notifications' switches, set by the app; nil
// hides them.
var Notifier *notify.Notifier

// GetThemeMode and SetThemeMode are wired by app so Settings → 连接 can
// switch between light, dark, and system appearance.
var (
	GetThemeMode func() style.ThemeMode
	SetThemeMode func(style.ThemeMode)
)

// Page is registered in pages.go.
var Page = nav.Page{
	ID:    "settings",
	Title: "设置",
	Icon:  kit.IconSettings,
	Group: nav.GroupAdmin,
	// Not about the current project: no star, no time range.
	Global: true,
	Build:  build,
}

// Tabs of the page, in order.
var Tabs = []string{"项目", "设备", "Token", "告警规则", "摄入状态", "连接"}

// showConn asks the next settings page built or shown to open 连接 (the
// server switcher's 管理…).
var showConn bool

// ShowConnections opens 连接 the next time the page shows.
func ShowConnections() { showConn = true }

const writeTimeout = 30 * time.Second

type state struct {
	pc  nav.PageContext
	tab int

	busy bool // a write is out

	projects projectsTab
	devices  devicesTab
	tokens   tokensTab
	alerts   alertsTab
	ingest   ingestTab
	about    aboutTab
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc}
	s.projects.init(s)
	s.devices.init(s)
	s.tokens.init(s)
	s.alerts.init(s)
	s.ingest.init(s)
	return s.view
}

func (s *state) view(c *ui.Context) {
	if showConn {
		showConn, s.tab = false, len(Tabs)-1
	}
	t := c.Theme()
	ui.Column(c).Grow(1).Children(func() {
		ui.Row(c).Padding(12, style.S6, 0, style.S6).Children(func() {
			ui.Tabs(c, &s.tab, Tabs...).Label("设置分区")
		})
		ui.Box(c).Height(1).Background(t.Border)
		ui.Column(c.Key(fmt.Sprint("tab-", s.tab))).Grow(1).Transition(style.TransitionReveal()).Children(func() {
			switch s.tab {
			case 0:
				s.projects.view(c)
			case 1:
				s.devices.view(c)
			case 2:
				s.tokens.view(c)
			case 3:
				s.alerts.view(c)
			case 4:
				s.ingest.view(c)
			default:
				s.about.view(c, s)
			}
		})
	})
}

// admin says whether this device may manage.
func (s *state) admin() bool {
	me := s.pc.Me()
	return me != nil && me.Role == api.RoleAdmin
}

// run makes a write in the background; on success after runs on the main
// thread, on failure the error bar shows why. One write at a time.
func (s *state) run(fn func(ctx context.Context, cl *client.Client) error, after func()) {
	cl := s.pc.API()
	if cl == nil || s.busy {
		return
	}
	s.busy = true
	visit := s.pc.Context()
	go func() {
		ctx, cancel := context.WithTimeout(visit, writeTimeout)
		err := fn(ctx, cl)
		cancel()
		s.pc.Post(func() {
			s.busy = false
			if err != nil {
				s.pc.ShowError(err)
				return
			}
			s.pc.ShowError(nil)
			if after != nil {
				after()
			}
		})
	}()
}

// --- shared parts ---

// adminOnly is the note in place of what needs an admin device.
func adminOnly(c *ui.Context, what string) {
	t := c.Theme()
	kit.Card(c, func() {
		ui.Text(c, what+"需要 admin 设备").Bold()
		ui.Text(c, "这台设备的角色不能管理这些设置。需要时请管理员发一个 admin 配对码。").FontSize(12).TextColor(t.TextMuted)
	}).Label(what + "需要 admin 设备")
}

// header is a card's title row with actions on the right.
func header(c *ui.Context, title string, actions func()) {
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(14).FontWeight(600).Grow(1)
		if actions != nil {
			actions()
		}
	})
}

// cell is a list row's text of a fixed width; muted for secondary values.
func cell(c *ui.Context, w float32, text string, muted bool) {
	e := ui.Text(c, text).SingleLine().FontSize(12).FontFeatures(style.Tnum)
	if w > 0 {
		e.Width(w).Shrink(0)
	} else {
		e.Grow(1).Basis(0).MinWidth(0)
	}
	if muted {
		e.TextColor(c.Theme().TextMuted)
	}
}

// mono is a cell in the monospace font.
func mono(c *ui.Context, w float32, text string) {
	e := ui.Text(c, text).SingleLine().FontSize(12).Font("monospace").Selectable()
	if w > 0 {
		e.Width(w).Shrink(0)
	} else {
		e.Grow(1).Basis(0).MinWidth(0)
	}
}

// listBox wraps a settings table so wide rows scroll horizontally instead of
// clipping or spilling past the card border on narrow windows.
func listBox(c *ui.Context, minW float32, fn func()) {
	ui.ScrollHorizontal(c).Children(func() {
		ui.Column(c).FillWidth().MinWidth(minW).Children(fn)
	})
}

// headRow is the column titles above a list.
func headRow(c *ui.Context, cols []string, widths []float32) {
	t := c.Theme()
	ui.Row(c).Gap(12).Padding(4, 8).AlignItems(ui.Center).Children(func() {
		for i, h := range cols {
			e := ui.Text(c, h).FontSize(11).FontWeight(500).TextColor(t.TextMuted).SingleLine()
			if widths[i] > 0 {
				e.Width(widths[i]).Shrink(0)
			} else {
				e.Grow(1).Basis(0).MinWidth(0)
			}
		}
	})
}

// row is one line of a list.
func row(c *ui.Context, key any, dim bool, fn func()) {
	t := c.Theme()
	e := ui.Row(c.Key(key)).Gap(12).Padding(8, 8).MinHeight(46).AlignItems(ui.Center).BorderWidth(1, 0, 0, 0).BorderColor(style.Hairline(t)).Children(fn)
	if dim {
		e.Opacity(0.55)
	}
}

// tag is a small rounded label.
func tag(c *ui.Context, text string, color ui.Color) {
	kit.Chip(c, text, color)
}

// when formats a time in ms for lists: 2026-11-27 14:03, or — for none.
func when(ms int64, tz *time.Location) string {
	if ms <= 0 {
		return "—"
	}
	if tz == nil {
		tz = time.Local
	}
	return time.UnixMilli(ms).In(tz).Format("2006-01-02 15:04")
}

// ago is how long ago, roughly: 刚刚, 5 分钟前, 3 小时前, 2 天前, or — for never.
func ago(ms int64, now time.Time) string {
	if ms <= 0 {
		return "从未"
	}
	d := now.Sub(time.UnixMilli(ms))
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d/time.Hour))
	}
	return fmt.Sprintf("%d 天前", int(d/(24*time.Hour)))
}

// scope is a project scope: 全部项目, or the slugs.
func scope(projects []string) string {
	if len(projects) == 0 {
		return "全部项目"
	}
	return strings.Join(projects, ", ")
}

// RoleLabel is a role in words.
func RoleLabel(r api.Role) string {
	switch r {
	case api.RoleAdmin:
		return "admin"
	case api.RoleMember:
		return "member"
	case api.RoleViewer:
		return "viewer"
	}
	return string(r)
}

// roles in the pickers' order.
var roles = []api.Role{api.RoleAdmin, api.RoleMember, api.RoleViewer}
var roleLabels = []string{"admin（全部）", "member（读 + 改 issue）", "viewer（只读）"}

// projectPicks is one check box per project, for a scope; none = all.
func projectPicks(c *ui.Context, projects []api.Project, picked map[string]bool) {
	t := c.Theme()
	if len(projects) == 0 {
		ui.Text(c, "没有项目").FontSize(12).TextColor(t.TextMuted)
		return
	}
	ui.Row(c).Gap(12).Wrap().Children(func() {
		for _, p := range projects {
			v := picked[p.Slug]
			if ui.Checkbox(c.Key("pick-"+p.Slug), &v, p.Slug).Changed() {
				picked[p.Slug] = v
			}
		}
	})
}

// picked is the slugs checked, in the projects' order.
func picked(projects []api.Project, m map[string]bool) []string {
	var out []string
	for _, p := range projects {
		if m[p.Slug] {
			out = append(out, p.Slug)
		}
	}
	return out
}

// copyButton copies text and says so.
func copyButton(c *ui.Context, pc nav.PageContext, label, text, what string) {
	if ui.Button(c, label).Clicked() {
		pc.Copy(text)
		pc.Toast("已复制" + what)
	}
}
