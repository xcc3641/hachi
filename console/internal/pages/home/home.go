// Package home is 总览: one card per starred project (特别关注) with the
// few numbers to care about — App / Web active people today and over 7
// days (never added up), new issues and regressions, the latest version's
// crash-free users — and the alerts that call for a look. A click on a
// card opens the project's 概览.
package home

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// ID is the page's ID; Path its path, the window's home.
const (
	ID   = "home"
	Path = "/" + ID
)

// Page is registered in pages.go.
var Page = nav.Page{
	ID:     ID,
	Title:  "总览",
	Icon:   kit.IconHome,
	Group:  nav.GroupHome,
	Global: true,
	Build:  build,
}

const poll = time.Minute

type state struct {
	pc  nav.PageContext
	res kit.Resource[map[string]*CardSummary]
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc, res: kit.Resource[map[string]*CardSummary]{Poll: poll}}
	return s.view
}

// starredProjects are the starred projects the token sees, in the order
// they were starred.
func (s *state) starredProjects() []api.Project {
	by := map[string]api.Project{}
	for _, p := range s.pc.Projects() {
		by[p.Slug] = p
	}
	var out []api.Project
	for _, slug := range s.pc.Starred() {
		if p, ok := by[slug]; ok {
			out = append(out, p)
		}
	}
	return out
}

func (s *state) view(c *ui.Context) {
	pc := s.pc
	projects := s.starredProjects()
	kit.ScrollPage(c, func() {
		if len(projects) == 0 {
			s.guide(c)
			return
		}
		s.use(c, projects)
		cards, hasCards := s.res.Value()
		by := map[string]api.Project{}
		var slugs []string
		alertProjects := 0
		worstAll := Fine
		for _, p := range projects {
			by[p.Slug] = p
			slugs = append(slugs, p.Slug)
			if hasCards {
				if v := cards[p.Slug]; v != nil && len(v.Alerts) > 0 {
					alertProjects++
					worstAll = max(worstAll, Worst(v.Alerts))
				}
			}
		}
		order := Order(slugs, func(slug string) Level {
			if hasCards {
				if v := cards[slug]; v != nil {
					return Worst(v.Alerts)
				}
			}
			return Fine
		})
		t := c.Theme()
		ui.Row(c).Gap(style.S2).AlignItems(ui.Center).Children(func() {
			ui.Text(c, fmt.Sprintf("特别关注 · %d 个项目", len(projects))).FontSize(style.SizeSmall).FontWeight(600).TextColor(t.TextMuted).SingleLine()
			ui.Spacer(c)
			if alertProjects > 0 {
				col := t.Warning
				if worstAll == Bad {
					col = t.Danger
				}
				ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, kit.IconIssues).Size(kit.IconSM, kit.IconSM).TextColor(col).Shrink(0)
					ui.Text(c, fmt.Sprintf("%d 个需关注", alertProjects)).FontSize(style.SizeTiny).FontWeight(600).TextColor(col).NoWrap()
				})
				ui.Text(c, "·").FontSize(style.SizeTiny).TextColor(t.TextMuted)
			}
			ui.Text(c, "今日按 "+pc.TZ().String()+" 计").FontSize(style.SizeTiny).TextColor(t.TextMuted).NoWrap()
		})
		if err := s.res.Err(); err != nil && !s.res.Loading() && !hasCards {
			kit.ErrorLine(c.Key("home-err"), err, s.res.Refresh)
		}
		ui.Row(c).Gap(style.S4).Wrap().AlignItems(ui.Stretch).Children(func() {
			for _, slug := range order {
				var v *CardSummary
				if hasCards {
					v = cards[slug]
				}
				s.cardView(c.Key("card-"+slug), by[slug], v)
			}
		})
	})
}

// use loads every starred project (plus App siblings) in one GET /v1/home/summary
// request, falling back to legacy per-project requests on older servers (404).
func (s *state) use(c *ui.Context, starred []api.Project) {
	pc := s.pc
	all := pc.Projects()
	tz := pc.TZ()
	slugs := HomeQuerySlugs(starred, all)
	var srcParts []string
	for _, p := range starred {
		srcParts = append(srcParts, p.Slug+"="+fmt.Sprint(p.Sources))
	}
	s.res.Fetch = func(ctx context.Context, cl *client.Client) (map[string]*CardSummary, error) {
		return fetchAll(ctx, cl, starred, all, slugs, tz, time.Now())
	}
	s.res.Use(c, pc, strings.Join(slugs, ","), strings.Join(srcParts, ";"), tz.String())
}

