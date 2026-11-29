package widgets

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"github.com/xcc3641/hachi/console/internal/style"
)

// BarState keeps the band under the pointer (-1 for none), the series
// switched off in the legend, and the plot's size.
type BarState struct {
	Hover  int
	Hidden map[string]bool

	inited   bool
	wasHover bool
	w, h     float32
	morph    seriesMorph
}

func (s *BarState) init() {
	if !s.inited {
		s.Hover, s.inited = -1, true
	}
	if s.Hidden == nil {
		s.Hidden = map[string]bool{}
	}
}

// BarChart draws d: a bar per bucket, or a stack of the series per
// bucket (Stacked), with the line chart's axes, grid and legend; bar
// width and gaps follow the number of buckets. The tooltip lists the
// series (each segment and the total when stacked).
func BarChart(c *ui.Context, s *BarState, d BarData) ui.Element {
	s.init()
	pal := PaletteFor(c.Theme())
	height := d.Height
	if height == 0 {
		height = 220
	}
	n := d.X.Len()
	visible := func(k int) bool { return !s.Hidden[d.Series[k].Name] }
	return ui.Column(c).Gap(10).Children(func() {
		var legend func()
		if len(d.Series) > 1 {
			legend = func() {
				items := make([]LegendItem, len(d.Series))
				for k, se := range d.Series {
					items[k] = LegendItem{Name: se.Name, Color: pal.ColorFor(k, d.Series[k].Name), Hidden: !visible(k)}
				}
				if i := Legend(c, items, true); i >= 0 {
					name := d.Series[i].Name
					s.Hidden[name] = !s.Hidden[name]
				}
			}
		}
		header(c, pal, d.Icon, d.Title, legend)
		if n == 0 || len(d.Series) == 0 {
			noData(c, pal, height)
			return
		}
		barBody(c, s, d, pal, height, n, visible)
	})
}

