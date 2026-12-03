// Package web is the 网站 page (M7-4): the Umami-style report of a
// project's website (platform = web): pageviews, visitors, visits, bounce
// rate and average visit against the period before, pageviews and
// visitors over time, and the rankings — pages, referrers, UTM,
// countries, browsers, systems, devices, custom events. A click on a
// ranking row filters the page by it. One POST /v1/query/web answers it
// all; the pure half is logic.go.
package web

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/pages/internal/filterbar"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// Page is registered in pages.go.
var Page = nav.Page{
	ID:      "web",
	Title:   "网站",
	Icon:    kit.IconWeb,
	Group:   nav.GroupAnalytics,
	Sources: nav.SourcesWeb,
	Build:   build,
}

const (
	shown = 10 // rows of a ranking until 显示更多
	more  = 50 // rows asked for, and shown after 显示更多
)

// probeSpan is how far back the "any web data at all?" probe looks: the
// longest range the server takes (400 days).
const probeSpan = 399 * 24 * time.Hour

type answer = filterbar.Timed[*api.WebResponse]

type state struct {
	pc nav.PageContext

	chips Chips
	res   kit.Resource[answer]
	probe kit.Resource[bool] // the project has web events at all

	utm      int
	expanded map[api.WebRanking]bool
	line     widgets.LineState
	pvLine   widgets.LineState
	visLine  widgets.LineState
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc, expanded: map[api.WebRanking]bool{}}
	return s.view
}

func (s *state) view(c *ui.Context) {
	pc := s.pc
	p := pc.Project()
	if p == nil {
		kit.EmptyState(c, "没有项目")
		return
	}
	slug := p.Slug
	rng, tz := pc.Range(), pc.TZ()
	from, to := rng.Bounds(time.Now(), tz)
	iv := IntervalFor(to.Sub(from))
	chips := s.chips
	key := fmt.Sprint(slug, "|", rng.Key(), "|", chips.Key(), "|", pc.RefreshGen())
	s.res.Fetch = filterbar.Keyed(key, func(ctx context.Context, cl *client.Client) (*api.WebResponse, error) {
		f, t := rng.Ms(time.Now(), tz)
		return cl.Web(ctx, Request(slug, f, t, tz.String(), iv, chips, more))
	})
	s.res.Use(c, pc, slug, rng.Key(), chips.Key())

	kit.ScrollPage(c, func() {
		s.header(c, rng.Label(time.Now(), tz))
		filterbar.View(c, &s.res, key, func(a answer) {
			if Empty(a.V) && len(chips) == 0 && !s.hasWebData(c, slug) {
				s.onboarding(c)
				return
			}
			if line := BuildWebInsight(rng.Label(time.Now(), tz), a.V); line != "" {
				kit.InsightBar(c.Key("web-insight"), kit.PlatformColor("web", c.Theme().Accent), line, "", nil)
			}
			s.stats(c, a.V)
			kit.SectionHeader(c, kit.IconTrendingUp, "流量趋势", nil)
			s.trend(c, a.V)
			kit.SectionHeader(c, kit.IconLayers, "多维分布", nil)
			s.rankings(c, a.V)
		})
	})
}

// hasWebData asks once per project whether it had any web event in the
// last 400 days; only asked when the range came back empty. True until it
// knows otherwise (and when the probe fails: the page shows its zeros).
func (s *state) hasWebData(c *ui.Context, slug string) bool {
	s.probe.Fetch = func(ctx context.Context, cl *client.Client) (bool, error) {
		now := time.Now()
		r, err := cl.Events(ctx, api.EventsRequest{
			Filter: api.Filter{Project: slug, FromMs: now.Add(-probeSpan).UnixMilli(), ToMs: now.Add(time.Hour).UnixMilli(),
				Where: []api.Condition{{Prop: api.PropRef{Kind: api.PropColumn, Name: api.ColumnPlatform}, Op: api.OpEq, Value: api.JSONValue("web")}}},
			Limit: 1,
		})
		if err != nil {
			return false, err
		}
		return len(r.Events) > 0, nil
	}
	s.probe.Use(c, s.pc, slug)
	v, ok := s.probe.Value()
	return !ok || s.probe.Err() != nil || v
}

