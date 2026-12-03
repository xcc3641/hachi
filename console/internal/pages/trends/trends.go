// Package trends is the 趋势 page (M4-4): events over time, several at
// once or all of them, counted, by people or per person, by the hour /
// day / week / month, split by a property, as lines or stacked bars,
// against the period before, with the numbers in a table below.
package trends

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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
	ID:      "trends",
	Title:   "趋势",
	Icon:    kit.IconTrends,
	Group:   nav.GroupAnalytics,
	Sources: nav.SourcesAnalytics,
	Build:   build,
}

var (
	measures      = []api.Measure{api.MeasureCount, api.MeasureUniqueUsers, api.MeasurePerUser}
	measureLabels = []string{"事件数", "去重用户", "人均次数"}
	limits        = []int{5, 10, 20}
	limitLabels   = []string{"前 5", "前 10", "前 20"}
	chartLabels   = []string{"折线", "堆叠柱"}
)

// spec is what the page queries with.
type spec struct {
	Events    []string
	Measure   api.Measure
	Interval  api.Interval
	Breakdown string
	Limit     int
	Bar       filterbar.State
}

func (s spec) key() string {
	b, _ := json.Marshal(struct {
		E []string
		M api.Measure
		I api.Interval
		B api.PropRef
		L int
		F string
	}{s.Events, s.Measure, s.Interval, filterbar.ParseProp(s.Breakdown), s.Limit, s.Bar.Key()})
	return string(b)
}

// request is the trends request of s over [from, to).
func (s spec) request(project string, from, to int64, tz string) api.TrendsRequest {
	req := api.TrendsRequest{
		Filter:   s.Bar.Filter(project, from, to, tz),
		Measure:  s.Measure,
		Interval: s.Interval,
	}
	for _, e := range s.Events {
		req.Series = append(req.Series, api.TrendSeriesSpec{Event: e})
	}
	if len(req.Series) == 0 {
		req.Series = []api.TrendSeriesSpec{{}} // all events
	}
	if p := filterbar.ParseProp(s.Breakdown); p.Name != "" {
		req.Breakdown = &p
		req.Limit = s.Limit
	}
	if s.Bar.Source == nav.SourceAll && s.Measure != api.MeasureCount {
		// 全部 never adds an App user to a Web visitor (D33): one line per
		// source instead of the chosen breakdown.
		req.Breakdown = &api.PropRef{Kind: api.PropColumn, Name: api.ColumnSource}
		req.Limit = len(api.Sources)
	}
	return req
}

type answer = filterbar.Timed[*api.TrendsResponse]

type state struct {
	pc   nav.PageContext
	meta filterbar.Meta

	events    []string
	measure   int
	interval  api.Interval
	breakdown string
	limit     int
	chart     int
	compare   bool
	bar       filterbar.State
	deb       filterbar.Debounced[spec]

	cur, prev kit.Resource[answer]
	line      widgets.LineState
	bars      widgets.BarState
	table     ui.ListState
	chosen    ui.Selection[int]
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc, limit: 1, deb: filterbar.Debounced[spec]{Delay: 400 * time.Millisecond}}
	empty := func(a answer) bool { return a.V == nil || len(a.V.Series) == 0 }
	s.cur = kit.Resource[answer]{Empty: empty, EmptyText: "这段时间没有匹配的事件"}
	s.prev = kit.Resource[answer]{}
	return s.view
}

