package widgets

import (
	"math"
	"slices"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"github.com/xcc3641/hachi/console/internal/style"
)

// LineState is what a line chart keeps between frames. Hover is the
// bucket under the pointer (or chosen with the arrow keys), -1 for none.
// Hidden holds the names of the series switched off in the legend
// (CompareKey for the comparison); the caller may read and set it, as to
// keep it across a reload. Colors stay with their series when others
// are hidden.
type LineState struct {
	Hover  int
	Hidden map[string]bool

	inited   bool
	wasHover bool
	w, h     float32 // the plot's size in the last frame
	ys       [][]float32
	cmpYs    [][]float32
	morph    seriesMorph
	pts      [][2]float32
	bx, by   []float32
}

// CompareKey is the key of the comparison lines in LineState.Hidden.
const CompareKey = "\x00compare"

func (s *LineState) init() {
	if !s.inited {
		s.Hover, s.inited = -1, true
	}
	if s.Hidden == nil {
		s.Hidden = map[string]bool{}
	}
}

// LineChart draws d: a y axis from 0 with round ticks and grid, time
// labels that never overlap, a legend that switches series off, an
// optional fill and dashed comparison, and on hover a rule, the points
// and a tooltip of every series in the bucket, largest first.
func LineChart(c *ui.Context, s *LineState, d LineData) ui.Element {
	s.init()
	pal := PaletteFor(c.Theme())
	height := d.Height
	if height == 0 {
		height = 220
	}
	n := d.X.Len()
	cmpName := d.CompareName
	if cmpName == "" {
		cmpName = "上一周期"
	}
	hasCmp := len(d.Compare) > 0
	showCmp := hasCmp && !s.Hidden[CompareKey]
	visible := func(k int) bool { return !s.Hidden[d.Series[k].Name] }

	return ui.Column(c).Gap(10).Children(func() {
		var legend func()
		if len(d.Series) > 1 || hasCmp {
			legend = func() {
				items := make([]LegendItem, 0, len(d.Series)+1)
				for k, se := range d.Series {
					items = append(items, LegendItem{Name: se.Name, Color: pal.ColorFor(k, d.Series[k].Name), Hidden: !visible(k)})
				}
				if hasCmp {
					items = append(items, LegendItem{Name: cmpName, Color: pal.Muted, Dashed: true, Hidden: !showCmp})
				}
				if i := Legend(c, items, true); i >= 0 {
					key := CompareKey
					if i < len(d.Series) {
						key = d.Series[i].Name
					}
					s.Hidden[key] = !s.Hidden[key]
				}
			}
		}
		header(c, pal, d.Icon, d.Title, legend)
		if n == 0 || len(d.Series) == 0 {
			noData(c, pal, height)
			return
		}
		lineBody(c, s, d, pal, height, n, showCmp, cmpName, visible)
	})
}

