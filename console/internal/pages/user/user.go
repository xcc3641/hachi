// Package user is one person (M4-4, X3): the profile with the
// properties of the person and of each merged anonymous id apart, the
// aliases, and the timeline of events and crashes, by day, loading older
// weeks on demand.
package user

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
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
	ID:     "user",
	Title:  "用户详情",
	Group:  nav.GroupNone,
	Path:   "/users/{id}",
	Parent: "users",
	Build:  build,
}

const (
	week     = 7 * 24 * time.Hour
	pageSize = 100
	// lookBack is how far the timeline goes back at most (the events
	// kept in ClickHouse go further, but a person's page stops here).
	lookBack = 400 * 24 * time.Hour
)

type state struct {
	pc nav.PageContext
	id string

	person  kit.Resource[*api.Person]
	partial bool
	tl      filterbar.Pager[api.TimelineItem]
	list    ui.ListState
	rows    []anakit.TimelineRow
	rowsN   int
	onlyCr  bool
	rowsCr  bool
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc, id: pc.Param("id")}
	s.tl.Merge = anakit.MergeTimeline
	s.list.Header = func(i int) bool { return i < len(s.rows) && s.rows[i].Item == nil }
	return s.view
}

// cursor is the pager's cursor: the week asked [from, to) and the
// server's cursor in it.
type cursor struct {
	from, to int64
	server   string
}

func (c cursor) String() string { return fmt.Sprintf("%d|%d|%s", c.from, c.to, c.server) }

func parseCursor(s string) (cursor, bool) {
	parts := strings.SplitN(s, "|", 3)
	if len(parts) != 3 {
		return cursor{}, false
	}
	f, err1 := strconv.ParseInt(parts[0], 10, 64)
	t, err2 := strconv.ParseInt(parts[1], 10, 64)
	return cursor{f, t, parts[2]}, err1 == nil && err2 == nil
}

func (s *state) view(c *ui.Context) {
	pc := s.pc
	p := pc.Project()
	if p == nil {
		kit.EmptyState(c, "没有项目")
		return
	}
	slug, id := p.Slug, s.id
	s.person.Fetch = func(ctx context.Context, cl *client.Client) (*api.Person, error) {
		return cl.Person(ctx, id, api.PersonRequest{Project: slug})
	}
	s.person.Use(c, pc, slug)
	var firstSeen int64
	if v, ok := s.person.Value(); ok {
		firstSeen = v.FirstSeenMs
	}
	s.tl.Use(c, pc, fmt.Sprint(slug, "|", pc.RefreshGen()), func(ctx context.Context, cl *client.Client, cur string) ([]api.TimelineItem, string, error) {
		return s.fetch(ctx, cl, slug, id, cur, firstSeen)
	})
	if len(s.tl.Items) != s.rowsN || s.onlyCr != s.rowsCr {
		items := s.tl.Items
		if s.onlyCr {
			var filtered []api.TimelineItem
			for _, it := range items {
				if it.Kind == api.TimelineCrash || it.Crash != nil {
					filtered = append(filtered, it)
				}
			}
			items = filtered
		}
		s.rows, s.rowsN, s.rowsCr = anakit.ByDay(items, pc.TZ()), len(s.tl.Items), s.onlyCr
	}
	ui.Row(c).Grow(1).Padding(style.S6).Gap(style.S4).AlignItems(ui.Stretch).Children(func() {
		ui.Scroll(c).Width(360).Shrink(0).Children(func() {
			ui.Column(c).Gap(style.S4).Children(func() { s.profile(c) })
		})
		kit.Card(c, func() { s.timeline(c) }).Grow(1).Basis(0).MinWidth(0).Label("时间线")
	})
}