func (s *state) spec(span time.Duration) spec {
	s.interval = anakit.ClampInterval(s.interval, span)
	return spec{
		Events:    slices.Clone(s.events),
		Measure:   measures[s.measure],
		Interval:  s.interval,
		Breakdown: strings.TrimSpace(s.breakdown),
		Limit:     limits[s.limit],
		Bar:       s.bar.Clone(),
	}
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
	s.meta.Use(c, pc)
	rng, tz := pc.Range(), pc.TZ()
	from, to := rng.Bounds(time.Now(), tz)
	want := s.spec(to.Sub(from))
	sp := s.deb.Use(c, want.key(), want)
	slug := p.Slug
	key := fmt.Sprint(slug, "|", rng.Key(), "|", sp.key(), "|", pc.RefreshGen())
	s.cur.Fetch = filterbar.Keyed(key, func(ctx context.Context, cl *client.Client) (*api.TrendsResponse, error) {
		f, t := rng.Ms(time.Now(), tz)
		return cl.Trends(ctx, sp.request(slug, f, t, tz.String()))
	})
	s.cur.Use(c, pc, slug, rng.Key(), sp.key())
	if s.compare {
		s.prev.Fetch = filterbar.Timing(func(ctx context.Context, cl *client.Client) (*api.TrendsResponse, error) {
			f, t := anakit.PrevRange(rng.Ms(time.Now(), tz))
			return cl.Trends(ctx, sp.request(slug, f, t, tz.String()))
		})
		s.prev.Use(c, pc, slug, rng.Key(), sp.key())
	}
	kit.ScrollPage(c, func() {
		s.controls(c, to.Sub(from))
		if v, ok := s.cur.Value(); ok && v.V != nil && len(v.V.Series) > 0 && (v.Key == key || s.cur.Err() == nil) {
			if line := BuildTrendsInsight(v.V, tz, sp.Measure); line != "" {
				kit.InsightBar(c.Key("tr-insight"), c.Theme().Accent, line, "", nil)
			}
		}
		kit.Card(c, func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				filterbar.Title(c, s.title(sp)).Grow(1)
				if v, ok := s.cur.Value(); ok {
					filterbar.Took(c, v.Took, s.cur.Loading())
				}
			})
			filterbar.View(c, &s.cur, key, func(a answer) { s.chartView(c, sp, a.V) })
		}).Label("趋势图")
		if v, ok := s.cur.Value(); ok && v.V != nil && len(v.V.Series) > 0 && (v.Key == key || s.cur.Err() == nil) {
			s.tableView(c, sp, v.V)
		}
	})
}

func (s *state) title(sp spec) string {
	what := "所有事件"
	if len(sp.Events) > 0 {
		what = strings.Join(sp.Events, "、")
	}
	t := what + " · " + measureLabels[slices.Index(measures, sp.Measure)] + " · " + anakit.IntervalLabel(sp.Interval)
	if p := filterbar.ParseProp(sp.Breakdown); p.Name != "" {
		t += " · 按 " + filterbar.PropText(p) + " 拆分"
	}
	return t
}

func (s *state) quickPresets(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
		ui.Text(c, "快捷视角").FontSize(style.SizeTiny).FontWeight(600).TextColor(t.TextMuted).Margin(0, 4, 0, 0)
		if kit.QuickChip(c.Key("tr-plat"), "按平台活跃", s.measure == 1 && s.breakdown == api.ColumnPlatform) {
			s.events, s.measure, s.breakdown, s.chart = nil, 1, api.ColumnPlatform, 0
		}
		if kit.QuickChip(c.Key("tr-ver"), "按版本活跃", s.measure == 1 && s.breakdown == api.ColumnAppVersion) {
			s.events, s.measure, s.breakdown, s.chart = nil, 1, api.ColumnAppVersion, 0
		}
		if kit.QuickChip(c.Key("tr-users"), "去重用户", s.measure == 1 && s.breakdown == "" && len(s.events) == 0) {
			s.events, s.measure, s.breakdown, s.chart = nil, 1, "", 0
		}
		if kit.QuickChip(c.Key("tr-all"), "全部事件量", s.measure == 0 && s.breakdown == "" && len(s.events) == 0) {
			s.events, s.measure, s.breakdown, s.chart = nil, 0, "", 0
		}
	})
}

