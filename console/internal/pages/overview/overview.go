// Package overview is the first page (U2, M4-4): active users, events,
// new and regressed issues and crash-free users at a glance, each block
// loading and failing on its own, every 30 seconds; the server and the
// device at the bottom.
package overview

import (
	"cmp"
	"context"
	"fmt"
	"math"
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
	ID:      "overview",
	Title:   "概览",
	Icon:    kit.IconOverview,
	Group:   nav.GroupAnalytics,
	Sources: nav.SourcesAnalytics,
	Build:   build,
}

const poll = 30 * time.Second

type trend = filterbar.Timed[*api.TrendsResponse]

type state struct {
	pc nav.PageContext

	users, usersPrev   kit.Resource[trend]
	events, eventsPrev kit.Resource[trend]
	top                kit.Resource[trend]
	countries          kit.Resource[trend]
	issues             kit.Resource[*api.IssueListResponse]
	crash              kit.Resource[*api.CrashFreeResponse]
	ingest             kit.Resource[*api.IngestStats]
	server             kit.Resource[serverAt]
	me                 kit.Resource[*api.Me]

	line widgets.LineState
	bars widgets.BarState
}

// serverAt is /v1/server with this Mac's clock when it answered.
type serverAt struct {
	*api.ServerInfo
	local time.Time
}

func build(pc nav.PageContext) nav.View {
	s := &state{pc: pc}
	for _, r := range []*kit.Resource[trend]{&s.users, &s.usersPrev, &s.events, &s.eventsPrev, &s.top, &s.countries} {
		r.Poll = poll
	}
	s.issues.Poll, s.crash.Poll, s.ingest.Poll = poll, poll, poll
	s.server = kit.Resource[serverAt]{
		Poll: poll,
		Fetch: func(ctx context.Context, cl *client.Client) (serverAt, error) {
			sent := time.Now()
			s, err := cl.Server(ctx)
			// The server read its clock about half way through.
			return serverAt{s, sent.Add(time.Since(sent) / 2)}, err
		},
	}
	s.me = kit.Resource[*api.Me]{
		Poll:  poll,
		Fetch: func(ctx context.Context, cl *client.Client) (*api.Me, error) { return cl.Me(ctx) },
	}
	return s.view
}

// interval is by the hour for a day or two, else by the day.
func interval(span time.Duration) api.Interval {
	if span <= 48*time.Hour {
		return api.IntervalHour
	}
	return api.IntervalDay
}

// use starts every block's request for the project and the range.
func (s *state) use(c *ui.Context, p *api.Project) {
	slug := p.Slug
	pc := s.pc
	rng, tz := pc.Range(), pc.TZ()
	from, to := rng.Bounds(time.Now(), tz)
	iv := interval(to.Sub(from))
	src, variant := pc.Source(), pc.Variant()
	keys := []any{slug, rng.Key(), src, variant}
	trends := func(r *kit.Resource[trend], prev bool, req api.TrendsRequest) {
		r.Fetch = filterbar.Timing(func(ctx context.Context, cl *client.Client) (*api.TrendsResponse, error) {
			f, t := rng.Ms(time.Now(), tz)
			if prev {
				f, t = anakit.PrevRange(f, t)
			}
			req.Filter = api.Filter{Project: slug, FromMs: f, ToMs: t, TZ: tz.String(), Source: src, Variant: variant}
			return cl.Trends(ctx, req)
		})
		r.Use(c, pc, keys...)
	}
	all := []api.TrendSeriesSpec{{}}
	users := api.TrendsRequest{Series: all, Measure: api.MeasureUniqueUsers, Interval: iv}
	if src == nav.SourceAll {
		// People per source, never added up (D33).
		users.Breakdown = &api.PropRef{Kind: api.PropColumn, Name: api.ColumnSource}
		users.Limit = len(api.Sources)
	}
	trends(&s.users, false, users)
	trends(&s.usersPrev, true, users)
	byPlatform := &api.PropRef{Kind: api.PropColumn, Name: api.ColumnPlatform}
	trends(&s.events, false, api.TrendsRequest{Series: all, Measure: api.MeasureCount, Interval: iv, Breakdown: byPlatform, Limit: 6})
	trends(&s.eventsPrev, true, api.TrendsRequest{Series: all, Measure: api.MeasureCount, Interval: iv})
	byName := &api.PropRef{Kind: api.PropColumn, Name: api.ColumnName}
	trends(&s.top, false, api.TrendsRequest{Series: all, Measure: api.MeasureCount, Interval: api.IntervalMonth, Breakdown: byName, Limit: 10})
	if p.Settings.GeoEnabled {
		byCountry := &api.PropRef{Kind: api.PropColumn, Name: api.ColumnCountry}
		trends(&s.countries, false, api.TrendsRequest{Series: all, Measure: api.MeasureUniqueUsers, Interval: api.IntervalMonth, Breakdown: byCountry, Limit: 10})
	}

	s.issues.Fetch = func(ctx context.Context, cl *client.Client) (*api.IssueListResponse, error) {
		f, t := rng.Ms(time.Now(), tz)
		pf, _ := anakit.PrevRange(f, t)
		return cl.Issues(ctx, api.IssueListRequest{Project: slug, Status: "all", FromMs: pf, Limit: api.MaxLimit, Variant: variant})
	}
	s.issues.Use(c, pc, keys...)
	s.crash.Fetch = func(ctx context.Context, cl *client.Client) (*api.CrashFreeResponse, error) {
		f, t := rng.Ms(time.Now(), tz)
		return cl.CrashFree(ctx, api.CrashFreeRequest{Filter: api.Filter{Project: slug, FromMs: f, ToMs: t, TZ: tz.String(), Variant: variant}, Limit: 10})
	}
	s.crash.Use(c, pc, keys...)
	s.ingest.Fetch = func(ctx context.Context, cl *client.Client) (*api.IngestStats, error) {
		return cl.IngestStats(ctx, api.IngestStatsRequest{Project: slug})
	}
	s.ingest.Use(c, pc, slug)
}