func fetchAll(ctx context.Context, cl *client.Client, starred, all []api.Project, slugs []string, tz *time.Location, now time.Time) (map[string]*CardSummary, error) {
	resp, err := cl.HomeSummary(ctx, api.HomeSummaryRequest{
		Projects: strings.Join(slugs, ","),
		TZ:       tz.String(),
	})
	if err == nil {
		bySlug := make(map[string]api.HomeProjectSummary, len(resp.Projects))
		for _, hp := range resp.Projects {
			bySlug[hp.Project] = hp
		}
		out := make(map[string]*CardSummary, len(starred))
		for _, p := range starred {
			if cs := CardSummaryFromHome(p, Siblings(p.Slug, all), bySlug); cs != nil {
				out[p.Slug] = cs
			}
		}
		return out, nil
	}
	if !client.IsCode(err, api.CodeNotFound) {
		return nil, err
	}
	// Fallback for older servers that do not expose GET /v1/home/summary yet.
	out := make(map[string]*CardSummary, len(starred))
	for _, p := range starred {
		cs, ferr := fetchLegacy(ctx, cl, p, Siblings(p.Slug, all), tz, now)
		if ferr != nil {
			return nil, ferr
		}
		out[p.Slug] = cs
	}
	return out, nil
}

// fetchLegacy reads one card against an older server without /v1/home/summary.
func fetchLegacy(ctx context.Context, cl *client.Client, p api.Project, sibs []string, tz *time.Location, now time.Time) (*CardSummary, error) {
	days := DayStarts(now, tz)
	bySource := &api.PropRef{Kind: api.PropColumn, Name: api.ColumnSource}
	people := func(slug string, src api.Source, from int64) (*api.TrendsResponse, error) {
		return cl.Trends(ctx, api.TrendsRequest{
			Filter:   api.Filter{Project: slug, FromMs: from, ToMs: now.UnixMilli(), TZ: tz.String(), Source: src},
			Series:   []api.TrendSeriesSpec{{}},
			Measure:  api.MeasureUniqueUsers,
			Interval: api.IntervalDay, Breakdown: bySource, Limit: len(api.Sources),
		})
	}
	weekFrom := now.Add(-7 * 24 * time.Hour).UnixMilli()
	byPlatform := &api.PropRef{Kind: api.PropColumn, Name: api.ColumnPlatform}
	appPlatforms := func(slug string, weekTotal float64) []PlatformShare {
		r, err := cl.Trends(ctx, api.TrendsRequest{
			Filter:    api.Filter{Project: slug, FromMs: weekFrom, ToMs: now.UnixMilli(), TZ: tz.String(), Source: api.SourceApp},
			Series:    []api.TrendSeriesSpec{{}},
			Measure:   api.MeasureUniqueUsers,
			Interval:  api.IntervalDay,
			Breakdown: byPlatform,
			Limit:     6,
		})
		if err != nil {
			return nil
		}
		return PlatformShares(r, weekTotal)
	}
	stats := func(slug string, src api.Source) (map[api.Source]SourceStat, error) {
		d, err := people(slug, src, days[0])
		if err != nil {
			return nil, err
		}
		w, err := people(slug, src, weekFrom)
		if err != nil {
			return nil, err
		}
		out := map[api.Source]SourceStat{}
		for _, s := range api.Sources {
			out[s] = StatOf(s, DayValues(d, s, days), Total(w, s))
		}
		return out, nil
	}
	srcs := p.Sources
	if len(srcs) == 0 {
		srcs = []api.Source{api.SourceApp}
	}
	own, err := stats(p.Slug, nav.SourceAll)
	if err != nil {
		return nil, err
	}
	out := &CardSummary{}
	app := false
	for _, src := range srcs {
		st := own[src]
		if src == api.SourceApp {
			app = true
			st.Platforms = appPlatforms(p.Slug, st.Week)
			for _, sib := range sibs {
				o, err := stats(sib, api.SourceApp)
				if err != nil {
					return nil, err
				}
				os := o[api.SourceApp]
				os.Platforms = appPlatforms(sib, os.Week)
				st.Add(os, sib)
			}
		}
		out.Sources = append(out.Sources, st)
	}
	if app {
		cr := &Crash{Rate: math.NaN()}
		is, err := cl.Issues(ctx, api.IssueListRequest{Project: p.Slug, Status: "all", FromMs: weekFrom, Limit: api.MaxLimit})
		if err != nil {
			return nil, err
		}
		CountIssues(cr, is.Issues, now)
		cf, err := cl.CrashFree(ctx, api.CrashFreeRequest{Filter: api.Filter{Project: p.Slug, FromMs: weekFrom, ToMs: now.UnixMilli(), TZ: tz.String()}, Limit: 10})
		if err != nil {
			return nil, err
		}
		if len(cf.Rows) > 0 {
			r := cf.Rows[0]
			cr.Version = VersionLabel(r)
			if r.CrashFreeRate != nil {
				cr.Rate = *r.CrashFreeRate
			}
		}
		out.Crash = cr
	}
	out.Alerts = Alerts(out.Sources, out.Crash)
	return out, nil
}