// fetch is a page of the timeline: in the week of the cursor, then the
// weeks before, skipping empty ones, down to the person's first event.
func (s *state) fetch(ctx context.Context, cl *client.Client, slug, id, cur string, firstSeen int64) ([]api.TimelineItem, string, error) {
	now := time.Now()
	k, ok := parseCursor(cur)
	if !ok {
		to := now.Add(10 * time.Minute).UnixMilli()
		k = cursor{from: to - week.Milliseconds(), to: to}
	}
	floor := now.Add(-lookBack).UnixMilli()
	if firstSeen > 0 {
		floor = max(floor, firstSeen-time.Minute.Milliseconds())
	}
	for {
		r, err := cl.PersonTimeline(ctx, id, api.TimelineRequest{Project: slug, FromMs: k.from, ToMs: k.to, Cursor: k.server, Limit: pageSize})
		if err != nil {
			return nil, "", err
		}
		partial := r.Partial
		s.pc.Post(func() { s.partial = partial })
		if r.NextCursor != "" {
			return r.Items, cursor{k.from, k.to, r.NextCursor}.String(), nil
		}
		if k.from <= floor || partial {
			return r.Items, "", nil
		}
		older := cursor{from: k.from - week.Milliseconds(), to: k.from}
		if len(r.Items) > 0 {
			return r.Items, older.String(), nil
		}
		k = older
	}
}

func (s *state) profile(c *ui.Context) {
	t := c.Theme()
	tz := s.pc.TZ()
	kit.Card(c, func() {
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			kit.UserAvatar(c, s.id, 32)
			ui.Text(c, s.id).FontWeight(650).FontSize(16).Font("monospace").Selectable().Grow(1).MinWidth(0)
			if ui.Button(c, "复制").Tooltip("复制用户 ID").Clicked() {
				s.pc.Copy(s.id)
				s.pc.Toast("已复制 " + s.id)
			}
		})
		s.person.View(c, func(p *api.Person) {
			if p.DistinctID != s.id {
				ui.Text(c, "这是 "+p.DistinctID+" 的匿名 id").FontSize(12).TextColor(t.TextMuted)
			}
			tag, col := "已识别", t.Success
			if !p.Identified {
				tag, col = "匿名用户（没有画像）", t.TextMuted
			}
			ui.Text(c, tag).FontSize(12).TextColor(col)
			ui.Column(c).Gap(3).Selectable().Children(func() {
				kit.KeyValue(c, "首次活跃", anakit.FormatTime(p.FirstSeenMs, tz))
				kit.KeyValue(c, "最近活跃", anakit.FormatTime(p.LastSeenMs, tz))
				kit.KeyValue(c, "事件数", widgets.FormatInt(float64(p.EventCount)))
				kit.KeyValue(c, "崩溃数", widgets.FormatInt(float64(p.CrashCount)))
			})
		})
	}).Label("用户")
	p, ok := s.person.Value()
	if !ok {
		return
	}
	kit.Card(c, func() {
		ui.Text(c, "画像属性").FontWeight(600).FontSize(13)
		props(c, p.Props, "没有画像属性")
		for _, a := range sortedKeys(p.AliasProps) {
			ui.Text(c, "来自匿名 id "+a).FontSize(12).Bold().TextColor(t.TextMuted).Margin(6, 0, 0, 0)
			props(c, p.AliasProps[a], "—")
		}
	}).Label("画像属性")
	kit.Card(c, func() {
		ui.Text(c, fmt.Sprintf("别名（%d）", len(p.Aliases))).FontWeight(600).FontSize(13)
		if len(p.Aliases) == 0 {
			ui.Text(c, "没有归并进来的匿名 id").FontSize(12).TextColor(t.TextMuted)
		}
		ui.Column(c).Gap(4).Selectable().Children(func() {
			for i, a := range p.Aliases {
				ui.Row(c.Key(i)).Gap(6).AlignItems(ui.Center).Children(func() {
					kit.UserAvatar(c, a, 16)
					ui.Text(c, a).Font("monospace").FontSize(12)
				})
			}
		})
	}).Label("别名")
}

