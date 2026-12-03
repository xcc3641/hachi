// Package events is the 事件流 page (M4-4): the newest events first in a
// virtual table, loaded a page at a time as it scrolls to the end, asked
// again every 30 seconds unless paused; a row's properties as JSON in the
// panel beside it, $exception rows marked and linked to their issue.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/pages/internal/anakit"
	"github.com/xcc3641/hachi/console/internal/pages/internal/filterbar"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// Page is registered in pages.go.
var Page = nav.Page{
	ID:      "events",
	Title:   "事件流",
	Icon:    kit.IconEvents,
	Group:   nav.GroupAnalytics,
	Sources: nav.SourcesAnalytics,
	Build:   build,
}

const (
	pageSize  = 50
	poll      = 30 * time.Second
	exception = "$exception"
)

type spec struct {
	Events []string
	Bar    filterbar.State
}

func (s spec) key() string {
	b, _ := json.Marshal(struct {
		E []string
		F string
	}{s.Events, s.Bar.Key()})
	return string(b)
}

type state struct {
	pc   nav.PageContext
	meta filterbar.Meta

	events []string
	bar    filterbar.State
	deb    filterbar.Debounced[spec]
	paused bool

	list     filterbar.Pager[api.Event]
	table    ui.ListState
	selected int
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc, selected: -1, deb: filterbar.Debounced[spec]{Delay: 400 * time.Millisecond}}
	s.list.Merge = anakit.MergeEvents
	s.table.Key = func(i int) any {
		if i < len(s.list.Items) {
			return s.list.Items[i].ID
		}
		return i
	}
	s.table.Selected = &s.selected
	return s.view
}

var columns = []ui.TableColumn{
	{Title: "时间", ID: "time", Width: 124, MinWidth: 100},
	{Title: "事件", ID: "name", Width: 120, MinWidth: 70},
	{Title: "用户", ID: "user", Width: 132, MinWidth: 90},
	{Title: "平台", ID: "platform", Width: 106, MinWidth: 72},
	{Title: "版本", ID: "version", Width: 64, MinWidth: 44},
	{Title: "属性", ID: "props", MinWidth: 100},
}

func (s *state) view(c *ui.Context) {
	pc := s.pc
	s.bar.Source = pc.Source()
	s.bar.Variant = pc.Variant()
	p := pc.Project()
	if p == nil {
		kit.EmptyState(c, "没有项目")
		return
	}
	t := c.Theme()
	s.meta.Use(c, pc)
	want := spec{Events: slices.Clone(s.events), Bar: s.bar.Clone()}
	sp := s.deb.Use(c, want.key(), want)
	rng, tz, slug := pc.Range(), pc.TZ(), p.Slug
	s.list.Poll = poll
	if s.paused {
		s.list.Poll = 0
	}
	s.list.Use(c, pc, fmt.Sprint(slug, "|", rng.Key(), "|", sp.key(), "|", pc.RefreshGen()),
		func(ctx context.Context, cl *client.Client, cursor string) ([]api.Event, string, error) {
			f, to := rng.Ms(time.Now(), tz)
			r, err := cl.Events(ctx, api.EventsRequest{Filter: sp.Bar.Filter(slug, f, to, tz.String()), Events: sp.Events, Cursor: cursor, Limit: pageSize})
			if err != nil {
				return nil, "", err
			}
			return r.Events, r.NextCursor, nil
		})
	kit.Page(c, func() {
		kit.Card(c, func() {
			ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, "事件").FontSize(12).TextColor(t.TextMuted)
				filterbar.EventsField(c, &s.meta, &s.events, "选择事件", "添加事件（空 = 全部）")
				ui.Spacer(c)
				ui.Checkbox(c, &s.paused, "暂停自动刷新")
				if ui.Button(c, "刷新").Label("刷新事件流").Disabled(s.list.Loading()).Clicked() {
					s.list.Refresh(pc)
				}
			})
			ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, "快筛").FontSize(style.SizeTiny).TextColor(t.TextMuted)
				if kit.QuickChip(c.Key("ev-all"), "全部", len(s.events) == 0) {
					s.events = nil
				}
				if kit.QuickChip(c.Key("ev-exc"), "只看崩溃 ($exception)", len(s.events) == 1 && s.events[0] == exception) {
					s.events = []string{exception}
				}
				names := s.meta.EventNames()
				for i := 0; i < len(names) && i < 3; i++ {
					nm := names[i]
					if nm == exception {
						continue
					}
					if kit.QuickChip(c.Key("ev-q-"+nm), nm, len(s.events) == 1 && s.events[0] == nm) {
						s.events = []string{nm}
					}
				}
			})
			filterbar.Bar(c, &s.meta, &s.bar)
		}).Label("事件流条件")
		ui.Row(c).Grow(1).Gap(style.S4).AlignItems(ui.Stretch).Children(func() {
			kit.TableCard(c, func() {
				s.list.View(c, pc, "这段时间没有匹配的事件", func(items []api.Event) { s.tableView(c, items) })
				s.footer(c)
			}).Basis(0).MinWidth(0)
			if s.selected >= 0 && s.selected < len(s.list.Items) {
				s.detail(c, s.list.Items[s.selected])
			}
		})
	})
}