// --- the header: title, filter chips, query time ---

func (s *state) header(c *ui.Context, rangeLabel string) {
	t := c.Theme()
	ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
		ui.Icon(c, kit.IconActivity).Size(14, 14).TextColor(t.TextMuted)
		ui.Text(c, "核心指标 · "+rangeLabel).FontSize(style.SizeSmall).FontWeight(600).TextColor(t.TextMuted)
		remove := -1
		for i, ch := range s.chips {
			ui.Row(c.Key("chip-" + ch.Text())).Gap(4).MinHeight(28).Padding(2, 4, 2, 10).Radius(style.RadiusChip).AlignItems(ui.Center).
				Background(style.AccentSubtleOf(t)).Border(1, style.AccentBorderOf(t)).Transition(style.TransitionChip()).Children(func() {
				ui.Text(c, ch.Text()).SingleLine().MaxWidth(320).FontSize(12).FontWeight(500).TextColor(style.AccentInkOf(t))
				rm := ui.ButtonBase(c).Label("移除过滤 " + ch.Text()).Size(24, 24).Radius(style.RadiusChip).Center().
					Transition(style.TransitionHover())
				if rm.Hovered() {
					rm.Background(t.SurfaceHover)
				}
				rm.Children(func() {
					ui.Text(c, "✕").FontSize(11).FontWeight(600).TextColor(style.AccentInkOf(t))
				})
				if rm.Clicked() {
					remove = i
				}
			})
		}
		if remove >= 0 {
			s.chips = s.chips.Remove(remove)
		}
		if len(s.chips) > 0 && ui.Button(c, "清空过滤").Clicked() {
			s.chips = nil
		}
		ui.Spacer(c)
		if v, ok := s.res.Value(); ok {
			filterbar.Took(c, v.Took, s.res.Loading())
		}
	})
}

// --- the empty project ---

func (s *state) onboarding(c *ui.Context) {
	t := c.Theme()
	server := s.pc.Conn().Status().Server
	if server == "" {
		server = "https://<服务器地址>"
	}
	snippet := `<script defer src="` + server + `/script.js" data-website-id="…"></script>`
	kit.Card(c, func() {
		ui.Column(c).Gap(10).Padding(24).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, kit.IconGlobe).Size(kit.IconXL, kit.IconXL).TextColor(t.TextMuted.Alpha(0.65))
			ui.Text(c, "这个项目还没有网站数据").FontWeight(650).FontSize(16)
			ui.Text(c, "在网站的 <head> 里加这一行（website id 用 hachi admin key create --kind umami 登记）：").
				FontSize(12).TextColor(t.TextMuted)
			ui.Box(c).Padding(10, 14).Radius(8).Background(style.Code(t)).Border(1, style.Hairline(t)).Children(func() {
				ui.Text(c, snippet).Font("monospace").FontSize(12).Selectable()
			})
			if ui.Button(c, "复制代码").Clicked() {
				s.pc.Copy(snippet)
				s.pc.Toast("已复制")
			}
		})
	}).Label("网站接入")
}

// --- the stat cards ---

func (s *state) stats(c *ui.Context, r *api.WebResponse) {
	pal := widgets.PaletteFor(c.Theme())
	sparks := [][]float64{
		Floats(r.Pageviews),
		Floats(r.Visitors),
		Floats(r.Visits),
		r.BounceRate,
		Floats(r.AvgVisitMs),
	}
	meta := []struct {
		ic  *ui.SVG
		col ui.Color
	}{
		{kit.IconEye, pal.Color(0)},
		{kit.IconMetricUsers, pal.Color(1)},
		{kit.IconClick, pal.Muted},
		{kit.IconBounce, pal.Muted},
		{kit.IconClock, pal.Muted},
	}
	ui.Row(c).Gap(12).AlignItems(ui.Stretch).Wrap().Children(func() {
		for i, st := range Stats(r.Summary, r.Previous) {
			var spark []float64
			if i < len(sparks) {
				spark = sparks[i]
			}
			var ic *ui.SVG
			var col ui.Color
			if i < len(meta) {
				ic, col = meta[i].ic, meta[i].col
			}
			widgets.StatCard(c.Key(i), widgets.StatData{
				Title:         st.Title,
				Icon:          ic,
				Color:         col,
				ValueText:     st.Value,
				HasDelta:      true,
				DeltaText:     st.Delta,
				DeltaSign:     st.Sign,
				EmptyDelta:    "上一周期无数据",
				LowerIsBetter: st.LowerBetter,
				Spark:         spark,
			})
		}
	})
}