func (s *state) view(c *ui.Context) {
	pc := s.pc
	s.server.Use(c, pc)
	s.me.Use(c, pc)
	p := pc.Project()
	t := c.Theme()
	kit.ScrollPage(c, func() {
		if p == nil {
			kit.EmptyState(c, "没有项目：在「设置 → 项目」里建一个")
		} else {
			s.use(c, p)
			rangeLabel := pc.Range().Label(time.Now(), pc.TZ())
			kit.SectionHeader(c, kit.IconActivity, "核心指标", func() {
				ui.Text(c, rangeLabel+" · 对比上一周期").FontSize(style.SizeTiny).TextColor(t.TextMuted)
			})
			s.stats(c)

			kit.SectionHeader(c, kit.IconTrendingUp, "趋势分析", nil)
			ui.Row(c).Gap(16).AlignItems(ui.Stretch).Children(func() {
				s.usersChart(c)
				s.eventsChart(c)
			})

			kit.SectionHeader(c, kit.IconLayers, "分布与异常", nil)
			if pc.Source() == api.SourceWeb && p.Settings.GeoEnabled {
				ui.Row(c).Gap(16).AlignItems(ui.Stretch).Children(func() {
					s.topEvents(c)
					s.countryDistribution(c).Grow(1).Basis(0)
				})
			} else {
				ui.Row(c).Gap(16).AlignItems(ui.Stretch).Children(func() {
					s.topEvents(c)
					s.recentIssues(c)
				})
				if p.Settings.GeoEnabled {
					s.countryDistribution(c)
				}
			}

			kit.SectionHeader(c, kit.IconServer, "运行状态", nil)
			s.ingestLine(c)
		}
		s.connection(c)
	})
}

// --- the stat cards ---