func (s *state) controls(c *ui.Context, span time.Duration) {
	t := c.Theme()
	kit.Card(c, func() {
		s.quickPresets(c)
		ui.Box(c).Height(1).Background(style.Hairline(t))
		ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
			ui.Text(c, "事件").FontSize(12).TextColor(t.TextMuted)
			filterbar.EventsField(c, &s.meta, &s.events, "选择事件", "添加事件（空 = 全部）")
			ui.Segmented(c, &s.measure, measureLabels...).Label("度量")
			_, allowed := anakit.Intervals(span)
			labels := make([]string, len(allowed))
			idx := 0
			for i, iv := range allowed {
				labels[i] = anakit.IntervalLabel(iv)
				if iv == s.interval {
					idx = i
				}
			}
			if ui.Segmented(c, &idx, labels...).Label("粒度").Changed() {
				s.interval = allowed[idx]
			}
		})
		ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
			ui.Text(c, "拆分").FontSize(12).TextColor(t.TextMuted)
			filterbar.PropPicker(c, &s.meta, &s.breakdown, "按属性拆分", "不拆分，或属性名")
			if strings.TrimSpace(s.breakdown) != "" {
				ui.Segmented(c, &s.limit, limitLabels...).Label("拆分前 N")
			}
			ui.Spacer(c)
			ui.Segmented(c, &s.chart, chartLabels...).Label("图表类型")
			ui.Checkbox(c, &s.compare, "上一周期对比").Disabled(s.chart == 1)
		})
		filterbar.Bar(c, &s.meta, &s.bar)
	}).Label("查询条件")
}

func (s *state) chartView(c *ui.Context, sp spec, r *api.TrendsResponse) {
	tz := s.pc.TZ()
	pal := widgets.PaletteFor(c.Theme())
	bd := filterbar.ParseProp(sp.Breakdown)
	d := widgets.FromTrends(formatBreakdown(*r, bd), tz)
	if bd.Kind == api.PropColumn && bd.Name == api.ColumnPlatform && len(sp.Events) <= 1 {
		for i := range d.Series {
			d.Series[i].Color = kit.PlatformColor(d.Series[i].Name, pal.Muted)
		}
	}
	if sp.Measure == api.MeasurePerUser {
		d.Kind = widgets.Decimal
	}
	d.Height = 260
	d.Area = len(d.Series) <= 2
	if s.chart == 1 {
		widgets.BarChart(c, &s.bars, d.Bars(true))
		return
	}
	if s.compare {
		if pv, ok := s.prev.Value(); ok && pv.V != nil && s.prev.Phase() != kit.Failed {
			d = d.WithCompare(widgets.FromTrends(formatBreakdown(*pv.V, bd), tz))
			d.CompareName = "上一周期"
		}
	}
	widgets.LineChart(c, &s.line, d)
	if s.compare && s.prev.Err() != nil {
		ui.Text(c, "上一周期没查到："+s.prev.Err().Error()).FontSize(11).TextColor(c.Theme().Danger)
	}
}