func lineBody(c *ui.Context, s *LineState, d LineData, pal Palette, height float32, n int, showCmp bool, cmpName string, visible func(int) bool) {
	hi := 0.0
	for k, se := range d.Series {
		if visible(k) {
			hi = maxOf(hi, se.Values)
			if showCmp && k < len(d.Compare) {
				hi = maxOf(hi, d.Compare[k].Values)
			}
		}
	}
	y := NiceTicks(hi, 4, d.Kind.integer())
	xs := make([]float32, n)
	for i := range xs {
		xs[i] = PointX(i, n)
	}
	w := s.w
	if w <= 0 {
		w = 640
	}
	slot := w
	if n > 1 {
		slot = w / float32(n-1)
	}
	axes := chart.Axes{
		Left:   yTicks(y, d.Kind),
		Bottom: xTicks(d.X.ticks(slot), func(i int) float32 { return xs[i] }),
		Label:  axisLabel(c, pal),
	}
	// Target fractions of every visible series, morphed smoothly from the
	// previous rendered geometry (or gently grown from 0 on first appear).
	targets := make(map[string][]float32, len(d.Series)+len(d.Compare))
	s.ys = slices.Grow(s.ys[:0], len(d.Series))[:len(d.Series)]
	for k, se := range d.Series {
		s.ys[k] = slices.Grow(s.ys[k][:0], n)[:n]
		for i := range n {
			s.ys[k][i] = y.At(se.at(i))
		}
		if visible(k) {
			targets[se.Name] = s.ys[k]
		}
	}
	s.cmpYs = slices.Grow(s.cmpYs[:0], len(d.Compare))[:len(d.Compare)]
	if showCmp {
		for k, se := range d.Compare {
			if k >= len(d.Series) || !visible(k) {
				continue
			}
			s.cmpYs[k] = slices.Grow(s.cmpYs[k][:0], n)[:n]
			for i := range n {
				s.cmpYs[k][i] = y.At(se.at(i))
			}
			targets["\x00cmp:"+d.Series[k].Name] = s.cmpYs[k]
		}
	}
	instant := c.Instant() || c.Preferences().ReduceMotion
	if s.morph.update(c.Now(), targets, style.DurationChart, instant) {
		c.AnimationFrame()
	}
	for k, se := range d.Series {
		if visible(k) {
			if mv := s.morph.values(se.Name); len(mv) == n {
				copy(s.ys[k], mv)
			}
		}
	}
	if showCmp {
		for k := range d.Compare {
			if k >= len(d.Series) || !visible(k) {
				continue
			}
			if mv := s.morph.values("\x00cmp:" + d.Series[k].Name); len(mv) == n {
				copy(s.cmpYs[k], mv)
			}
		}
	}
	describe := func(i int) string {
		out := d.X.Title(i)
		for k, se := range d.Series {
			if visible(k) {
				out += "，" + se.Name + " " + d.Kind.Full(se.at(i))
			}
		}
		return out
	}

	visCount := 0
	for k := range d.Series {
		if visible(k) {
			visCount++
		}
	}
	smooth := n <= 120
	curve := chart.CurveLinear
	if smooth {
		curve = chart.CurveMonotone
	}

	chart.Plot(c, axes, func(area ui.Element) {
		lb := area.LayoutBounds()
		if lb.W > 0 && (lb.W != s.w || lb.H != s.h) {
			s.w, s.h = lb.W, lb.H
			c.Invalidate() // the x labels depend on the width
		}
		area.Label(d.Title + " 绘图区")
		chart.Select(c, area, &s.Hover, xs, describe)
		wasHover := s.wasHover
		i := s.Hover
		s.wasHover = i >= 0 && i < n
		hoverX := float32(-1)
		if s.wasHover {
			if !wasHover {
				hoverX = area.Jump("hover-x", xs[i])
			} else {
				hoverX = area.AnimateTo("hover-x", xs[i], style.AnimMicro())
			}
		}
		area.Draw(func(p *ui.Painter, r ui.Rect) {
			for _, t := range axes.Left {
				yy := chart.Y(r, t.At)
				if t.Value == 0 {
					p.Line(r.X, yy, r.X+r.W, yy, 1, pal.Border)
				} else {
					p.StrokePath((&ui.Path{}).MoveTo(r.X, yy).LineTo(r.X+r.W, yy).Cap(ui.ButtCap).Dash(0, 3, 3), 1, pal.Grid)
				}
			}
			if hoverX >= 0 {
				hx := chart.X(r, hoverX)
				p.StrokePath((&ui.Path{}).MoveTo(hx, r.Y).LineTo(hx, r.Y+r.H).Cap(ui.ButtCap).Dash(0, 3, 3), 1, pal.Muted.Alpha(0.5))
			}
			if showCmp {
				for k := range d.Compare {
					if k >= len(d.Series) || !visible(k) || len(s.cmpYs[k]) != n {
						continue
					}
					cmpCol := pal.Muted.Alpha(0.68)
					if len(d.Series) > 1 {
						cmpCol = pal.ColorFor(k, d.Series[k].Name).Alpha(0.5)
					}
					p.StrokePath(chart.Line(r, xs, s.cmpYs[k], curve).Cap(ui.RoundCap).Join(ui.RoundJoin).Dash(0, 4, 4), 1.5, cmpCol)
				}
			}
			for k := range d.Series {
				if !visible(k) {
					continue
				}
				col := pal.ColorFor(k, d.Series[k].Name)
				if d.Area {
					topA := areaAlpha(visCount, pal.Dark)
					p.FillPathGradient(
						chart.Area(r, xs, nil, s.ys[k], curve),
						ui.LinearGradient{From: col.Alpha(topA), To: col.Alpha(0), Angle: 180},
					)
				}
				s.strokeSeries(p, r, xs, s.ys[k], col, pal.Plot, smooth, s.Hover < 0 && visCount <= 3)
			}
		})
		if i < 0 || i >= n {
			return
		}
		type val struct {
			k int
			v float64
		}
		var vals []val
		for k, se := range d.Series {
			if !visible(k) {
				continue
			}
			v := se.at(i)
			if math.IsNaN(v) {
				continue
			}
			col := pal.ColorFor(k, d.Series[k].Name)
			chart.Point(c, hoverX, s.ys[k][i], 16, 16).Radius(8).Background(col.Alpha(0.2)).PassThrough()
			chart.Point(c, hoverX, s.ys[k][i], 9, 9).Radius(4.5).Background(col).
				Border(2, pal.Plot).PassThrough()
			vals = append(vals, val{k, v})
		}
		slices.SortStableFunc(vals, func(a, b val) int {
			switch {
			case a.v > b.v:
				return -1
			case a.v < b.v:
				return 1
			}
			return 0
		})
		rows := make([]tipRow, 0, 2*len(vals))
		for _, v := range vals {
			rows = append(rows, tipRow{Color: pal.ColorFor(v.k, d.Series[v.k].Name), Name: d.Series[v.k].Name, Value: d.Kind.Full(v.v)})
			if showCmp && v.k < len(d.Compare) {
				if cv := d.Compare[v.k].at(i); !math.IsNaN(cv) {
					rows = append(rows, tipRow{Color: pal.ColorFor(v.k, d.Series[v.k].Name), Dashed: true, Name: cmpName, Value: d.Kind.Full(cv)})
				}
			}
		}
		px, py, over := area.PointerPosition()
		if !over {
			px, py = xs[i]*s.w, 0
		}
		showTip(c, area, wasHover, pal, s.w, s.h, px, py, d.X.Title(i), rows)
	}).Height(height).Gap(6).Label(d.Title).Description(lineSummary(d))
}