func (s *state) tableView(c *ui.Context, items []api.Event) {
	t := c.Theme()
	tz := s.pc.TZ()
	ui.Table(c, &s.table, columns, len(items), func(row, col int) {
		e := items[row]
		muted := t.TextMuted
		if row == s.selected {
			muted = t.AccentText
		}
		switch col {
		case 0:
			ui.Text(c, anakit.ShortTime(e.TS, tz)).SingleLine().Font("monospace").FontSize(12).Tooltip(anakit.FormatTime(e.TS, tz))
		case 1:
			name := ui.Text(c, e.Name).SingleLine()
			if e.Name == exception && row != s.selected {
				name.TextColor(t.Danger).Bold()
			}
		case 2:
			if e.DistinctID != "" {
				u := ui.Row(c).Gap(6).MinHeight(28).Padding(3, 6).Radius(style.RadiusChip).AlignItems(ui.Center).
					Cursor(ui.CursorPointer).Role(ui.RoleButton).Label("打开用户 " + e.DistinctID).
					Tooltip("打开用户 " + e.DistinctID).Transition(style.TransitionHover())
				if row != s.selected && u.Hovered() {
					u.Background(t.SurfaceHover)
				}
				u.Children(func() {
					kit.UserAvatar(c, e.DistinctID, 18)
					tx := ui.Text(c, e.DistinctID).SingleLine().Font("monospace").FontSize(12)
					if row != s.selected && u.Hovered() {
						tx.TextColor(style.LinkOf(t))
					}
				})
				if u.Clicked() {
					s.pc.Go("/users/" + url.PathEscape(e.DistinctID))
				}
			}
		case 3:
			if e.Platform != "" {
				pm := kit.LookupPlatform(e.Platform)
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, pm.Icon).Size(kit.IconSM, kit.IconSM).TextColor(muted).Shrink(0)
					ui.Text(c, pm.Label).SingleLine()
				})
			}
		case 4:
			ui.Text(c, e.AppVersion).SingleLine()
		case 5:
			ui.Text(c, anakit.PropSummary(e.Props, 4, 24, 120)).SingleLine().Font("monospace").FontSize(12).TextColor(muted)
		}
	}).Grow(1).Label("事件表")
	if s.table.AtEnd() {
		s.list.More(s.pc)
	}
}

func (s *state) footer(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
		n := len(s.list.Items)
		ui.Text(c, fmt.Sprintf("已加载 %s 行", widgets.FormatInt(float64(n)))).FontSize(12).TextColor(t.TextMuted)
		switch {
		case s.list.LoadingMore():
			ui.Text(c, "正在加载下一页…").FontSize(12).TextColor(t.TextMuted)
		case s.list.Next == "" && n > 0:
			ui.Text(c, "已到最早").FontSize(12).TextColor(t.TextMuted)
		case s.list.Next != "":
			if ui.Button(c, "加载更多").Clicked() {
				s.list.More(s.pc)
			}
		}
		ui.Spacer(c)
		if n > 0 {
			filterbar.Took(c, s.list.Took, s.list.Loading())
		}
		if s.paused {
			ui.Text(c, "自动刷新已暂停").FontSize(12).TextColor(t.Warning)
		} else {
			ui.Text(c, "每 30 秒刷新").FontSize(12).TextColor(t.TextMuted)
		}
	})
}