func (s *state) stats(c *ui.Context) {
	t := c.Theme()
	pal := widgets.PaletteFor(t)
	tz := s.pc.TZ()
	from, to := s.pc.Range().Bounds(time.Now(), tz)
	label := s.pc.Range().Label(time.Now(), tz)
	ui.Row(c).Gap(12).AlignItems(ui.Stretch).Wrap().Children(func() {
		s.usersStats(c, label)
		statBlock(c.Key("events"), "事件量", kit.IconZap, pal.Color(2), &s.events, func(v trend) widgets.StatData {
			return widgets.StatData{
				Title:      "事件量",
				Icon:       kit.IconZap,
				Color:      pal.Color(2),
				Value:      sumAll(sum(v.V)),
				Prev:       prevTotal(&s.eventsPrev),
				EmptyDelta: "上期无数据",
				Spark:      sum(v.V),
			}
		})
		issueBlock := func(key, title string, ic *ui.SVG, col ui.Color, at func(api.Issue) int64) {
			statBlock(c.Key(key), title, ic, col, &s.issues, func(v *api.IssueListResponse) widgets.StatData {
				cur, prev, times := countIssues(v.Issues, at, from.UnixMilli(), to.UnixMilli())
				var buckets []int64
				if u, ok := s.users.Value(); ok && u.V != nil {
					buckets = u.V.BucketsMs
				}
				return widgets.StatData{
					Title:         title,
					Icon:          ic,
					Color:         col,
					Value:         float64(cur),
					Prev:          float64(prev),
					EmptyDelta:    fmt.Sprintf("上期 %d", prev),
					LowerIsBetter: true,
					Spark:         anakit.CountByBucket(times, buckets, to.UnixMilli()),
				}
			})
		}
		if s.pc.Source() != api.SourceWeb {
			issueBlock("new", "新 issue", kit.IconBug, t.Warning, func(i api.Issue) int64 { return i.FirstSeenMs })
			issueBlock("regressed", "回归", kit.IconRotateCcw, t.Danger, func(i api.Issue) int64 { return i.RegressedAtMs })
			s.crashFree(c.Key("crash"))
		}
	})
}

// usersStats is the 活跃用户 card; under 全部 one card per source (D33).
func (s *state) usersStats(c *ui.Context, label string) {
	pal := widgets.PaletteFor(c.Theme())
	if s.pc.Source() != nav.SourceAll {
		ic, col := kit.IconMetricUsers, pal.Color(0)
		if s.pc.Source() == api.SourceWeb {
			ic, col = kit.IconGlobe, pal.Color(1)
		}
		statBlock(c.Key("users"), "活跃用户 · "+label, ic, col, &s.users, func(v trend) widgets.StatData {
			d := widgets.StatData{
				Title:      "活跃用户 · " + label,
				Icon:       ic,
				Color:      col,
				Value:      total(v.V),
				Prev:       prevTotal(&s.usersPrev),
				EmptyDelta: "上期无数据",
				Spark:      sum(v.V),
			}
			if v.V.Interval == api.IntervalDay && len(d.Spark) > 0 {
				d.Note = "今日 " + widgets.FormatInt(d.Spark[len(d.Spark)-1])
			}
			return d
		})
		return
	}
	v, ok := s.users.Value()
	if !ok || v.V == nil {
		statBlock(c.Key("users"), "活跃用户 · "+label, kit.IconMetricUsers, pal.Color(0), &s.users, func(trend) widgets.StatData { return widgets.StatData{} })
		return
	}
	prev, _ := s.usersPrev.Value()
	for _, src := range api.Sources {
		ic, col := kit.IconSmartphone, pal.Color(0)
		if src == api.SourceWeb {
			ic, col = kit.IconGlobe, pal.Color(1)
		}
		title := nav.SourceLabel(src) + " 活跃 · " + label
		d := widgets.StatData{Title: title, Icon: ic, Color: col, Prev: math.NaN(), EmptyDelta: "上期无数据"}
		if ser := bySource(v.V, src); ser != nil {
			d.Value, d.Spark = ser.Total, ser.Values
			if v.V.Interval == api.IntervalDay && len(d.Spark) > 0 {
				d.Note = "今日 " + widgets.FormatInt(d.Spark[len(d.Spark)-1])
			}
		}
		if prev.V != nil && s.usersPrev.Phase() != kit.Failed {
			if ps := bySource(prev.V, src); ps != nil && covered(*ps) {
				d.Prev = ps.Total
			}
		}
		widgets.StatCard(c.Key("users-"+string(src)), d)
	}
}

// bySource is the series of one source in a response broken down by
// source; nil when the source had nobody.
func bySource(r *api.TrendsResponse, src api.Source) *api.TrendSeries {
	for i := range r.Series {
		if r.Series[i].Breakdown == string(src) {
			return &r.Series[i]
		}
	}
	return nil
}

