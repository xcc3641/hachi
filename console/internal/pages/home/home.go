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

// summary is what a card shows, read by fetch.
type summary struct {
	sources []SourceStat
	crash   *Crash // nil for a project without an App
	alerts  []Alert
}

type card struct {
	res kit.Resource[*summary]
}

type state struct {
	pc    nav.PageContext
	cards map[string]*card
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc, cards: map[string]*card{}}
	return s.view
}

func (s *state) card(slug string) *card {
	cd := s.cards[slug]
	if cd == nil {
		cd = &card{res: kit.Resource[*summary]{Poll: poll}}
		s.cards[slug] = cd
	}
	return cd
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
		by := map[string]api.Project{}
		var slugs []string
		alertProjects := 0
		worstAll := Fine
		for _, p := range projects {
			by[p.Slug] = p
			slugs = append(slugs, p.Slug)
			s.use(c, p)
			if v, ok := s.card(p.Slug).res.Value(); ok && len(v.alerts) > 0 {
				alertProjects++
				worstAll = max(worstAll, Worst(v.alerts))
			}
		}
		order := Order(slugs, func(slug string) Level {
			if v, ok := s.card(slug).res.Value(); ok {
				return Worst(v.alerts)
			}
			return Fine
		})
		t := c.Theme()
		kit.SectionHeader(c, kit.IconStar, fmt.Sprintf("特别关注 · %d 个项目", len(projects)), func() {
			if alertProjects > 0 {
				col := t.Warning
				if worstAll == Bad {
					col = t.Danger
				}
				kit.Chip(c, fmt.Sprintf("%d 个需关注", alertProjects), col)
			}
			ui.Text(c, "今日按 "+pc.TZ().String()+" 计 · 每分钟刷新").FontSize(style.SizeTiny).TextColor(t.TextMuted)
		})
		ui.Row(c).Gap(style.S4).Wrap().AlignItems(ui.Stretch).Children(func() {
			for _, slug := range order {
				s.cardView(c.Key("card-"+slug), by[slug])
			}
		})
	})
}

// use starts the card's request.
func (s *state) use(c *ui.Context, p api.Project) {
	pc := s.pc
	sibs := Siblings(p.Slug, pc.Projects())
	tz := pc.TZ()
	cd := s.card(p.Slug)
	cd.res.Fetch = func(ctx context.Context, cl *client.Client) (*summary, error) {
		return fetch(ctx, cl, p, sibs, tz, time.Now())
	}
	cd.res.Use(c, pc, p.Slug, strings.Join(sibs, ","), tz.String(), fmt.Sprint(p.Sources))
}

// fetch reads a card: daily and 7-day people by source, the siblings'
// App people, the issues of the last 7 days and the latest version's
// crash-free users.
func fetch(ctx context.Context, cl *client.Client, p api.Project, sibs []string, tz *time.Location, now time.Time) (*summary, error) {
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
	out := &summary{}
	app := false
	for _, src := range srcs {
		st := own[src]
		if src == api.SourceApp {
			app = true
			for _, sib := range sibs {
				o, err := stats(sib, api.SourceApp)
				if err != nil {
					return nil, err
				}
				st.Add(o[api.SourceApp], sib)
			}
		}
		out.sources = append(out.sources, st)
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
		out.crash = cr
	}
	out.alerts = Alerts(out.sources, out.crash)
	return out, nil
}

// --- the view ---

