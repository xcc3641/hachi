// Package funnel is the 漏斗 page (M4-4): 2–10 steps, each an event with
// optional conditions, a conversion window, an optional breakdown; the
// bars, and a table of people, conversion and drop-off per step, which
// the client computes from the server's counts.
package funnel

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
	ID:      "funnel",
	Title:   "漏斗",
	Icon:    kit.IconFunnel,
	Group:   nav.GroupAnalytics,
	Sources: nav.SourcesSplit,
	Build:   build,
}

const maxSteps = 10

var (
	windows      = []time.Duration{time.Hour, 24 * time.Hour, 7 * 24 * time.Hour, 30 * 24 * time.Hour}
	windowLabels = []string{"1 小时", "1 天", "7 天", "30 天", "自定义"}
)

type step struct {
	Event   string
	Rows    []filterbar.Row
	showing bool // the step's conditions are open
}

// spec is what the page queries with.
type spec struct {
	Steps     []api.FunnelStep
	WindowMs  int64
	Breakdown string
	Bar       filterbar.State
}

func (s spec) key() string {
	b, _ := json.Marshal(struct {
		S []api.FunnelStep
		W int64
		B api.PropRef
		F string
	}{s.Steps, s.WindowMs, filterbar.ParseProp(s.Breakdown), s.Bar.Key()})
	return string(b)
}

func (s spec) request(project string, from, to int64, tz string) api.FunnelRequest {
	req := api.FunnelRequest{Filter: s.Bar.Filter(project, from, to, tz), Steps: s.Steps, WindowMs: s.WindowMs}
	if p := filterbar.ParseProp(s.Breakdown); p.Name != "" {
		req.Breakdown = &p
		req.Limit = 10
	}
	return req
}

// ready reports whether every step has an event, and there are at least
// two.
func (s spec) ready() bool {
	if len(s.Steps) < 2 {
		return false
	}
	return !slices.ContainsFunc(s.Steps, func(st api.FunnelStep) bool { return st.Event == "" })
}

type answer = filterbar.Timed[*api.FunnelResponse]

type state struct {
	pc   nav.PageContext
	meta filterbar.Meta

	steps       []step
	autoFilled  map[string]bool
	window      int
	customHours float64
	breakdown   string
	bar         filterbar.State
	deb         filterbar.Debounced[spec]
	res         kit.Resource[answer]
}

func build(pc nav.PageContext) nav.View {
	s := &state{
		pc:          pc,
		steps:       []step{{}, {}},
		autoFilled:  map[string]bool{},
		window:      2,
		customHours: 48,
		deb:         filterbar.Debounced[spec]{Delay: 400 * time.Millisecond},
	}
	s.res = kit.Resource[answer]{
		Empty: func(a answer) bool {
			return a.V == nil || len(a.V.Overall.Steps) == 0 || a.V.Overall.Steps[0].Users == 0
		},
		EmptyText: "这段时间没有人做第 1 步",
	}
	return s.view
}

func (s *state) spec() spec {
	sp := spec{Breakdown: strings.TrimSpace(s.breakdown), Bar: s.bar.Clone()}
	for _, st := range s.steps {
		sp.Steps = append(sp.Steps, api.FunnelStep{Event: strings.TrimSpace(st.Event), Where: filterbar.State{Rows: st.Rows}.Conditions()})
	}
	if s.window < len(windows) {
		sp.WindowMs = windows[s.window].Milliseconds()
	} else {
		sp.WindowMs = int64(max(s.customHours, 1) * float64(time.Hour/time.Millisecond))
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
	if !s.autoFilled[p.Slug] && len(s.steps) == 2 && strings.TrimSpace(s.steps[0].Event) == "" && strings.TrimSpace(s.steps[1].Event) == "" {
		if rec := RecommendedSteps(s.meta.EventNames()); len(rec) >= 2 {
			s.steps[0].Event = rec[0]
			s.steps[1].Event = rec[1]
			s.autoFilled[p.Slug] = true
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
	if sp.ready() {
		s.res.Fetch = filterbar.Keyed(key, func(ctx context.Context, cl *client.Client) (*api.FunnelResponse, error) {
			f, t := rng.Ms(time.Now(), tz)
			return cl.Funnel(ctx, sp.request(slug, f, t, tz.String()))
		})
		s.res.Use(c, pc, slug, rng.Key(), sp.key())
	}
	kit.ScrollPage(c, func() {
		s.editor(c)
		if v, ok := s.res.Value(); ok && sp.ready() && v.V != nil && len(v.V.Overall.Steps) >= 2 && (v.Key == key || s.res.Err() == nil) {
			if line := BuildFunnelInsight(v.V.Overall.Steps); line != "" {
				kit.InsightBar(c.Key("fn-insight"), c.Theme().Accent, line, "", nil)
			}
		}
		kit.Card(c, func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				filterbar.Title(c, "转化").Grow(1)
				if v, ok := s.res.Value(); ok && sp.ready() {
					filterbar.Took(c, v.Took, s.res.Loading())
				}
			})
			if !sp.ready() {
				ui.Column(c).Center().Gap(style.S3).Padding(style.S6, 0).Children(func() {
					kit.EmptyState(c, "给每一步选一个事件（至少两步）")
					if rec := RecommendedSteps(s.meta.EventNames()); len(rec) >= 2 {
						lbl := "一键生成推荐漏斗：" + strings.Join(rec, " → ")
						if ui.PrimaryButton(c, lbl).Clicked() {
							s.steps = make([]step, len(rec))
							for i, ev := range rec {
								s.steps[i] = step{Event: ev}
							}
						}
					}
				})
				return
			}
			filterbar.View(c, &s.res, key, func(a answer) { s.result(c, a.V) })
		}).Label("漏斗结果")
	})
}

