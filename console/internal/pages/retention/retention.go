// Package retention is the 留存 page (M4-4): a start event, a return
// event (the same by default, or any), by the day or week; the cohort
// grid (cells not due are blank, the weighted average on top) and the
// day-N lines under it.
package retention

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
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
	ID:      "retention",
	Title:   "留存",
	Icon:    kit.IconRetention,
	Group:   nav.GroupAnalytics,
	Sources: nav.SourcesSplit,
	Build:   build,
}

var (
	intervals      = []api.Interval{api.IntervalDay, api.IntervalWeek}
	intervalLabels = []string{"按天", "按周"}
)

type spec struct {
	Start, Return string
	Interval      api.Interval
	ByPlatform    bool
	Bar           filterbar.State
}

func (s spec) key() string {
	b, _ := json.Marshal(struct {
		S, R string
		I    api.Interval
		P    bool
		F    string
	}{s.Start, s.Return, s.Interval, s.ByPlatform, s.Bar.Key()})
	return string(b)
}

type answer = filterbar.Timed[*api.RetentionResponse]

type state struct {
	pc   nav.PageContext
	meta filterbar.Meta

	start, ret string
	anyReturn  bool
	byPlatform bool
	autoPicked map[string]bool
	interval   int
	groupIdx   int // 0 = 全部, 1.. = breakdown index + 1
	bar        filterbar.State
	deb        filterbar.Debounced[spec]
	res        kit.Resource[answer]
	cmpLine    widgets.LineState
	line       widgets.LineState
}

func build(pc nav.PageContext) nav.View {
	s := &state{
		pc:         pc,
		byPlatform: true,
		autoPicked: map[string]bool{},
		deb:        filterbar.Debounced[spec]{Delay: 400 * time.Millisecond},
	}
	s.res = kit.Resource[answer]{
		Empty:     func(a answer) bool { return a.V == nil || len(a.V.Cohorts) == 0 },
		EmptyText: "这段时间没有人做起始事件",
	}
	return s.view
}

func (s *state) spec() spec {
	sp := spec{Start: strings.TrimSpace(s.start), Interval: intervals[s.interval], ByPlatform: s.byPlatform, Bar: s.bar.Clone()}
	switch {
	case s.anyReturn:
		sp.Return = ""
	case strings.TrimSpace(s.ret) == "":
		sp.Return = sp.Start // the same by default
	default:
		sp.Return = strings.TrimSpace(s.ret)
	}
	return sp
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
	snapped := false
	if strings.TrimSpace(s.start) == "" && !s.autoPicked[p.Slug] {
		if def := DefaultStartEvent(s.meta.EventNames()); def != "" {
			s.start = def
			s.autoPicked[p.Slug] = true
			snapped = true
		}
	}
	want := s.spec()
	if snapped {
		s.deb.Snap(want.key(), want)
	}
	sp := s.deb.Use(c, want.key(), want)
	rng, tz, slug := pc.Range(), pc.TZ(), p.Slug
	key := fmt.Sprint(slug, "|", rng.Key(), "|", sp.key(), "|", pc.RefreshGen())
	if sp.Start != "" {
		s.res.Fetch = filterbar.Keyed(key, func(ctx context.Context, cl *client.Client) (*api.RetentionResponse, error) {
			f, t := rng.Ms(time.Now(), tz)
			req := api.RetentionRequest{
				Filter: sp.Bar.Filter(slug, f, t, tz.String()), StartEvent: sp.Start, ReturnEvent: sp.Return,
				Interval: sp.Interval, Periods: anakit.RetentionPeriods(time.Duration(t-f)*time.Millisecond, sp.Interval),
			}
			if sp.ByPlatform {
				req.Breakdown = &api.PropRef{Kind: api.PropColumn, Name: api.ColumnPlatform}
				req.Limit = 6
			}
			r, err := cl.Retention(ctx, req)
			if err != nil {
				return nil, err
			}
			trimmed := anakit.TrimCohorts(*r)
			return &trimmed, nil
		})
		s.res.Use(c, pc, slug, rng.Key(), sp.key())
	}
	kit.ScrollPage(c, func() {
		s.controls(c)
		if sp.Start == "" {
			kit.Card(c, func() { kit.EmptyState(c, "选一个起始事件") })
			return
		}
		if v, ok := s.res.Value(); ok && v.V != nil && len(v.V.Cohorts) > 0 && (v.Key == key || s.res.Err() == nil) {
			unit := "天"
			if v.V.Interval == api.IntervalWeek {
				unit = "周"
			}
			if line := BuildRetentionInsight(*v.V, unit, kit.PlatformBreakdownLabel); line != "" {
				kit.InsightBar(c.Key("ret-insight"), c.Theme().Accent, line, "", nil)
			}
		}
		if v, ok := s.res.Value(); ok && v.V != nil && len(v.V.Breakdowns) > 0 && (v.Key == key || s.res.Err() == nil) {
			s.platformCompare(c, v.V, tz)
		}
		kit.Card(c, func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				ret := sp.Return
				if ret == "" {
					ret = "任意事件"
				}
				filterbar.Title(c, sp.Start+" → "+ret+" · "+intervalLabels[s.interval]).Grow(1)
				if v, ok := s.res.Value(); ok && v.V != nil && len(v.V.Breakdowns) > 0 {
					opts := make([]string, 0, len(v.V.Breakdowns)+1)
					opts = append(opts, "全部")
					for _, g := range v.V.Breakdowns {
						opts = append(opts, kit.PlatformBreakdownLabel(g.Breakdown))
					}
					if s.groupIdx >= len(opts) {
						s.groupIdx = 0
					}
					ui.Segmented(c, &s.groupIdx, opts...).Label("留存分组")
				} else {
					s.groupIdx = 0
				}
				if v, ok := s.res.Value(); ok {
					filterbar.Took(c, v.Took, s.res.Loading())
				}
			})
			filterbar.View(c, &s.res, key, func(a answer) {
				active := s.activeResponse(*a.V)
				d := widgets.FromRetention(active, tz)
				ui.ScrollHorizontal(c).Children(func() { widgets.RetentionGrid(c, d) })
			})
		}).Label("留存表")
		if v, ok := s.res.Value(); ok && v.V != nil && len(v.V.Cohorts) > 0 && (v.Key == key || s.res.Err() == nil) {
			active := s.activeResponse(*v.V)
			s.dayN(c, &active)
		}
	})
}