func (s *state) cardView(c *ui.Context, p api.Project) {
	pc := s.pc
	t := c.Theme()
	cd := s.card(p.Slug)
	open := func() {
		pc.SetProject(p.Slug)
		pc.Go("/overview")
	}
	box := style.Card(t, ui.Column(c).Padding(style.S5).Gap(style.S3).MinWidth(296).Basis(308).Grow(1))
	box.Label(p.Name + " 特别关注卡片").Children(func() {
		ui.Row(c).Gap(style.S3).AlignItems(ui.Center).Children(func() {
			kit.ProjectAvatar(c, p, pc.ProjectIcon(p.Slug), 36)
			ui.Column(c).Gap(2).Grow(1).MinWidth(0).Children(func() {
				ui.Text(c, displayName(p)).FontSize(15).FontWeight(650).SingleLine()
				ui.Text(c, p.Slug).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
			})
			if kit.StarButton(c, true, p.Slug) {
				pc.SetStarred(p.Slug, false)
			}
			go_ := ui.ButtonBase(c).Label("打开 " + p.Slug + " 的概览").Tooltip("打开概览").Padding(4, 8).Gap(4).AlignItems(ui.Center).Radius(style.RadiusChip)
			if go_.Hovered() {
				go_.Background(t.SurfaceHover)
			}
			go_.Children(func() {
				ui.Text(c, "概览").FontSize(style.SizeTiny).FontWeight(500).TextColor(t.TextMuted)
				ui.Icon(c, kit.IconArrow).Size(13, 13).TextColor(t.TextMuted)
			})
			if go_.Clicked() {
				open()
			}
		})
		v, ok := cd.res.Value()
		switch {
		case !ok && cd.res.Err() != nil && !cd.res.Loading():
			kit.ErrorLine(c, cd.res.Err(), cd.res.Refresh)
			return
		case !ok:
			cardSkeleton(c)
			return
		}
		if err := cd.res.Err(); err != nil && !cd.res.Loading() {
			kit.ErrorLine(c, err, cd.res.Refresh)
		}
		ui.Row(c).Gap(style.S3).AlignItems(ui.Stretch).Children(func() {
			compact := len(v.sources) > 1
			for _, st := range v.sources {
				sourceBlock(c, st, compact)
			}
		})
		if v.crash != nil {
			hairline(c)
			crashRow(c, *v.crash)
		}
		ui.Spacer(c)
		hairline(c)
		alertList(c, v.alerts)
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
	ui.Column(c).Gap(style.S3).Label("正在加载").Children(func() {
		ui.Column(c).Gap(8).Padding(12).Radius(10).Background(t.Surface.Alpha(0.5)).Children(func() {
			ui.Box(c).Width(84).Height(12).Radius(6).Background(fill)
			ui.Box(c).Width(116).Height(26).Radius(6).Background(fill)
			ui.Box(c).WidthPercent(70).Height(10).Radius(5).Background(fill)
			ui.Box(c).WidthPercent(100).Height(24).Radius(6).Background(fill)
		})
		ui.Row(c).Gap(style.S2).AlignItems(ui.Stretch).MinHeight(72).Children(func() {
			for range 3 {
				ui.Box(c).Height(42).Radius(8).Grow(1).Background(fill)
			}
		})
	})
}

// sourceBlock is one source's people in a compact KPI panel: semantic
// icon + weekly delta pill at top, today's hero number, 7-day & yesterday
// figures, and a full-width 14-day sparkline.
func sourceBlock(c *ui.Context, st SourceStat, compact bool) {
	t := c.Theme()
	pal := widgets.PaletteFor(t)
	col := pal.Color(0)
	ic := kit.IconSmartphone
	if st.Source == api.SourceWeb {
		col = pal.Color(1)
		ic = kit.IconGlobe
	}
	title := sourceName(st.Source) + " 活跃"
	if compact {
		title = sourceName(st.Source)
	}
	ui.Column(c).Gap(6).Padding(10, 12).Radius(10).Background(t.Surface.Alpha(0.55)).MinHeight(140).Grow(1).Basis(0).MinWidth(0).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(20, 20).Radius(5).Background(col.Alpha(0.13)).Center().Shrink(0).Children(func() {
				ui.Icon(c, ic).Size(12, 12).TextColor(col)
			})
			ui.Text(c, title).FontSize(style.SizeSmall).FontWeight(600).TextColor(t.TextMuted).SingleLine().Grow(1).MinWidth(0)
			if ch, ok := Change(st); ok {
				dc := t.TextMuted
				arrow := "— "
				switch {
				case ch > 0.005:
					dc, arrow = t.Success, "▲ "
				case ch < -0.005:
					dc, arrow = t.Danger, "▼ "
				}
				ui.Text(c, fmt.Sprintf("%s%.0f%%", arrow, math.Abs(ch)*100)).FontSize(10.5).FontWeight(600).FontFeatures(style.Tnum).
					Padding(1, 5).Radius(5).TextColor(dc).Background(dc.Alpha(0.12)).NoWrap().Tooltip("昨日比上周同日")
			}
		})
		ui.Row(c).Gap(6).AlignItems(ui.Baseline).Children(func() {
			ui.Text(c, count(st.Today)).FontSize(style.SizeNumber).FontWeight(700).LetterSpacing(-0.5).FontFeatures(style.Tnum).NoWrap()
			ui.Text(c, "今日").FontSize(style.SizeTiny).TextColor(t.TextMuted)
		})
		if compact {
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, "7 天 "+count(st.Week)).FontSize(style.SizeTiny).FontWeight(500).FontFeatures(style.Tnum).TextColor(t.Text).NoWrap()
				ui.Text(c, "昨日 "+count(st.Yesterday)).FontSize(style.SizeTiny).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
			})
		} else {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "7 天 "+count(st.Week)).FontSize(style.SizeTiny).FontWeight(500).FontFeatures(style.Tnum).TextColor(t.Text).NoWrap()
				ui.Text(c, "·").FontSize(style.SizeTiny).TextColor(t.TextMuted)
				ui.Text(c, "昨日 "+count(st.Yesterday)).FontSize(style.SizeTiny).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
			})
		}
		if len(st.Merged) > 0 {
			ui.Text(c, "含 "+strings.Join(st.Merged, "、")).FontSize(10.5).TextColor(t.TextMuted).SingleLine().MinWidth(0).
				Tooltip("App 活跃人数加上了 " + strings.Join(st.Merged, "、"))
		}
		if len(st.Daily) > 1 {
			ui.Spacer(c)
			widgets.Sparkline(c, st.Daily, col, 0, 26)
		}
	})
}