// areaAlpha picks the top opacity of a line's vertical gradient fill so
// single-series plots feel rich while multi-series plots stay clear.
func areaAlpha(visCount int, dark bool) float32 {
	switch {
	case visCount <= 1:
		if dark {
			return 0.24
		}
		return 0.18
	case visCount == 2:
		if dark {
			return 0.14
		}
		return 0.10
	default:
		if dark {
			return 0.08
		}
		return 0.05
	}
}

// strokeSeries draws one series: smooth monotone cubic curves for
// typical bucket counts (≤120), or MinMax downsampling for dense series
// so cost scales with width; NaN breaks the line and isolated points
// render as dots.
func (s *LineState) strokeSeries(p *ui.Painter, r ui.Rect, xs, ys []float32, col, plotBg ui.Color, smooth, endHalo bool) {
	var lastPt [2]float32
	hasLast := false
	if smooth {
		p.StrokePath(chart.Line(r, xs, ys, chart.CurveMonotone).Cap(ui.RoundCap).Join(ui.RoundJoin), 2, col)
		for i, x := range xs {
			if math.IsNaN(float64(ys[i])) {
				continue
			}
			pt := [2]float32{chart.X(r, x), chart.Y(r, ys[i])}
			prevMissing := i == 0 || math.IsNaN(float64(ys[i-1]))
			nextMissing := i == len(xs)-1 || math.IsNaN(float64(ys[i+1]))
			if prevMissing && nextMissing {
				p.Fill(ui.Rect{X: pt[0] - 3, Y: pt[1] - 3, W: 6, H: 6}, col, 3)
			}
			lastPt, hasLast = pt, true
		}
	} else {
		s.bx, s.by = chart.MinMax(s.bx, s.by, xs, ys, int(math.Ceil(float64(r.W*p.Scale()))))
		flush := func() {
			switch len(s.pts) {
			case 0:
			case 1:
				pt := s.pts[0]
				p.Fill(ui.Rect{X: pt[0] - 3, Y: pt[1] - 3, W: 6, H: 6}, col, 3)
			default:
				p.StrokePolyline(s.pts, 2, col)
			}
			s.pts = s.pts[:0]
		}
		s.pts = s.pts[:0]
		for i, x := range s.bx {
			if math.IsNaN(float64(s.by[i])) {
				flush()
				continue
			}
			pt := [2]float32{chart.X(r, x), chart.Y(r, s.by[i])}
			s.pts = append(s.pts, pt)
			lastPt, hasLast = pt, true
		}
		flush()
	}
	if hasLast {
		if endHalo {
			p.Fill(ui.Rect{X: lastPt[0] - 6, Y: lastPt[1] - 6, W: 12, H: 12}, col.Alpha(0.18), 6)
			p.Fill(ui.Rect{X: lastPt[0] - 4, Y: lastPt[1] - 4, W: 8, H: 8}, plotBg, 4)
			p.Fill(ui.Rect{X: lastPt[0] - 2.5, Y: lastPt[1] - 2.5, W: 5, H: 5}, col, 2.5)
		} else {
			p.Fill(ui.Rect{X: lastPt[0] - 2.5, Y: lastPt[1] - 2.5, W: 5, H: 5}, col, 2.5)
		}
	}
}

// lineSummary is what screen readers hear of the chart as a whole.
func lineSummary(d LineData) string {
	if d.X.Len() == 0 {
		return "没有数据"
	}
	out := d.X.Title(0) + " 到 " + d.X.Title(d.X.Len()-1)
	for _, se := range d.Series {
		out += "；" + se.Name + " 最高 " + d.Kind.Full(maxOf(0, se.Values))
	}
	return out
}