func barBody(c *ui.Context, s *BarState, d BarData, pal Palette, height float32, n int, visible func(int) bool) {
	w := s.w
	if w <= 0 {
		w = 640
	}
	groups := 1
	if !d.Stacked {
		groups = 0
		for k := range d.Series {
			if visible(k) {
				groups++
			}
		}
	}
	bands := BandsFor(n, w, groups)
	// Hidden series stack as zeros, so the others keep their colors and
	// places.
	values := make([][]float64, len(d.Series))
	for k, se := range d.Series {
		values[k] = make([]float64, n)
		for i := range n {
			if v := se.at(i); visible(k) && !math.IsNaN(v) && v > 0 {
				values[k][i] = v
			}
		}
	}
	total := func(i int) float64 {
		t := 0.0
		for _, v := range values {
			t += v[i]
		}
		return t
	}
	hi := 0.0
	if d.Stacked {
		for i := range n {
			hi = math.Max(hi, total(i))
		}
	} else {
		for _, v := range values {
			hi = maxOf(hi, v)
		}
	}
	y := NiceTicks(hi, 4, d.Kind.integer())
	mids := make([]float32, n)
	for i := range mids {
		mids[i] = bands.Mid(i)
	}
	axes := chart.Axes{
		Left:   yTicks(y, d.Kind),
		Bottom: xTicks(d.X.ticks(w/float32(n)), func(i int) float32 { return mids[i] }),
		Label:  axisLabel(c, pal),
	}
	// Side by side when not stacked: each band split among the visible
	// series.
	var shown []int
	for k := range d.Series {
		if visible(k) {
			shown = append(shown, k)
		}
	}
	describe := func(i int) string {
		out := d.X.Title(i)
		for _, k := range shown {
			out += "，" + d.Series[k].Name + " " + d.Kind.Full(values[k][i])
		}
		return out
	}
	barPx := w * bands.Width()
	radius := float32(0)
	switch {
	case barPx >= 16:
		radius = 5
	case barPx >= 10:
		radius = 4
	case barPx >= 5:
		radius = 2.5
	}
	barBottomAlpha := float32(0.84)
	if pal.Dark {
		barBottomAlpha = 0.78
	}

	// Normalized bar heights [0..1] per series, morphed smoothly on range,
	// filter, or legend changes (and gently grown from 0 on first appear).
	targets := make(map[string][]float32, len(d.Series))
	for k, se := range d.Series {
		hs := make([]float32, n)
		for i := range n {
			if values[k][i] > 0 {
				hs[i] = y.At(values[k][i])
			}
		}
		targets[se.Name] = hs
	}
	instant := c.Instant() || c.Preferences().ReduceMotion
	if s.morph.update(c.Now(), targets, style.DurationChart, instant) {
		c.AnimationFrame()
	}
	heights := make([][]float32, len(d.Series))
	for k, se := range d.Series {
		if mv := s.morph.values(se.Name); len(mv) == n {
			heights[k] = mv
		} else {
			heights[k] = targets[se.Name]
		}
	}

	chart.Plot(c, axes, func(area ui.Element) {
		lb := area.LayoutBounds()
		if lb.W > 0 && (lb.W != s.w || lb.H != s.h) {
			s.w, s.h = lb.W, lb.H
			c.Invalidate()
		}
		area.Label(d.Title + " 绘图区")
		chart.Select(c, area, &s.Hover, mids, describe)
		wasHover := s.wasHover
		hiIdx := s.Hover
		s.wasHover = hiIdx >= 0 && hiIdx < n
		hoverLo := float32(-1)
		if s.wasHover {
			if !wasHover {
				hoverLo = area.Jump("hover-lo", bands.Lo(hiIdx))
			} else {
				hoverLo = area.AnimateTo("hover-lo", bands.Lo(hiIdx), style.AnimMicro())
			}
		}
		area.Draw(func(p *ui.Painter, r ui.Rect) {
			if hoverLo >= 0 {
				wd := bands.Width()
				pad := wd * 0.22
				x0, x1 := chart.X(r, hoverLo-pad), chart.X(r, hoverLo+wd+pad)
				p.Fill(ui.Rect{X: x0, Y: r.Y, W: x1 - x0, H: r.H}, pal.Text.Alpha(0.045), 6)
			}
			for _, t := range axes.Left {
				yy := chart.Y(r, t.At)
				if t.Value == 0 {
					p.Line(r.X, yy, r.X+r.W, yy, 1, pal.Border)
				} else {
					p.StrokePath((&ui.Path{}).MoveTo(r.X, yy).LineTo(r.X+r.W, yy).Cap(ui.ButtCap).Dash(0, 3, 3), 1, pal.Grid)
				}
			}
		})
		dimOthers := s.wasHover
		for i := range n {
			lo, wd := bands.Lo(i), bands.Width()
			dimOp := float32(1)
			if dimOthers && i != hiIdx {
				dimOp = 0.45
			}
			if d.Stacked {
				base := float32(0)
				top := -1
				for k := range heights {
					if heights[k][i] > 1e-4 {
						top = k
					}
				}
				for k := range heights {
					v := heights[k][i]
					if v <= 1e-4 {
						continue
					}
					col := pal.ColorFor(k, d.Series[k].Name)
					bar := chart.Rect(c.Key(fmt.Sprintf("sb-%d-%d", i, k)), chart.Span{Lo: lo, Hi: lo + wd}, chart.Span{Lo: base, Hi: min(base+v, 1)}).
						Gradient(col, col.Alpha(barBottomAlpha), 180).PassThrough()
					if k == top {
						bar.Radius(radius, radius, 0, 0)
					}
					if base > 0 {
						// 2px of the card background cleanly separates stacked slices.
						bar.BorderWidth(0, 0, 2, 0).BorderColor(pal.Plot)
					}
					bar.Opacity(bar.AnimateTo("dim", dimOp, style.AnimMicroFade()))
					base += v
				}
				continue
			}
			if len(shown) == 0 {
				continue
			}
			sub := wd / float32(len(shown))
			innerGap := float32(0)
			if len(shown) > 1 && w > 0 {
				innerGap = min(sub*0.16, 2.5/w)
			}
			for j, k := range shown {
				v := heights[k][i]
				if v <= 1e-4 {
					continue
				}
				col := pal.ColorFor(k, d.Series[k].Name)
				x0 := lo + float32(j)*sub + innerGap/2
				x1 := lo + float32(j+1)*sub - innerGap/2
				r := min(radius, w*(x1-x0)/2)
				bar := chart.Rect(c.Key(fmt.Sprintf("gb-%d-%d", i, k)), chart.Span{Lo: x0, Hi: x1}, chart.Span{Lo: 0, Hi: min(v, 1)}).
					Gradient(col, col.Alpha(barBottomAlpha), 180).Radius(r, r, 0, 0).PassThrough()
				bar.Opacity(bar.AnimateTo("dim", dimOp, style.AnimMicroFade()))
			}
		}
		i := hiIdx
		if i < 0 || i >= n {
			return
		}
		rows := make([]tipRow, 0, len(shown)+1)
		// Stacked: top segment first, as the bar reads.
		order := shown
		if d.Stacked {
			order = make([]int, len(shown))
			for j, k := range shown {
				order[len(shown)-1-j] = k
			}
		}
		for _, k := range order {
			rows = append(rows, tipRow{Color: pal.ColorFor(k, d.Series[k].Name), Name: d.Series[k].Name, Value: d.Kind.Full(values[k][i])})
		}
		if d.Stacked && len(shown) > 1 {
			rows = append(rows, tipRow{Name: "合计", Value: d.Kind.Full(total(i)), Strong: true})
		}
		px, py, over := area.PointerPosition()
		if !over {
			px, py = mids[i]*s.w, 0
		}
		showTip(c, area, wasHover, pal, s.w, s.h, px, py, d.X.Title(i), rows)
	}).Height(height).Gap(6).Label(d.Title)
}