// --- the view ---

func (s *state) cardView(c *ui.Context, p api.Project, v *CardSummary) {
	pc := s.pc
	t := c.Theme()
	open := func() {
		pc.SetProject(p.Slug)
		pc.Go("/overview")
	}
	box := style.Card(t, ui.Column(c).Padding(style.S5).Gap(style.S4).MinWidth(308).Basis(336).Grow(1))
	box.Label(p.Name + " 特别关注卡片").Children(func() {
		ui.Row(c).Gap(style.S2).AlignItems(ui.Center).Children(func() {
			head := ui.ButtonBase(c).Label("打开 " + p.Slug + " 的概览").Tooltip("打开概览").
				Padding(2, 4).Gap(style.S3).AlignItems(ui.Center).Radius(style.RadiusControl).Grow(1).MinWidth(0).
				Transition(style.TransitionHover())
			if head.Hovered() {
				head.Background(t.SurfaceHover)
			}
			head.Children(func() {
				kit.ProjectAvatar(c, p, pc.ProjectIcon(p.Slug), 32)
				ui.Column(c).Gap(1).Grow(1).MinWidth(0).Children(func() {
					ui.Text(c, displayName(p)).FontSize(14).FontWeight(650).SingleLine()
					ui.Text(c, p.Slug).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
				})
				arr := ui.Icon(c, kit.IconArrow).Size(14, 14).TextColor(t.TextMuted).Shrink(0)
				arrOp := float32(0)
				if head.Hovered() {
					arrOp = 1
				}
				arr.Opacity(arr.AnimateTo("hover-arrow", arrOp, style.AnimMicroFade()))
			})
			if head.Clicked() {
				open()
			}
			if kit.StarButton(c, true, p.Slug) {
				pc.SetStarred(p.Slug, false)
			}
		})
		switch {
		case v == nil && s.res.Err() != nil && !s.res.Loading():
			kit.ErrorLine(c.Key("card-err"), s.res.Err(), s.res.Refresh)
			return
		case v == nil:
			cardSkeleton(c.Key("card-skel"))
			return
		}
		ui.Column(c.Key("card-body")).Gap(style.S4).Transition(style.TransitionReveal()).Children(func() {
			if err := s.res.Err(); err != nil && !s.res.Loading() {
				kit.ErrorLine(c, err, s.res.Refresh)
			}
			ui.Row(c).Gap(style.S4).AlignItems(ui.Stretch).Children(func() {
				compact := len(v.Sources) > 1
				for i, st := range v.Sources {
					if i > 0 {
						ui.Box(c).Width(1).Background(style.Hairline(t))
					}
					sourceBlock(c, st, compact)
				}
			})
			if v.Crash != nil {
				hairline(c)
				crashRow(c, *v.Crash)
			}
			extra := extraAlerts(v.Alerts, v.Crash != nil)
			switch {
			case len(v.Alerts) == 0:
				hairline(c)
				alertList(c, nil)
			case len(extra) > 0:
				hairline(c)
				alertList(c, extra)
			}
		})
	})
}