func (s *state) tableView(c *ui.Context, sp spec, r *api.TrendsResponse) {
	t := c.Theme()
	kind := widgets.Count
	if sp.Measure == api.MeasurePerUser {
		kind = widgets.Decimal
	}
	tb := anakit.TrendTable(formatBreakdown(*r, filterbar.ParseProp(sp.Breakdown)), s.pc.TZ(), kind)
	cols := []ui.TableColumn{{Title: "时间", ID: "time", Width: 150, MinWidth: 110}}
	for i, name := range tb.Columns {
		cols = append(cols, ui.TableColumn{Title: name, ID: fmt.Sprint("s", i), Width: 120, MinWidth: 70, Align: ui.End})
	}
	chosen := func() []int {
		var rows []int
		for k := range s.chosen.All() {
			rows = append(rows, k)
		}
		slices.Sort(rows)
		return rows
	}
	copyRows := func() {
		rows := chosen()
		if len(rows) == 0 {
			return
		}
		s.pc.Copy(tb.CSV(rows))
		s.pc.Toast(fmt.Sprintf("已复制 %d 行", len(rows)))
	}
	kit.Card(c, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			filterbar.Title(c, "数据").Grow(1)
			ui.Text(c, fmt.Sprintf("%d 个桶 · %d 条序列", len(tb.Times), len(tb.Columns))).FontSize(11).TextColor(t.TextMuted)
			if ui.Button(c, "复制选中行").Disabled(s.chosen.Len() == 0).Clicked() {
				copyRows()
			}
			if ui.Button(c, "复制为 CSV").Clicked() {
				s.pc.Copy(tb.CSV(nil))
				s.pc.Toast("已复制 CSV")
			}
		})
		if len(tb.Columns) > 0 && len(tb.Totals) == len(tb.Columns) {
			pal := widgets.PaletteFor(t)
			bd := filterbar.ParseProp(sp.Breakdown)
			isPlat := bd.Kind == api.PropColumn && bd.Name == api.ColumnPlatform && len(sp.Events) <= 1
			totalTitle := "范围总计"
			switch sp.Measure {
			case api.MeasureUniqueUsers:
				totalTitle = "范围去重"
			case api.MeasurePerUser:
				totalTitle = "范围人均"
			}
			ui.Row(c).Gap(14).Padding(4, 0, 8, 0).AlignItems(ui.Center).Wrap().
				BorderWidth(0, 0, 1, 0).BorderColor(style.Hairline(t)).Children(func() {
				ui.Text(c, totalTitle).FontSize(style.SizeTiny).TextColor(t.TextMuted).NoWrap()
				for i, name := range tb.Columns {
					col := pal.ColorFor(i, name)
					if isPlat {
						col = kit.PlatformColor(name, pal.Muted)
					}
					ui.Row(c.Key("tot-"+fmt.Sprint(i))).Gap(5).AlignItems(ui.Center).Children(func() {
						ui.Box(c).Size(7, 7).Radius(3.5).Background(col).Shrink(0)
						ui.Text(c, name).FontSize(style.SizeSmall).TextColor(t.TextMuted).SingleLine().MaxWidth(160)
						ui.Text(c, kind.Full(tb.Totals[i])).FontSize(style.SizeSmall).FontWeight(600).
							FontFeatures(style.Tnum).TextColor(t.Text).NoWrap()
					})
				}
			}).Label(totalTitle)
		}
		s.table.Selection = &s.chosen
		h := min(float32(len(tb.Times)+1)*30+8, 360)
		ui.Table(c, &s.table, cols, len(tb.Times), func(row, col int) {
			if col == 0 {
				ui.Text(c, tb.Times[row]).SingleLine().Font("monospace").FontSize(12)
				return
			}
			ui.Text(c, anakit.Cell(tb.Values[row][col-1], kind)).SingleLine().Font("monospace").FontSize(12)
		}).Height(h).Label("趋势数据").OnShortcut(ui.Cmd, ui.KeyC, copyRows)
	}).Label("趋势数据表")
}

// formatBreakdown formats country and platform breakdown values for display
// while keeping "$other" intact for chart folding.
func formatBreakdown(r api.TrendsResponse, prop api.PropRef) api.TrendsResponse {
	if prop.Kind != api.PropColumn || len(r.Series) == 0 {
		return r
	}
	var label func(string) string
	switch prop.Name {
	case api.ColumnCountry:
		label = kit.CountryBreakdownLabel
	case api.ColumnPlatform:
		label = kit.PlatformBreakdownLabel
	default:
		return r
	}
	cp := r
	cp.Series = slices.Clone(r.Series)
	for i := range cp.Series {
		b := cp.Series[i].Breakdown
		if b != "" && b != "$other" {
			cp.Series[i].Breakdown = label(b)
		}
	}
	return cp
}