// statBlock is a stat card once its request answered; until then, or
// when it failed, a card of the same size saying so.
func statBlock[T any](c *ui.Context, title string, ic *ui.SVG, col ui.Color, r *kit.Resource[T], data func(T) widgets.StatData) {
	if v, ok := r.Value(); ok {
		widgets.StatCard(c, data(v))
		return
	}
	statShell(c, title, ic, col, func() {
		if r.Err() != nil && !r.Loading() {
			ui.Text(c, "没查到").FontSize(13).TextColor(c.Theme().Danger).Tooltip(r.Err().Error())
			return
		}
		skeleton(c)
	})
}

func statShell(c *ui.Context, title string, ic *ui.SVG, col ui.Color, fn func()) ui.Element {
	t := c.Theme()
	pal := widgets.PaletteFor(t)
	if col.A == 0 {
		col = pal.Color(0)
	}
	return ui.Column(c).Gap(8).Padding(14, 16).Radius(style.RadiusCard).MinWidth(176).Grow(1).Basis(0).
		Background(pal.Plot).Border(1, pal.Hairline).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).SingleLine().FontSize(12).FontWeight(500).TextColor(pal.Muted).Grow(1).MinWidth(0)
			if ic != nil {
				ui.Box(c).Size(24, 24).Radius(6).Background(col.Alpha(0.11)).Center().Shrink(0).Children(func() {
					ui.Icon(c, ic).Size(14, 14).TextColor(col)
				})
			}
		})
		fn()
	})
}

// skeleton is a stat card's value while it loads: two soft bars.
func skeleton(c *ui.Context) {
	fill := style.Skeleton(c.Theme())
	ui.Column(c).Gap(8).Label("正在加载").Children(func() {
		ui.Box(c).Width(96).Height(26).Radius(6).Background(fill)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Width(56).Height(18).Radius(6).Background(fill)
			ui.Spacer(c)
			ui.Box(c).Width(60).Height(22).Radius(5).Background(fill)
		})
	})
}

func (s *state) crashFree(c *ui.Context) {
	t := c.Theme()
	v, ok := s.crash.Value()
	if !ok || (v.Current == nil && len(v.Rows) == 0) || (v.Current != nil && v.Current.Users == 0 && len(v.Rows) == 0) {
		statShell(c, "无崩溃用户率", kit.IconShieldCheck, t.Success, func() {
			switch {
			case !ok && s.crash.Err() != nil && !s.crash.Loading():
				ui.Text(c, "没查到").FontSize(13).TextColor(t.Danger).Tooltip(s.crash.Err().Error())
			case !ok:
				skeleton(c)
			default:
				ui.Text(c, "—").FontSize(26).FontWeight(700).TextColor(t.TextMuted)
				ui.Text(c, "没有版本数据").FontSize(11).TextColor(t.TextMuted)
			}
		})
		return
	}
	if v.Current != nil {
		rate := math.NaN()
		if v.Current.CrashFreeRate != nil {
			rate = *v.Current.CrashFreeRate
		}
		prev := math.NaN()
		if v.Previous != nil && v.Previous.CrashFreeRate != nil {
			prev = *v.Previous.CrashFreeRate
		}
		col := crashFreeColor(t, rate)
		spark := crashFreeSpark(v.Rates)
		d := widgets.StatData{
			Title:      "无崩溃用户率",
			Icon:       kit.IconShieldCheck,
			Color:      col,
			Value:      rate,
			Kind:       widgets.Percent,
			Prev:       prev,
			EmptyDelta: "上期无数据",
			Spark:      spark,
			Note:       fmt.Sprintf("%s 人 · %s 人崩溃", widgets.FormatInt(float64(v.Current.Users)), widgets.FormatInt(float64(v.Current.CrashedUsers))),
		}
		if len(spark) == 0 && math.IsNaN(prev) {
			r := rate
			d.Meter, d.MeterColor = &r, col
		}
		widgets.StatCard(c, d)
		return
	}
	// Fallback for older servers that return only per-version Rows.
	d := widgets.FromCrashFree(api.CrashFreeResponse{Rows: v.Rows[:1]})
	r := d.Rows[0]
	col := crashFreeColor(t, r.Rate)
	rate := r.Rate
	widgets.StatCard(c, widgets.StatData{
		Title:      "无崩溃率 · " + r.Version,
		Icon:       kit.IconShieldCheck,
		Color:      col,
		ValueText:  widgets.Percent.Full(r.Rate),
		Prev:       math.NaN(),
		Meter:      &rate,
		MeterColor: col,
		Note:       fmt.Sprintf("%s 人 · %s 人崩溃", widgets.FormatInt(float64(r.Users)), widgets.FormatInt(float64(r.Crashed))),
	})
}