// --- the trend ---

func (s *state) trend(c *ui.Context, r *api.WebResponse) {
	x := widgets.Axis{Ms: r.BucketsMs, Interval: r.Interval, TZ: s.pc.TZ()}
	pv := widgets.Series{Name: "浏览量", Values: Floats(r.Pageviews), Total: float64(r.Summary.Pageviews)}
	vis := widgets.Series{Name: "访客", Values: Floats(r.Visitors), Total: float64(r.Summary.Visitors)}
	by := "按小时"
	if r.Interval == api.IntervalDay {
		by = "按天"
	}
	if !SplitCharts(r.Pageviews, r.Visitors) {
		kit.Card(c, func() {
			widgets.LineChart(c, &s.line, widgets.LineData{
				Title:  "浏览量与访客 · " + by,
				Icon:   kit.IconActivity,
				X:      x,
				Series: []widgets.Series{pv, vis},
				Area:   true,
				Height: 220,
			})
		}).Label("趋势图")
		return
	}
	ui.Row(c).Gap(16).AlignItems(ui.Stretch).Children(func() {
		kit.Card(c, func() {
			widgets.LineChart(c, &s.pvLine, widgets.LineData{Title: "浏览量 · " + by, Icon: kit.IconEye, X: x, Series: []widgets.Series{pv}, Area: true, Height: 180})
		}).Grow(1).Basis(0).Label("浏览量图")
		kit.Card(c, func() {
			widgets.LineChart(c, &s.visLine, widgets.LineData{Title: "访客 · " + by, Icon: kit.IconMetricUsers, X: x, Series: []widgets.Series{vis}, Area: true, Height: 180})
		}).Grow(1).Basis(0).Label("访客图")
	})
}

// --- the rankings ---

var utmKinds = []api.WebRanking{api.WebUTMSource, api.WebUTMMedium, api.WebUTMCampaign}

func (s *state) rankings(c *ui.Context, r *api.WebResponse) {
	ui.Grid(c).Columns(2).Gap(16).Children(func() {
		s.block(c.Key("pages"), kit.IconFileText, "页面", api.WebPages, r, nil)
		s.block(c.Key("referrers"), kit.IconLink2, "来源", api.WebReferrers, r, nil)
		utm := utmKinds[min(max(s.utm, 0), len(utmKinds)-1)]
		s.block(c.Key("utm"), kit.IconTag, "UTM", utm, r, func() {
			ui.Segmented(c, &s.utm, "来源", "媒介", "活动").Label("UTM 维度")
		})
		s.block(c.Key("countries"), kit.IconGlobe, "国家/地区", api.WebCountries, r, nil)
		s.block(c.Key("browsers"), kit.IconCompass, "浏览器", api.WebBrowsers, r, nil)
		s.block(c.Key("os"), kit.IconMonitor, "系统", api.WebOS, r, nil)
		s.block(c.Key("devices"), kit.IconLaptop, "设备", api.WebDevices, r, nil)
		s.block(c.Key("events"), kit.IconClick, "自定义事件", api.WebEvents, r, nil)
	})
}