func (s *state) editor(c *ui.Context) {
	t := c.Theme()
	kit.Card(c, func() {
		filterbar.Title(c, "步骤")
		move, remove := -1, -1
		dir := 0
		for i := range s.steps {
			st := &s.steps[i]
			n := i + 1
			ui.Column(c.Key(i)).Gap(6).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, fmt.Sprintf("第 %d 步", n)).FontSize(12).TextColor(t.TextMuted).Width(48)
					filterbar.EventPicker(c, &s.meta, &st.Event, fmt.Sprintf("第 %d 步事件", n), "事件名")
					label := "＋ 条件"
					if len(st.Rows) > 0 {
						label = fmt.Sprintf("条件（%d）", len(st.Rows))
					}
					if ui.Button(c, label).Label(fmt.Sprintf("第 %d 步条件", n)).Clicked() {
						st.showing = !st.showing
						if st.showing && len(st.Rows) == 0 {
							st.Rows = append(st.Rows, filterbar.Row{Op: api.OpEq})
						}
					}
					if ui.Button(c, "上移").Label(fmt.Sprintf("第 %d 步上移", n)).Disabled(i == 0).Clicked() {
						move, dir = i, -1
					}
					if ui.Button(c, "下移").Label(fmt.Sprintf("第 %d 步下移", n)).Disabled(i == len(s.steps)-1).Clicked() {
						move, dir = i, 1
					}
					if ui.Button(c, "删除").Label(fmt.Sprintf("删除第 %d 步", n)).Disabled(len(s.steps) <= 2).Clicked() {
						remove = i
					}
				})
				if st.showing {
					ui.Column(c.Key("conds")).Gap(6).Margin(0, 0, 0, 56).Transition(style.TransitionCollapse()).Children(func() {
						prefix := fmt.Sprintf("第 %d 步", n)
						filterbar.RowsView(c, &s.meta, &st.Rows, prefix)
						filterbar.AddButton(c, &st.Rows, prefix)
					})
				}
			})
		}
		switch {
		case move >= 0:
			j := move + dir
			s.steps[move], s.steps[j] = s.steps[j], s.steps[move]
		case remove >= 0:
			s.steps = slices.Delete(s.steps, remove, remove+1)
		}
		ui.Row(c).Gap(12).AlignItems(ui.Center).Wrap().Children(func() {
			if ui.Button(c, "＋ 添加步骤").Disabled(len(s.steps) >= maxSteps).Clicked() {
				s.steps = append(s.steps, step{})
			}
			ui.Spacer(c)
			ui.Text(c, "转化窗口").FontSize(12).TextColor(t.TextMuted)
			ui.Segmented(c, &s.window, windowLabels...).Label("转化窗口")
			if s.window == len(windows) {
				ui.NumberInput(c, &s.customHours, 1, 400*24, 1).Label("窗口小时数").Width(90)
				ui.Text(c, "小时").FontSize(12).TextColor(t.TextMuted)
			}
			ui.Text(c, "拆分").FontSize(12).TextColor(t.TextMuted)
			filterbar.PropPicker(c, &s.meta, &s.breakdown, "按属性拆分", "不拆分，或属性名")
		})
		filterbar.Bar(c, &s.meta, &s.bar)
	}).Label("漏斗步骤")
}