func crashFreeColor(t *ui.Theme, rate float64) ui.Color {
	switch {
	case !math.IsNaN(rate) && rate < 0.99:
		return t.Danger
	case !math.IsNaN(rate) && rate < 0.995:
		return t.Warning
	}
	return t.Success
}

// crashFreeSpark converts nullable bucket rates into sparkline points
// (nil becomes NaN so gaps break cleanly); returns nil when no bucket
// has data.
func crashFreeSpark(rates []*float64) []float64 {
	if len(rates) == 0 {
		return nil
	}
	out := make([]float64, len(rates))
	anyVal := false
	for i, r := range rates {
		if r == nil {
			out[i] = math.NaN()
		} else {
			out[i] = *r
			anyVal = true
		}
	}
	if !anyVal {
		return nil
	}
	return out
}

// countIssues counts the issues whose at falls in [from, to) and in the
// period before, and lists the times in [from, to).
func countIssues(issues []api.Issue, at func(api.Issue) int64, from, to int64) (cur, prev int, times []int64) {
	pf, _ := anakit.PrevRange(from, to)
	for _, i := range issues {
		t := at(i)
		switch {
		case t >= from && t < to:
			cur++
			times = append(times, t)
		case t >= pf && t < from:
			prev++
		}
	}
	return cur, prev, times
}

func total(r *api.TrendsResponse) float64 {
	if r == nil || len(r.Series) == 0 {
		return 0
	}
	return r.Series[0].Total
}

func prevTotal(r *kit.Resource[trend]) float64 {
	v, ok := r.Value()
	if !ok || v.V == nil || r.Phase() == kit.Failed || !covered(v.V.Series...) {
		return math.NaN()
	}
	return sumAll(totals(v.V))
}

// covered reports whether the period before has data from its first
// bucket on. Data that starts part way (a site whose history was imported
// a week ago) would make a change like +8408%, so the card shows none.
func covered(series ...api.TrendSeries) bool {
	for _, s := range series {
		if len(s.Values) > 0 && s.Values[0] > 0 {
			return true
		}
	}
	return false
}

func totals(r *api.TrendsResponse) []float64 {
	var out []float64
	for _, s := range r.Series {
		out = append(out, s.Total)
	}
	return out
}

// sum adds the series bucket by bucket.
func sum(r *api.TrendsResponse) []float64 {
	if r == nil {
		return nil
	}
	out := make([]float64, len(r.BucketsMs))
	for _, s := range r.Series {
		for i, v := range s.Values {
			if i < len(out) && !math.IsNaN(v) {
				out[i] += v
			}
		}
	}
	return out
}

func sumAll(vs []float64) float64 {
	var t float64
	for _, v := range vs {
		t += v
	}
	return t
}

// --- the charts ---

func half(c *ui.Context, label string, fn func()) {
	kit.Card(c, fn).Grow(1).Basis(0).MinWidth(0).Label(label)
}

func (s *state) usersChart(c *ui.Context) {
	half(c, "活跃用户图", func() {
		s.users.View(c, func(v trend) {
			d := widgets.FromTrends(*v.V, s.pc.TZ())
			d.Title = "活跃用户"
			d.Icon = kit.IconMetricUsers
			if s.pc.Source() == nav.SourceAll {
				for i := range d.Series {
					d.Series[i].Name = nav.SourceLabel(api.Source(d.Series[i].Name)) // the breakdown value
				}
				widgets.LineChart(c, &s.line, d)
				return
			}
			d.Series[0].Name = "活跃用户"
			d.Area = true
			if pv, ok := s.usersPrev.Value(); ok && pv.V != nil && s.usersPrev.Phase() != kit.Failed {
				p := widgets.FromTrends(*pv.V, s.pc.TZ())
				if len(p.Series) > 0 {
					p.Series[0].Name = "活跃用户"
				}
				d = d.WithCompare(p)
			}
			widgets.LineChart(c, &s.line, d)
		})
	})
}