// block is one ranking card: icon + title (and tabs), 复制 CSV, the rows, 显示更多.
func (s *state) block(c *ui.Context, ic *ui.SVG, title string, kind api.WebRanking, r *api.WebResponse, tabs func()) {
	t := c.Theme()
	raw := Ranking(r, kind)
	rows := Grouped(kind, raw)
	kit.Card(c, func() {
		kit.CardHeader(c, ic, title, func() {
			if tabs != nil {
				tabs()
			}
			if ui.Button(c, "复制 CSV").Label("复制 " + title + " CSV").Disabled(len(rows) == 0).Clicked() {
				s.pc.Copy(CSV(kind, rows))
				s.pc.Toast(fmt.Sprintf("已复制 %d 行", len(rows)))
			}
		})
		switch {
		case kind == api.WebCountries && NoCountry(raw):
			kit.CompactEmptyState(c, kit.IconGlobe, "没有国家/地区数据：请求没有经过 Cloudflare")
			return
		case len(rows) == 0:
			kit.CompactEmptyState(c, ic, "这段时间没有"+title+"数据")
			return
		}
		a, b := Columns(kind)
		ui.Row(c).Gap(8).Padding(0, 6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, Title(kind)).FontSize(11).TextColor(t.TextMuted).Grow(1).MinWidth(0)
			ui.Text(c, a).FontSize(11).TextColor(t.TextMuted).Width(60).Shrink(0).TextAlign(ui.End)
			ui.Text(c, b).FontSize(11).TextColor(t.TextMuted).Width(60).Shrink(0).TextAlign(ui.End)
		})
		n := min(len(rows), shown)
		if s.expanded[kind] {
			n = len(rows)
		}
		share := Share(kind, rows)
		for i, row := range rows[:n] {
			s.rankRow(c.Key(i), kind, row, share[i])
		}
		if len(rows) > shown {
			label := fmt.Sprintf("显示更多（共 %d）", len(rows))
			if s.expanded[kind] {
				label = "收起"
			}
			if ui.Button(c, label).Label(label + " " + title).Clicked() {
				s.expanded[kind] = !s.expanded[kind]
			}
		}
	}).Label(title + "排行")
}

func (s *state) rankRow(c *ui.Context, kind api.WebRanking, row Row, share float64) {
	t := c.Theme()
	pal := widgets.PaletteFor(t)
	chip := row.Chip(kind)
	label := row.Label
	active := s.chips.Has(chip)
	el := ui.Column(c).Gap(6).Padding(6, 6).Radius(6).Cursor(ui.CursorPointer).Transition(style.TransitionHover()).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if ic := Mark(kind, row); ic != nil {
				icCol := pal.Muted
				if active {
					icCol = style.AccentInkOf(t)
				}
				ui.Icon(c, ic).Size(kit.IconSM, kit.IconSM).Shrink(0).TextColor(icCol)
			}
			lbl := ui.Text(c, label).SingleLine().Grow(1).Shrink(1).MinWidth(0).FontSize(12.5).TextColor(pal.Text)
			if active {
				lbl.FontWeight(600).TextColor(style.AccentInkOf(t))
			}
			ui.Text(c, widgets.FormatInt(float64(First(kind, row.WebRow)))).NoWrap().Width(60).Shrink(0).TextAlign(ui.End).FontSize(12).FontWeight(550).FontFeatures(style.Tnum).TextColor(pal.Text)
			ui.Text(c, widgets.FormatInt(float64(row.Visitors))).NoWrap().Width(60).Shrink(0).TextAlign(ui.End).FontSize(12).FontFeatures(style.Tnum).TextColor(pal.Muted)
		})
		ui.Box(c).FillWidth().Height(5).Radius(2.5).Background(pal.Track).Children(func() {
			bar := ui.Box(c.Key("bar")).FillHeight().Radius(2.5).Background(pal.Color(0))
			pct := bar.AnimateTo("pct", float32(share*100), style.AnimChart())
			if pct > 0 {
				bar.WidthPercent(pct)
			} else {
				bar.Width(0)
			}
		})
	}).Role(ui.RoleButton).Label("过滤 " + Title(kind) + " " + label).Tooltip(RowTip(kind, row))
	if el.Hovered() {
		el.Background(t.SurfaceHover)
	}
	if el.Clicked() && !active {
		s.chips = s.chips.Add(chip)
	}
}