var tableCols = []struct {
	title string
	w     float32
}{{"步骤", 0}, {"人数", 80}, {"相对上一步", 90}, {"相对第一步", 90}, {"流失", 80}, {"中位间隔", 100}}

func (s *state) result(c *ui.Context, r *api.FunnelResponse) {
	t := c.Theme()
	d := widgets.FromFunnel(*r)
	widgets.FunnelBars(c, d)
	ui.Divider(c)
	rows := anakit.FunnelRows(r.Overall.Steps)
	ui.Column(c).Gap(2).Selectable().Children(func() {
		ui.Row(c).Gap(12).Padding(4, 6).AlignItems(ui.Center).Children(func() {
			for _, col := range tableCols {
				cell(c, col.title, col.w, t.TextMuted, true)
			}
		})
		for i, rw := range rows {
			ui.Row(c.Key(i)).Gap(12).Padding(4, 6).AlignItems(ui.Center).Children(func() {
				cell(c, fmt.Sprintf("%d. %s", i+1, rw.Name), 0, t.Text, false)
				cell(c, widgets.FormatInt(float64(rw.Users)), 80, t.Text, false)
				cell(c, rw.FromPrev, 90, t.Text, false)
				cell(c, rw.FromFirst, 90, t.Text, false)
				cell(c, widgets.FormatInt(float64(rw.Dropped)), 80, t.Text, false)
				cell(c, rw.Median, 100, t.TextMuted, false)
			})
		}
	})
	ui.Text(c, "总转化 "+widgets.Percent.Full(anakit.Overall(r.Overall.Steps))).FontSize(12).FontFeatures(style.Tnum).TextColor(t.TextMuted).Padding(2, 6)
	if len(r.Breakdowns) > 0 {
		s.breakdowns(c, r)
	}
}

func cell(c *ui.Context, text string, w float32, col ui.Color, head bool) {
	e := ui.Text(c, text).SingleLine().FontSize(12).TextColor(col)
	if w > 0 {
		e.Width(w).Shrink(0).TextAlign(ui.End).FontFeatures(style.Tnum)
	} else {
		e.Grow(1).Basis(0).MinWidth(0)
	}
	if head {
		e.Bold()
	}
}

// breakdowns is a row per value: its people at each step and the share
// of step 1 who reached the last.
func (s *state) breakdowns(c *ui.Context, r *api.FunnelResponse) {
	t := c.Theme()
	n := len(r.Overall.Steps)
	ui.Text(c, "按 "+filterbar.PropText(filterbar.ParseProp(s.breakdown))+" 拆分").FontWeight(600).FontSize(13).Margin(8, 0, 0, 0)
	ui.Column(c).Gap(2).Selectable().Children(func() {
		ui.Row(c).Gap(12).Padding(4, 6).AlignItems(ui.Center).Children(func() {
			cell(c, "值", 0, t.TextMuted, true)
			for k := range n {
				cell(c, fmt.Sprintf("第 %d 步", k+1), 72, t.TextMuted, true)
			}
			cell(c, "总转化", 80, t.TextMuted, true)
		})
		bdProp := filterbar.ParseProp(s.breakdown)
		isCountry := bdProp == api.PropRef{Kind: api.PropColumn, Name: api.ColumnCountry}
		isPlatform := bdProp == api.PropRef{Kind: api.PropColumn, Name: api.ColumnPlatform}
		for i, g := range widgets.FromFunnel(*r).Groups {
			raw := r.Breakdowns[i].Breakdown
			name := g.Name
			switch {
			case isCountry:
				name = kit.CountryBreakdownLabel(name)
			case isPlatform:
				name = kit.PlatformBreakdownLabel(raw)
			}
			ui.Row(c.Key(i)).Gap(12).Padding(4, 6).AlignItems(ui.Center).Children(func() {
				if isPlatform && raw != "$other" && raw != api.BreakdownNotSet && raw != "" {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Grow(1).Basis(0).MinWidth(0).Children(func() {
						ui.Icon(c, kit.PlatformIcon(raw)).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, name).SingleLine().FontSize(12).TextColor(t.Text)
					})
				} else {
					cell(c, name, 0, t.Text, false)
				}
				for k := range n {
					v := "—"
					if k < len(g.Steps) {
						v = widgets.FormatInt(float64(g.Steps[k].Users))
					}
					cell(c, v, 72, t.Text, false)
				}
				cell(c, widgets.Percent.Full(anakit.Overall(r.Breakdowns[i].Steps)), 80, t.Text, false)
			})
		}
	})
}
