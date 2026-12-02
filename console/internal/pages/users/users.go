// Package users is the 用户 page (M4-4): people active in the range,
// newest first, found by id prefix, by profile properties and by an event
// they did; a click opens the person (package user).
package users

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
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
	ID:      "users",
	Title:   "用户",
	Icon:    kit.IconUsers,
	Group:   nav.GroupAnalytics,
	Sources: nav.SourcesAnalytics,
	Build:   build,
}

const pageSize = 50

type spec struct {
	Search, Event string
	Bar           filterbar.State
}

func (s spec) key() string {
	b, _ := json.Marshal(struct {
		S, E, F string
	}{s.Search, s.Event, s.Bar.Key()})
	return string(b)
}

type state struct {
	pc   nav.PageContext
	meta filterbar.Meta

	search, event string
	bar           filterbar.State
	deb           filterbar.Debounced[spec]

	list     filterbar.Pager[api.Person]
	table    ui.ListState
	selected int
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc, selected: -1, deb: filterbar.Debounced[spec]{Delay: 400 * time.Millisecond}}
	s.list.Merge = func(have, page []api.Person) []api.Person {
		return anakit.AppendUnique(have, page, func(p api.Person) string { return p.DistinctID })
	}
	s.table.Key = func(i int) any {
		if i < len(s.list.Items) {
			return s.list.Items[i].DistinctID
		}
		return i
	}
	s.table.Selected = &s.selected
	return s.view
}

var columns = []ui.TableColumn{
	{Title: "用户", ID: "id", Width: 196, MinWidth: 120},
	{Title: "已识别", ID: "identified", Width: 60, MinWidth: 48},
	{Title: "首次活跃", ID: "first", Width: 126, MinWidth: 88},
	{Title: "最近活跃", ID: "last", Width: 100, MinWidth: 76},
	{Title: "事件数", ID: "events", Width: 66, MinWidth: 48, Align: ui.End},
	{Title: "崩溃", ID: "crashes", Width: 56, MinWidth: 44, Align: ui.End},
	{Title: "匿名 id", ID: "aliases", Width: 64, MinWidth: 48, Align: ui.End},
	{Title: "画像", ID: "props", MinWidth: 120},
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
	want := spec{Search: strings.TrimSpace(s.search), Event: strings.TrimSpace(s.event), Bar: s.bar.Clone()}
	sp := s.deb.Use(c, want.key(), want)
	rng, tz, slug := pc.Range(), pc.TZ(), p.Slug
	s.list.Use(c, pc, fmt.Sprint(slug, "|", rng.Key(), "|", sp.key(), "|", pc.RefreshGen()),
		func(ctx context.Context, cl *client.Client, cursor string) ([]api.Person, string, error) {
			f, to := rng.Ms(time.Now(), tz)
			r, err := cl.Persons(ctx, api.PersonsRequest{Filter: sp.Bar.Filter(slug, f, to, tz.String()), Search: sp.Search, Event: sp.Event, Cursor: cursor, Limit: pageSize})
			if err != nil {
				return nil, "", err
			}
			return r.Persons, r.NextCursor, nil
		})
	kit.Page(c, func() {
		kit.Card(c, func() {
			ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
				ui.SearchField(c, &s.search).Label("搜索用户").Placeholder("用户 id 或匿名 id 前缀").Width(240)
				ui.Text(c, "做过").FontSize(12).TextColor(t.TextMuted)
				filterbar.EventPicker(c, &s.meta, &s.event, "做过的事件", "任意事件")
			})
			filterbar.Bar(c, &s.meta, &s.bar)
		}).Label("用户条件")
		kit.TableCard(c, func() {
			s.list.View(c, pc, "这段时间没有匹配的用户", func(items []api.Person) { s.tableView(c, items) })
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("已加载 %s 人", widgets.FormatInt(float64(len(s.list.Items))))).FontSize(12).TextColor(t.TextMuted)
				switch {
				case s.list.LoadingMore():
					ui.Text(c, "正在加载下一页…").FontSize(12).TextColor(t.TextMuted)
				case s.list.Next != "":
					if ui.Button(c, "加载更多").Clicked() {
						s.list.More(pc)
					}
				}
				ui.Spacer(c)
				if len(s.list.Items) > 0 {
					filterbar.Took(c, s.list.Took, s.list.Loading())
				}
			})
		})
	})
}

func (s *state) tableView(c *ui.Context, items []api.Person) {
	t := c.Theme()
	tz := s.pc.TZ()
	now := time.Now()
	tbl := ui.Table(c, &s.table, columns, len(items), func(row, col int) {
		p := items[row]
		muted := t.TextMuted
		if row == s.selected {
			muted = t.AccentText
		}
		switch col {
		case 0:
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if p.DistinctID != "" {
					kit.UserAvatar(c, p.DistinctID, 20)
				}
				ui.Text(c, p.DistinctID).SingleLine().Font("monospace").FontSize(12)
			})
		case 1:
			if p.Identified {
				ui.Text(c, "是").SingleLine()
			} else {
				ui.Text(c, "匿名").SingleLine().TextColor(muted)
			}
		case 2:
			ui.Text(c, anakit.ShortTime(p.FirstSeenMs, tz)).SingleLine().Font("monospace").FontSize(12).Tooltip(anakit.FormatTime(p.FirstSeenMs, tz))
		case 3:
			ui.Text(c, anakit.Relative(p.LastSeenMs, now, tz)).SingleLine().Tooltip(anakit.FormatTime(p.LastSeenMs, tz))
		case 4:
			ui.Text(c, widgets.FormatInt(float64(p.EventCount))).SingleLine().FontFeatures(style.Tnum)
		case 5:
			if p.CrashCount > 0 {
				col := t.Danger
				if row == s.selected {
					col = t.AccentText
				}
				ui.Text(c, widgets.FormatInt(float64(p.CrashCount))).SingleLine().FontWeight(650).FontFeatures(style.Tnum).TextColor(col)
			} else {
				ui.Text(c, "—").SingleLine().TextColor(muted)
			}
		case 6:
			ui.Text(c, fmt.Sprint(len(p.Aliases))).SingleLine().FontFeatures(style.Tnum).TextColor(muted)
		case 7:
			ui.Text(c, anakit.PropSummary(p.Props, 3, 24, 100)).SingleLine().Font("monospace").FontSize(12).TextColor(muted)
		}
	}).Grow(1).Label("用户列表")
	if (tbl.Changed() || tbl.Submitted()) && s.selected >= 0 && s.selected < len(items) {
		id := items[s.selected].DistinctID
		s.selected = -1
		s.pc.Go("/users/" + url.PathEscape(id))
	}
	if s.table.AtEnd() {
		s.list.More(s.pc)
	}
}