func displayName(p api.Project) string {
	if p.Name == "" {
		return p.Slug
	}
	return p.Name
}

func hairline(c *ui.Context) {
	ui.Box(c).Height(1).Background(style.Hairline(c.Theme()))
}

func cardSkeleton(c *ui.Context) {
	t := c.Theme()
	fill := style.Skeleton(t)
	style.SkeletonPulse(ui.Column(c).Gap(style.S3).Label("正在加载")).Children(func() {
		ui.Column(c).Gap(8).Padding(12).Radius(10).Background(t.Surface.Alpha(0.5)).Children(func() {
			ui.Box(c).Width(84).Height(12).Radius(6).Background(fill)
			ui.Box(c).Width(116).Height(26).Radius(6).Background(fill)
			ui.Box(c).WidthPercent(70).Height(10).Radius(5).Background(fill)
			ui.Box(c).WidthPercent(100).Height(24).Radius(6).Background(fill)
		})
		ui.Row(c).Gap(style.S2).AlignItems(ui.Stretch).Children(func() {
			for range 3 {
				ui.Box(c).Height(42).Radius(8).Grow(1).Background(fill)
			}
		})
	})
}

// sourceBlock is one source's people directly on the card surface: label
// paired with period delta, today's hero number, 7-day total, and a
// full-width 14-day sparkline with dashed mean reference.
func sourceBlock(c *ui.Context, st SourceStat, compact bool) {
	t := c.Theme()
	pal := widgets.PaletteFor(t)
	col := pal.Color(0)
	if st.Source == api.SourceWeb {
		col = pal.Color(1)
	}
	title := sourceName(st.Source) + " 活跃"
	numSize := style.SizeNumber
	if compact {
		title = sourceName(st.Source)
		numSize = 24
	}
	ui.Column(c).Gap(6).Grow(1).Basis(0).MinWidth(0).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, kit.SourceIcon(st.Source)).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, title).FontSize(style.SizeSmall).FontWeight(500).TextColor(t.TextMuted).SingleLine().Grow(1).MinWidth(0)
			if ch, ok := Change(st); ok {
				dc := t.TextMuted
				arrow := "— "
				switch {
				case ch > 0.005:
					dc, arrow = t.Success, "▲ "
				case ch < -0.005:
					dc, arrow = t.Danger, "▼ "
				}
				ui.Text(c, fmt.Sprintf("%s%.0f%%", arrow, math.Abs(ch)*100)).FontSize(11.5).FontWeight(600).FontFeatures(style.Tnum).
					TextColor(dc).NoWrap().Tooltip("昨日比上周同日").Shrink(0)
			}
		})
		if compact {
			ui.Row(c).Gap(5).AlignItems(ui.Baseline).Children(func() {
				ui.Text(c, count(st.Today)).FontSize(22).FontWeight(700).LetterSpacing(-0.5).FontFeatures(style.Tnum).NoWrap()
				ui.Text(c, "DAU").FontSize(10.5).TextColor(t.TextMuted).NoWrap().Tooltip("今日去重活跃")
			})
			subParts := []string{"WAU " + count(st.Week)}
			if !math.IsNaN(st.Month) {
				subParts = append(subParts, "MAU "+count(st.Month))
			}
			subLine := strings.Join(subParts, " · ")
			ui.Text(c, subLine).FontSize(style.SizeTiny).FontFeatures(style.Tnum).TextColor(t.TextMuted).SingleLine().MinWidth(0).Tooltip(subLine)
		} else {
			ui.Row(c).Gap(style.S4).AlignItems(ui.End).Children(func() {
				ui.Column(c).Gap(1).Shrink(0).Children(func() {
					ui.Text(c, count(st.Today)).FontSize(numSize).FontWeight(700).LetterSpacing(-0.6).FontFeatures(style.Tnum).NoWrap()
					ui.Text(c, "DAU").FontSize(10.5).TextColor(t.TextMuted).NoWrap().Tooltip("今日去重活跃")
				})
				ui.Column(c).Gap(1).Grow(1).Basis(0).MinWidth(0).Children(func() {
					ui.Text(c, count(st.Week)).FontSize(15).FontWeight(650).FontFeatures(style.Tnum).SingleLine()
					ui.Text(c, "WAU").FontSize(10.5).TextColor(t.TextMuted).SingleLine().Tooltip("近 7 天去重活跃")
				})
				if !math.IsNaN(st.Month) {
					ui.Column(c).Gap(1).Grow(1).Basis(0).MinWidth(0).Children(func() {
						ui.Text(c, count(st.Month)).FontSize(15).FontWeight(650).FontFeatures(style.Tnum).SingleLine()
						ui.Text(c, "MAU").FontSize(10.5).TextColor(t.TextMuted).SingleLine().Tooltip("近 30 天去重活跃")
					})
				}
			})
		}
		if len(st.Merged) > 0 {
			sub := "含 " + strings.Join(st.Merged, "、")
			ui.Text(c, sub).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine().MinWidth(0).Tooltip(sub)
		}
		if len(st.Daily) > 1 {
			widgets.Sparkline(c, st.Daily, col, 0, 28)
		}
		if st.Source == api.SourceApp && len(st.Platforms) > 0 {
			if HasPlatformBreakdownMetrics(st.Platforms) {
				platformActiveList(c, st.Platforms, compact)
			} else if line, tip := PlatformSummary(st.Platforms, 2); line != "" {
				ui.Text(c, line).FontSize(style.SizeTiny).FontFeatures(style.Tnum).TextColor(t.TextMuted).SingleLine().MinWidth(0).
					Tooltip(tip)
			}
		}
	})
}