// crashRow is the App's crash numbers in one line of three cells.
func crashRow(c *ui.Context, cr Crash) {
	t := c.Theme()
	ui.Column(c).Gap(8).Children(func() { crashCells(c, t, cr) })
}

func crashCells(c *ui.Context, t *ui.Theme, cr Crash) {
	cell := func(ic *ui.SVG, label, value string, col ui.Color, tint ui.Color, note string) {
		box := ui.Column(c).Gap(3).Padding(8, 10).Radius(8).Grow(1).Basis(0).MinWidth(0)
		if tint.A > 0 {
			box.Background(tint.Alpha(0.08))
		} else {
			box.Background(t.Surface.Alpha(0.45))
		}
		box.Children(func() {
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, ic).Size(12, 12).TextColor(t.TextMuted)
				ui.Text(c, label).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
			})
			ui.Text(c, value).FontSize(16).FontWeight(700).FontFeatures(style.Tnum).TextColor(col).SingleLine()
			if note != "" {
				ui.Text(c, note).FontSize(10.5).FontFeatures(style.Tnum).TextColor(t.TextMuted).SingleLine()
			}
		})
	}
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, kit.IconShieldCheck).Size(13, 13).TextColor(t.TextMuted)
		ui.Text(c, "崩溃 · 近 7 天").FontSize(style.SizeTiny).FontWeight(600).TextColor(t.TextMuted)
	})
	ui.Row(c).Gap(style.S2).AlignItems(ui.Stretch).MinHeight(72).Children(func() {
		newCol, newTint := t.Text, ui.Color{}
		if cr.New24 > 0 {
			newCol, newTint = t.Accent, t.Accent
		}
		note := ""
		if cr.New24 > 0 {
			note = fmt.Sprintf("24 小时 +%d", cr.New24)
		}
		cell(kit.IconBug, "新 issue", fmt.Sprint(cr.New7), newCol, newTint, note)
		regCol, regTint := t.Text, ui.Color{}
		if cr.Regressed7 > 0 {
			regCol, regTint = t.Danger, t.Danger
		}
		cell(kit.IconRotateCcw, "回归", fmt.Sprint(cr.Regressed7), regCol, regTint, "")
		rate, rc, rTint := "—", t.TextMuted, ui.Color{}
		if !math.IsNaN(cr.Rate) {
			rate, rc = widgets.Percent.Full(cr.Rate), t.Success
			switch {
			case cr.Rate < CrashBad:
				rc, rTint = t.Danger, t.Danger
			case cr.Rate < CrashWarn:
				rc, rTint = t.Warning, t.Warning
			}
		}
		cell(kit.IconShieldCheck, "无崩溃率", rate, rc, rTint, cr.Version)
	})
}

// alertList is the card's alerts, or a quiet 一切正常.
func alertList(c *ui.Context, alerts []Alert) {
	t := c.Theme()
	if len(alerts) == 0 {
		ui.Row(c).Gap(8).Padding(6, 10).Radius(style.RadiusControl).AlignItems(ui.Center).Background(t.Success.Alpha(0.08)).Children(func() {
			ui.Icon(c, kit.IconCircleCheck).Size(14, 14).TextColor(t.Success)
			ui.Text(c, "一切正常").FontSize(style.SizeSmall).FontWeight(500).TextColor(t.Success)
		})
		return
	}
	ui.Column(c).Gap(6).Children(func() {
		for i, a := range alerts {
			col := t.Warning
			if a.Level == Bad {
				col = t.Danger
			}
			ui.Row(c.Key(i)).Gap(8).Padding(6, 10).Radius(style.RadiusControl).AlignItems(ui.Center).Background(col.Alpha(0.09)).Children(func() {
				ui.Icon(c, kit.IconIssues).Size(14, 14).TextColor(col)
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
				ui.Box(c).Size(48, 48).Radius(24).Background(style.Brand.Alpha(0.12)).Center().Children(func() {
					ui.Icon(c, kit.IconStarOn).Size(22, 22).TextColor(style.Brand)
				})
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