func (s *state) eventsChart(c *ui.Context) {
	half(c, "事件量图", func() {
		s.events.View(c, func(v trend) {
			d := widgets.FromTrends(*v.V, s.pc.TZ()).Bars(true)
			d.Title = "事件量 · 按平台"
			d.Icon = kit.IconChartColumn
			widgets.BarChart(c, &s.bars, d)
		})
	})
}

func (s *state) topEvents(c *ui.Context) {
	half(c, "热门事件", func() {
		s.top.View(c, func(v trend) {
			var items []widgets.RankItem
			for _, sr := range v.V.Series {
				if sr.Breakdown == "$other" || sr.Breakdown == api.BreakdownNotSet {
					continue
				}
				items = append(items, widgets.RankItem{Label: sr.Breakdown, Value: sr.Total})
			}
			slices.SortStableFunc(items, func(a, b widgets.RankItem) int { return cmp.Compare(b.Value, a.Value) })
			widgets.RankBars(c, widgets.RankData{Title: "事件 Top 10", Icon: kit.IconZap, Items: items, Kind: widgets.Count})
		})
	})
}

func (s *state) countryDistribution(c *ui.Context) ui.Element {
	return kit.Card(c, func() {
		s.countries.View(c, func(v trend) {
			var items []widgets.RankItem
			for _, sr := range v.V.Series {
				if sr.Breakdown == "$other" || sr.Total <= 0 {
					continue
				}
				items = append(items, widgets.RankItem{
					Label: kit.CountryBreakdownLabel(sr.Breakdown),
					Value: sr.Total,
				})
			}
			slices.SortStableFunc(items, func(a, b widgets.RankItem) int { return cmp.Compare(b.Value, a.Value) })
			if len(items) == 0 {
				kit.CardHeader(c, kit.IconGlobe, "国家 / 地区 · 活跃用户", nil)
				kit.CompactEmptyState(c, kit.IconGlobe, "这段时间没有国家 / 地区数据")
				return
			}
			widgets.RankBars(c, widgets.RankData{Title: "国家 / 地区 · 活跃用户", Icon: kit.IconGlobe, Items: items, Kind: widgets.Count})
		})
	}).Label("国家 / 地区分布")
}

// recent is an issue new or regressed in the range, at when.
type recent struct {
	api.Issue
	regressed bool
	when      int64
}

func (s *state) recentIssues(c *ui.Context) {
	tz := s.pc.TZ()
	from, _ := s.pc.Range().Ms(time.Now(), tz)
	half(c, "最近的新 issue 和回归", func() {
		kit.CardHeader(c, kit.IconBug, "最近的新 issue / 回归", nil)
		s.issues.View(c, func(v *api.IssueListResponse) {
			var list []recent
			for _, i := range v.Issues {
				if i.RegressedAtMs >= from {
					list = append(list, recent{i, true, i.RegressedAtMs})
				} else if i.FirstSeenMs >= from {
					list = append(list, recent{i, false, i.FirstSeenMs})
				}
			}
			slices.SortStableFunc(list, func(a, b recent) int { return cmp.Compare(b.when, a.when) })
			if len(list) == 0 {
				kit.CompactEmptyState(c, kit.IconCircleCheck, "这段时间没有新 issue，也没有回归")
				return
			}
			for i, r := range list[:min(5, len(list))] {
				s.issueRow(c.Key(i), r)
			}
		})
	})
}

func (s *state) issueRow(c *ui.Context, r recent) {
	t := c.Theme()
	row := ui.Row(c).Gap(10).Padding(6, 6).Radius(8).AlignItems(ui.Center).Cursor(ui.CursorPointer).Children(func() {
		tag, col := "新", t.Accent
		if r.regressed {
			tag, col = "回归", t.Danger
		}
		ui.Row(c).Width(44).Shrink(0).Children(func() { kit.Chip(c, tag, col) })
		ui.Column(c).Gap(2).Grow(1).MinWidth(0).Children(func() {
			ui.Text(c, r.Title).SingleLine().FontSize(13)
			ui.Text(c, r.ShortID).FontSize(11).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
		})
		ui.Text(c, fmt.Sprintf("%d 次 · %d 人", r.Count, r.UserCount)).MinWidth(84).Shrink(0).TextAlign(ui.End).FontSize(11).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
		ui.Text(c, anakit.Relative(r.when, time.Now(), s.pc.TZ())).Width(60).Shrink(0).TextAlign(ui.End).FontSize(11).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
	}).Role(ui.RoleButton).Label("打开 " + r.ShortID)
	if row.Hovered() {
		row.Background(t.SurfaceHover)
	}
	if row.Clicked() {
		s.pc.OpenIssue(r.ShortID)
	}
}