// RankBars draws d as horizontal bars, one row per item in its order,
// each as long as its share of the largest, for a top N such as crashes
// by version. Long labels are cut and shown whole in a tooltip.
func RankBars(c *ui.Context, d RankData) ui.Element {
	pal := PaletteFor(c.Theme())
	return ui.Column(c).Gap(6).Children(func() {
		header(c, pal, d.Icon, d.Title, nil)
		if len(d.Items) == 0 {
			noData(c, pal, 80)
			return
		}
		hi := 0.0
		for _, it := range d.Items {
			hi = math.Max(hi, it.Value)
		}
		for i, it := range d.Items {
			share := 0.0
			if hi > 0 && it.Value > 0 {
				share = it.Value / hi
			}
			row := ui.Column(c.Key(i)).Gap(6).Padding(6, 6).Radius(6).Transition(style.TransitionHover())
			if row.Hovered() {
				row.Background(pal.Text.Alpha(0.04))
			}
			tip := it.Label + "：" + d.Kind.Full(it.Value)
			if it.Note != "" {
				tip += "，" + it.Note
			}
			row.Tooltip(tip).Label(tip).Children(func() {
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					ui.Text(c, it.Label).SingleLine().Grow(1).MinWidth(0).FontSize(12.5).TextColor(pal.Text)
					if it.Note != "" {
						ui.Text(c, it.Note).NoWrap().FontSize(11).TextColor(pal.Muted)
					}
					ui.Text(c, d.Kind.Full(it.Value)).NoWrap().MinWidth(56).Shrink(0).TextAlign(ui.End).FontSize(12.5).FontWeight(550).FontFeatures("tnum").TextColor(pal.Text)
				})
				loA, hiA := float32(0.68), float32(0.95)
				if pal.Dark {
					loA, hiA = 0.76, 1.0
				}
				ui.Box(c).FillWidth().Height(5).Radius(2.5).Background(pal.Track).Children(func() {
					bar := ui.Box(c.Key("bar")).FillHeight().Radius(2.5).
						Gradient(pal.Color(0).Alpha(loA), pal.Color(0).Alpha(hiA), 90)
					if pct := animPct(c, bar, float32(share*100)); pct > 0 {
						bar.WidthPercent(pct)
					} else {
						bar.Width(0)
					}
				})
			})
		}
	})
}