// detail is one event: its columns, and its properties as JSON to select
// and copy.
func (s *state) detail(c *ui.Context, e api.Event) {
	t := c.Theme()
	tz := s.pc.TZ()
	kit.Card(c, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if e.Name == exception {
				ui.Icon(c, kit.IconAlert).Size(kit.IconSM, kit.IconSM).TextColor(t.Danger).Shrink(0)
			}
			ui.Text(c, e.Name).FontWeight(650).FontSize(16).Grow(1).Selectable()
			if ui.Button(c, "关闭").Label("关闭详情").Clicked() {
				s.selected = -1
			}
		})
		if e.Name == exception {
			if ref := shortID(e.Props); ref != "" {
				if ui.PrimaryButton(c, "打开 issue "+ref).Clicked() {
					s.pc.OpenIssue(ref)
				}
			}
		}
		ui.Column(c).Gap(3).Selectable().Children(func() {
			kv(c, "时间", anakit.FormatTime(e.TS, tz))
			if e.ClientTS != 0 {
				kv(c, "客户端时间", anakit.FormatTime(e.ClientTS, tz))
			}
			kv(c, "接收", anakit.FormatTime(e.ReceivedAtMs, tz))
			kvUser(c, "用户", e.DistinctID)
			if e.SessionID != "" {
				kv(c, "会话", e.SessionID)
			}
			if e.Platform != "" {
				kvPlatform(c, "平台", e.Platform)
			}
			for _, f := range [][2]string{
				{"系统", join(kit.PlatformLabel(e.OS), e.OSVersion)},
				{"版本", join(e.AppVersion, paren(e.Build))}, {"设备", e.DeviceModel}, {"语言", e.Locale},
				{"环境", e.Environment}, {"国家/地区", countryDisplay(e.Country)}, {"SDK", e.SDK}, {"事件 id", e.ID},
			} {
				if f[1] != "" {
					kv(c, f[0], f[1])
				}
			}
		})
		ui.Row(c).Gap(8).Wrap().Children(func() {
			if ui.Button(c, "查看这个用户").Clicked() {
				s.pc.Go("/users/" + url.PathEscape(e.DistinctID))
			}
			onlyThis := len(s.events) == 1 && s.events[0] == e.Name
			if e.Name != "" && !onlyThis && ui.Button(c, "仅看此事件").Clicked() {
				s.events = []string{e.Name}
			}
			if e.DistinctID != "" && ui.Button(c, "复制用户 ID").Clicked() {
				s.pc.Copy(e.DistinctID)
				s.pc.Toast("已复制 " + e.DistinctID)
			}
		})
		ui.Divider(c)
		js := anakit.PrettyJSON(e.Props)
		if len(e.Props) == 0 {
			js = "{}"
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, fmt.Sprintf("属性（%d）", len(e.Props))).FontWeight(600).FontSize(13).Grow(1)
			if ui.Button(c, "复制 JSON").Clicked() {
				s.pc.Copy(js)
				s.pc.Toast("已复制属性 JSON")
			}
		})
		ui.Scroll(c).Grow(1).Radius(6).Border(1, t.Border).Children(func() {
			ui.Text(c, js).Font("monospace").FontSize(12).Selectable().PreserveSpaces().Padding(8).Label("属性 JSON")
		})
	}).Width(360).Label("事件详情")
}

// kv is a detail row whose value stays on one line (ids are long),
// all of it in the tooltip and the copy.
func kv(c *ui.Context, key, value string) {
	t := c.Theme()
	ui.Row(c).Gap(12).AlignItems(ui.Baseline).Children(func() {
		ui.Text(c, key).Width(72).Shrink(0).FontSize(style.SizeSmall).TextColor(t.TextMuted)
		ui.Text(c, value).SingleLine().FontSize(style.SizeBody).FontFeatures(style.Tnum).Grow(1).Basis(0).MinWidth(0).Tooltip(value)
	})
}

func kvPlatform(c *ui.Context, key, raw string) {
	t := c.Theme()
	pm := kit.LookupPlatform(raw)
	ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, key).Width(72).Shrink(0).FontSize(style.SizeSmall).TextColor(t.TextMuted)
		ui.Row(c).Gap(6).AlignItems(ui.Center).Grow(1).Basis(0).MinWidth(0).Children(func() {
			ui.Icon(c, pm.Icon).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, pm.Label).SingleLine().FontSize(style.SizeBody).Tooltip(pm.Label)
		})
	})
}

func kvUser(c *ui.Context, key, id string) {
	t := c.Theme()
	ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Text(c, key).Width(72).Shrink(0).FontSize(style.SizeSmall).TextColor(t.TextMuted)
		ui.Row(c).Gap(6).AlignItems(ui.Center).Grow(1).Basis(0).MinWidth(0).Children(func() {
			if id != "" {
				kit.UserAvatar(c, id, 18)
			}
			ui.Text(c, id).SingleLine().FontSize(style.SizeBody).Font("monospace").Grow(1).Basis(0).MinWidth(0).Tooltip(id)
		})
	})
}

// shortID is the issue of a $exception event (props.short_id).
func shortID(props map[string]json.RawMessage) string {
	var s string
	if raw, ok := props["short_id"]; ok && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func join(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " " + b
}

func paren(s string) string {
	if s == "" {
		return ""
	}
	return "(" + s + ")"
}

func countryDisplay(code string) string {
	if code == "" {
		return ""
	}
	return kit.CountryLabel(code)
}