// ingestLine is the queue backlog; hidden when the device may not read
// it or the request failed.
func (s *state) ingestLine(c *ui.Context) {
	v, ok := s.ingest.Value()
	if !ok || s.ingest.Phase() == kit.Failed {
		return
	}
	t := c.Theme()
	var parts []string
	worst := t.Success
	for _, sp := range v.Spool {
		var n int64
		for _, cs := range sp.Consumers {
			n = max(n, cs.Backlog)
		}
		parts = append(parts, fmt.Sprintf("%s 积压 %s 条", topicLabel(sp.Topic), widgets.FormatInt(float64(n))))
		if sp.Full {
			worst = t.Danger
		} else if n > 1000 && worst != t.Danger {
			worst = t.Warning
		}
	}
	if ec := v.EventsConsumer; ec != nil && ec.Retrying {
		parts = append(parts, "写入 ClickHouse 正在重试")
		worst = t.Warning
	}
	if len(parts) == 0 {
		return
	}
	style.Card(t, ui.Row(c).Gap(10).AlignItems(ui.Center).Padding(12, style.S5)).Children(func() {
		ui.Icon(c, kit.IconHeartPulse).Size(15, 15).TextColor(worst)
		kit.Dot(c, worst)
		ui.Text(c, "摄入健康").FontSize(12).FontWeight(600)
		ui.Text(c, strings.Join(parts, " · ")).FontSize(12).FontFeatures(style.Tnum).TextColor(t.TextMuted).Grow(1).MinWidth(0)
		ui.Text(c, fmt.Sprintf("近 24 小时接收 %s 条", widgets.FormatInt(float64(v.BatchAccepted)))).FontSize(12).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
	}).Label("摄入健康")
}

func topicLabel(topic string) string {
	switch topic {
	case "analytics":
		return "分析队列"
	case "sentry":
		return "崩溃队列"
	}
	return topic
}

// --- the server and the device ---

func (s *state) connection(c *ui.Context) {
	ui.Row(c).Gap(16).AlignItems(ui.Stretch).Children(func() {
		kit.Card(c, func() {
			kit.CardHeader(c, kit.IconServer, "服务器", nil)
			s.server.View(c, func(v serverAt) {
				kit.KeyValue(c, "版本", v.Version)
				if v.Commit != "" {
					kit.KeyValue(c, "提交", v.Commit)
				}
				kit.KeyValue(c, "默认时区", v.TZ)
				skew := time.Duration(v.TimeMs-v.local.UnixMilli()) * time.Millisecond
				kit.KeyValue(c, "时钟偏差", skewText(skew))
			})
		}).Grow(1).Basis(0).Label("服务器")
		kit.Card(c, func() {
			kit.CardHeader(c, kit.IconLaptop, "这台设备", nil)
			s.me.View(c, func(m *api.Me) {
				kit.KeyValue(c, "名字", m.Name)
				kit.KeyValue(c, "角色", RoleLabel(m.Role))
				scope := "全部项目"
				if len(m.Projects) > 0 {
					scope = strings.Join(m.Projects, ", ")
				}
				kit.KeyValue(c, "项目范围", scope)
			})
		}).Grow(1).Basis(0).Label("这台设备")
	})
}

func skewText(d time.Duration) string {
	a := d
	if a < 0 {
		a = -a
	}
	if a < 2*time.Second {
		return "无"
	}
	dir := "快"
	if d < 0 {
		dir = "慢"
	}
	return fmt.Sprintf("服务器比本机%s %s", dir, a.Round(time.Second))
}

// RoleLabel is a role in words.
func RoleLabel(r api.Role) string {
	switch r {
	case api.RoleAdmin:
		return "admin（全部）"
	case api.RoleMember:
		return "member（读 + 改 issue 状态）"
	case api.RoleViewer:
		return "viewer（只读）"
	}
	return string(r)
}