// platformActiveList renders compact per-platform DAU / WAU / MAU rows under
// the App sparkline using kit's canonical platform icons and Coral colors.
func platformActiveList(c *ui.Context, shares []PlatformShare, compact bool) {
	t := c.Theme()
	maxRows := 3
	if compact {
		maxRows = 2
	}
	shown := shares
	if len(shown) > maxRows {
		shown = shares[:maxRows]
	}
	ui.Column(c).Gap(4).Margin(2, 0, 0, 0).Children(func() {
		for i, p := range shown {
			pm := kit.LookupPlatform(p.Raw)
			pCol := kit.PlatformColor(p.Raw, t.TextMuted)
			tip := fmt.Sprintf("%s · 今日 %s · 7 天 %s（%.1f%%）· 30 天 %s",
				p.Label, count(p.DAU), count(p.WAU), p.Share*100, count(p.MAU))
			ui.Row(c.Key(i)).Gap(6).AlignItems(ui.Center).Tooltip(tip).Children(func() {
				ui.Box(c).Size(6, 6).Radius(3).Background(pCol).Shrink(0)
				ui.Icon(c, pm.Icon).Size(12, 12).TextColor(t.TextMuted).Shrink(0)
				ui.Text(c, p.Label).FontSize(style.SizeTiny).FontWeight(500).SingleLine().Grow(1).MinWidth(0)
				ui.Text(c, fmt.Sprintf("%s / %s / %s", count(p.DAU), count(p.WAU), count(p.MAU))).
					FontSize(style.SizeTiny).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap().Shrink(0)
			})
		}
		if len(shares) > len(shown) {
			ui.Text(c, fmt.Sprintf("另有 %d 个平台", len(shares)-len(shown))).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
		}
	})
}

// crashRow is the App's 7-day crash metrics in three clean unboxed columns.
func crashRow(c *ui.Context, cr Crash) {
	t := c.Theme()
	ui.Column(c).Gap(8).Children(func() { crashCells(c, t, cr) })
}