func (s *state) activeResponse(r api.RetentionResponse) api.RetentionResponse {
	if s.groupIdx > 0 && s.groupIdx-1 < len(r.Breakdowns) {
		return api.RetentionResponse{Interval: r.Interval, Cohorts: r.Breakdowns[s.groupIdx-1].Cohorts}
	}
	return r
}

func (s *state) platformCompare(c *ui.Context, r *api.RetentionResponse, tz *time.Location) {
	t := c.Theme()
	unit := "天"
	if r.Interval == api.IntervalWeek {
		unit = "周"
	}
	labels, series, sums := anakit.RetentionBreakdownCurves(*r, tz, unit, kit.PlatformBreakdownLabel, func(raw string) ui.Color {
		return kit.PlatformColor(raw, t.TextMuted)
	})
	if len(series) == 0 {
		return
	}
	kit.Card(c, func() {
		ui.Row(c).Gap(style.S4).AlignItems(ui.Center).Wrap().Children(func() {
			for i, sm := range sums {
				pm := kit.LookupPlatform(sm.Raw)
				col := kit.PlatformColor(sm.Raw, t.TextMuted)
				var parts []string
				for _, k := range []int{1, 7, 14} {
					if k < len(sm.Average) && !math.IsNaN(sm.Average[k]) {
						parts = append(parts, fmt.Sprintf("第 %d %s %s", k, unit, widgets.Percent.Full(sm.Average[k])))
					}
				}
				if len(parts) == 0 && len(sm.Average) > 0 && !math.IsNaN(sm.Average[0]) {
					parts = append(parts, fmt.Sprintf("第 0 %s %s", unit, widgets.Percent.Full(sm.Average[0])))
				}
				ui.Row(c.Key(i)).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(8, 8).Radius(4).Background(col).Shrink(0)
					ui.Icon(c, pm.Icon).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
					ui.Text(c, sm.Label).FontSize(style.SizeSmall).FontWeight(600).NoWrap()
					ui.Text(c, fmt.Sprintf("%s 人", widgets.FormatInt(float64(sm.Users)))).FontSize(style.SizeTiny).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
					if len(parts) > 0 {
						ui.Text(c, "· "+strings.Join(parts, " · ")).FontSize(style.SizeTiny).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
					}
				})
			}
		})
		widgets.LineChart(c, &s.cmpLine, widgets.LineData{
			Title:  "按平台留存曲线对比（加权平均）",
			X:      widgets.Axis{Labels: labels},
			Series: series,
			Kind:   widgets.Percent,
			Height: 210,
		})
	}).Label("按平台留存对比")
}

func (s *state) controls(c *ui.Context) {
	t := c.Theme()
	kit.Card(c, func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
			ui.Text(c, "起始事件").FontSize(12).TextColor(t.TextMuted)
			filterbar.EventPicker(c, &s.meta, &s.start, "选择起始事件", "事件名")
			ui.Text(c, "回访事件").FontSize(12).TextColor(t.TextMuted)
			if !s.anyReturn {
				filterbar.EventPicker(c, &s.meta, &s.ret, "选择回访事件", "同起始事件")
			}
			ui.Checkbox(c, &s.anyReturn, "任意事件算回访")
			ui.Checkbox(c, &s.byPlatform, "按平台对比")
			ui.Spacer(c)
			ui.Segmented(c, &s.interval, intervalLabels...).Label("留存粒度")
		})
		filterbar.Bar(c, &s.meta, &s.bar)
		if names := s.meta.EventNames(); len(names) > 0 {
			limit := min(4, len(names))
			ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, "常用事件").FontSize(style.SizeTiny).TextColor(t.TextMuted)
				for _, nm := range names[:limit] {
					nm := nm
					if kit.QuickChip(c.Key("ret-q-"+nm), nm, s.start == nm) {
						s.start = nm
					}
				}
			})
		}
	}).Label("留存条件")
}

// dayN is the share back on day 1 / 7 / 14 / 30 of each cohort, those the
// range reaches.
func (s *state) dayN(c *ui.Context, r *api.RetentionResponse) {
	unit := "天"
	if r.Interval == api.IntervalWeek {
		unit = "周"
	}
	ns := anakit.DayNs
	if r.Interval == api.IntervalWeek {
		ns = []int{1, 2, 4, 8}
	}
	lines := anakit.DayNLines(*r, ns, unit)
	if len(lines) == 0 {
		return
	}
	ms := make([]int64, len(r.Cohorts))
	for i, co := range r.Cohorts {
		ms[i] = co.StartMs
	}
	kit.Card(c, func() {
		widgets.LineChart(c, &s.line, widgets.LineData{
			Title:  "第 N " + unit + "留存 · 按群组",
			X:      widgets.Axis{Ms: ms, Interval: r.Interval, TZ: s.pc.TZ()},
			Series: lines,
			Kind:   widgets.Percent,
			Area:   true,
			Height: 200,
		})
	}).Label("第 N 天留存")
}