func props(c *ui.Context, m map[string]json.RawMessage, empty string) {
	if len(m) == 0 {
		ui.Text(c, empty).FontSize(12).TextColor(c.Theme().TextMuted)
		return
	}
	ui.Column(c).Gap(3).Selectable().Children(func() {
		for _, k := range sortedKeys(m) {
			val := anakit.ValueText(m[k])
			if (strings.EqualFold(k, "country") || k == "$geoip_country_code") && val != "" {
				val = kit.CountryLabel(val)
			}
			kit.KeyValue(c, k, val)
		}
	})
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (s *state) timeline(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		filterbar.Title(c, "时间线 · 事件和崩溃").Grow(1)
		mode := 0
		if s.onlyCr {
			mode = 1
		}
		if ui.Segmented(c, &mode, "全部", "只看崩溃").Label("时间线筛选").Changed() {
			s.onlyCr = mode == 1
		}
		if len(s.tl.Items) > 0 {
			filterbar.Took(c, s.tl.Took, s.tl.Loading())
		}
	})
	if s.partial {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, kit.IconIssues).Size(kit.IconSM, kit.IconSM).TextColor(t.Warning).Shrink(0)
			ui.Text(c, "ClickHouse 不可用，只显示崩溃").FontSize(12).TextColor(t.Warning).Role(ui.RoleAlert)
		})
	}
	s.tl.View(c, s.pc, "最近没有事件", func([]api.TimelineItem) {
		ui.List(c, &s.list, len(s.rows), func(i int) { s.row(c, s.rows[i]) }).Grow(1).Label("时间线列表")
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, fmt.Sprintf("%d 条", len(s.tl.Items))).FontSize(12).TextColor(t.TextMuted)
			switch {
			case s.tl.LoadingMore():
				ui.Text(c, "正在加载更早的…").FontSize(12).TextColor(t.TextMuted)
			case s.tl.Next != "":
				if ui.Button(c, "加载更早").Clicked() {
					s.tl.More(s.pc)
				}
			default:
				ui.Text(c, "已到最早").FontSize(12).TextColor(t.TextMuted)
			}
		})
	})
}

func (s *state) row(c *ui.Context, r anakit.TimelineRow) {
	t := c.Theme()
	if r.Item == nil {
		ui.Row(c).Padding(8, 6, 4, 6).Background(t.Background).Children(func() {
			ui.Text(c, r.Day).Bold().FontSize(12).TextColor(t.TextMuted)
		})
		return
	}
	it := r.Item
	clock := time.UnixMilli(it.TS).In(s.pc.TZ()).Format("15:04:05")
	if it.Crash != nil {
		cr := it.Crash
		row := ui.Row(c).Gap(10).MinHeight(30).Padding(6, 8).Radius(style.RadiusChip).AlignItems(ui.Center).
			Cursor(ui.CursorPointer).Transition(style.TransitionHover())
		if row.Hovered() {
			row.Background(t.SurfaceHover)
		}
		row.Children(func() {
			ui.Text(c, clock).Font("monospace").FontSize(12).TextColor(t.TextMuted).Width(64).Shrink(0)
			ui.Text(c, "崩溃").FontSize(11).Bold().TextColor(t.Danger).Width(40).Shrink(0)
			ui.Text(c, cr.ShortID).Font("monospace").FontSize(12).FontWeight(600).NoWrap().Shrink(0)
			title := cr.Title
			if title == "" {
				title = "（没有摘要）"
			}
			ui.Text(c, title).SingleLine().FontWeight(550).Grow(1).MinWidth(0)
			ui.Text(c, join(string(cr.Level), cr.Release)).FontSize(11).TextColor(t.TextMuted).NoWrap().Shrink(0)
		}).Role(ui.RoleButton).Label("打开 " + cr.ShortID)
		if row.Clicked() && cr.ShortID != "" {
			s.pc.OpenIssue(cr.ShortID)
		}
		return
	}
	e := it.Event
	if e == nil {
		return
	}
	ui.Row(c).Gap(10).Padding(5, 6).AlignItems(ui.Center).Children(func() {
		ui.Text(c, clock).Font("monospace").FontSize(12).TextColor(t.TextMuted).Width(64).Shrink(0)
		ui.Text(c, "事件").FontSize(11).TextColor(t.TextMuted).Width(40).Shrink(0)
		ui.Text(c, e.Name).SingleLine().Width(140).Shrink(0)
		ui.Text(c, anakit.PropSummary(e.Props, 4, 24, 110)).SingleLine().Font("monospace").FontSize(12).TextColor(t.TextMuted).Grow(1).MinWidth(0)
		if e.Platform != "" {
			pm := kit.LookupPlatform(e.Platform)
			ui.Row(c).Gap(5).AlignItems(ui.Center).Shrink(0).Children(func() {
				ui.Icon(c, pm.Icon).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
				ui.Text(c, join(pm.Label, e.AppVersion)).FontSize(11).TextColor(t.TextMuted).NoWrap().Shrink(0)
			})
		} else if e.AppVersion != "" {
			ui.Text(c, e.AppVersion).FontSize(11).TextColor(t.TextMuted).NoWrap().Shrink(0)
		}
	})
}

func join(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " · " + b
}