func crashCells(c *ui.Context, t *ui.Theme, cr Crash) {
	cell := func(label, value string, col ui.Color, note string) {
		ui.Column(c).Gap(2).Grow(1).Basis(0).MinWidth(0).Children(func() {
			ui.Text(c, label).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
			ui.Text(c, value).FontSize(16).FontWeight(650).FontFeatures(style.Tnum).TextColor(col).SingleLine()
			if note != "" {
				ui.Text(c, note).FontSize(10.5).FontFeatures(style.Tnum).TextColor(t.TextMuted).SingleLine()
			}
		})
	}
	ui.Text(c, "崩溃 · 近 7 天").FontSize(style.SizeTiny).FontWeight(500).TextColor(t.TextMuted)
	ui.Row(c).Gap(style.S3).AlignItems(ui.Start).Children(func() {
		newCol := t.Text
		if cr.New24 > 0 {
			newCol = t.Warning
		}
		newNote := ""
		if cr.New24 > 0 {
			newNote = fmt.Sprintf("24h +%d", cr.New24)
		}
		cell("新 issue", fmt.Sprint(cr.New7), newCol, newNote)

		regCol := t.Text
		if cr.Regressed7 > 0 {
			regCol = t.Danger
		}
		regNote := ""
		if cr.Regressed24 > 0 {
			regNote = fmt.Sprintf("24h +%d", cr.Regressed24)
		}
		cell("回归", fmt.Sprint(cr.Regressed7), regCol, regNote)

		rate, rc := "—", t.TextMuted
		if !math.IsNaN(cr.Rate) {
			rate, rc = widgets.Percent.Full(cr.Rate), t.Text
			switch {
			case cr.Rate < CrashBad:
				rc = t.Danger
			case cr.Rate < CrashWarn:
				rc = t.Warning
			}
		}
		cell("无崩溃率", rate, rc, cr.Version)
	})
}

// extraAlerts drops alerts already surfaced verbatim in the crash cells
// above (24h regression count and crash-free rate) so the card never
// repeats the same fact twice.
func extraAlerts(alerts []Alert, hasCrash bool) []Alert {
	if !hasCrash {
		return alerts
	}
	var out []Alert
	for _, a := range alerts {
		if strings.Contains(a.Text, "个 issue 回归") || strings.HasPrefix(a.Text, "无崩溃用户率") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// alertList is the card's non-redundant alerts, or a quiet 一切正常.
func alertList(c *ui.Context, alerts []Alert) {
	t := c.Theme()
	if len(alerts) == 0 {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, kit.IconCircleCheck).Size(kit.IconSM, kit.IconSM).TextColor(t.Success).Shrink(0)
			ui.Text(c, "一切正常").FontSize(style.SizeSmall).TextColor(t.TextMuted)
		})
		return
	}
	ui.Column(c).Gap(6).Children(func() {
		for i, a := range alerts {
			col := t.Warning
			if a.Level == Bad {
				col = t.Danger
			}
			ui.Row(c.Key(i)).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, kit.IconIssues).Size(kit.IconSM, kit.IconSM).TextColor(col).Shrink(0)
				ui.Text(c, a.Text).FontSize(style.SizeSmall).TextColor(t.Text).Grow(1).MinWidth(0)
			}).Role(ui.RoleAlert)
		}
	})
}

// guide is the page without a starred project: what starring does and
// every project with its star, to star from here.
func (s *state) guide(c *ui.Context) {
	pc := s.pc
	t := c.Theme()
	ui.Column(c).Grow(1).AlignItems(ui.Center).Padding(style.S8, 0).Children(func() {
		style.Card(t, ui.Column(c).Width(520).Padding(style.S6).Gap(style.S4)).Children(func() {
			ui.Column(c).Gap(style.S2).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, kit.IconStarOn).Size(kit.IconXL, kit.IconXL).TextColor(style.Accent)
				ui.Text(c, "还没有特别关注的项目").FontSize(16).FontWeight(650)
				ui.Text(c, "点项目旁的 ☆，它就会在这里占一张卡：活跃、崩溃和异常提醒一眼看完。侧栏的项目切换器、设置 → 项目和每个项目页的标题旁都能点。").
					FontSize(style.SizeSmall).TextColor(t.TextMuted).TextAlign(ui.Center)
			})
			ui.Box(c).Height(1).Background(style.Hairline(t))
			ui.Column(c).Gap(2).Children(func() {
				for _, p := range pc.Projects() {
					if p.Disabled {
						continue
					}
					slug := p.Slug
					ui.Row(c.Key("guide-"+slug)).Gap(style.S3).Padding(6, 4).AlignItems(ui.Center).Children(func() {
						kit.ProjectAvatar(c, p, pc.ProjectIcon(slug), 26)
						ui.Text(c, displayName(p)).FontSize(style.SizeBody).Grow(1).MinWidth(0).SingleLine()
						if kit.StarButton(c, false, slug) {
							pc.SetStarred(slug, true)
						}
					})
				}
			})
		})
	})
}
