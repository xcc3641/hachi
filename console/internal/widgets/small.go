package widgets

import (
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"github.com/xcc3641/hachi/console/internal/style"
)

// Sparkline is a small line of values, w×h DIPs (w <= 0 fills width),
// with a dashed mean reference line so direction and level above/below
// average read at a glance; NaN breaks it. A zero color uses the first
// series color.
func Sparkline(c *ui.Context, values []float64, color ui.Color, w, h float32) ui.Element {
	pal := PaletteFor(c.Theme())
	if color.A == 0 {
		color = pal.Color(0)
	}
	n := len(values)
	lo, hi, mean, count := sparkStats(values)
	box := ui.Box(c).Height(h)
	if w > 0 {
		box.Width(w)
	} else {
		box.FillWidth()
	}
	if n == 0 {
		return box
	}
	xs := make([]float32, n)
	ys := make([]float32, n)
	last := -1
	for i, v := range values {
		xs[i] = PointX(i, n)
		switch {
		case math.IsNaN(v):
			ys[i] = float32(math.NaN())
		case hi > lo:
			ys[i] = float32((v - lo) / (hi - lo))
			last = i
		default:
			ys[i] = 0.5
			last = i
		}
	}
	hasMean := count >= 2 && hi > lo
	meanFrac := float32(0.5)
	if hasMean {
		meanFrac = float32((mean - lo) / (hi - lo))
	}
	if morph := ui.Local(box, "spark-morph", func() seriesMorph { return seriesMorph{} }); morph != nil {
		instant := c.Instant() || c.Preferences().ReduceMotion
		if morph.update(c.Now(), map[string][]float32{"v": ys}, style.DurationChart, instant) {
			c.AnimationFrame()
		}
		if mv := morph.values("v"); len(mv) == n {
			ys = mv
		}
	}
	return box.Draw(func(p *ui.Painter, r ui.Rect) {
		r = ui.Rect{X: r.X + 3, Y: r.Y + 4, W: r.W - 7, H: r.H - 8} // room for stroke + halo end dot
		if r.W <= 0 || r.H <= 0 {
			return
		}
		if n == 1 {
			if last == 0 {
				px, py := chart.X(r, 0.5), chart.Y(r, ys[0])
				p.Fill(ui.Rect{X: px - 4, Y: py - 4, W: 8, H: 8}, color.Alpha(0.22), 4)
				p.Fill(ui.Rect{X: px - 2, Y: py - 2, W: 4, H: 4}, color, 2)
			}
			return
		}
		curve := chart.CurveMonotone
		if n > 90 {
			curve = chart.CurveLinear
		}
		if hasMean {
			my := chart.Y(r, meanFrac)
			p.StrokePath((&ui.Path{}).MoveTo(r.X, my).LineTo(r.X+r.W, my).Cap(ui.ButtCap).Dash(0, 2.5, 2.5), 1, pal.Muted.Alpha(0.22))
		}
		const topA float32 = 0.09
		p.FillPathGradient(
			chart.Area(r, xs, nil, ys, curve),
			ui.LinearGradient{From: color.Alpha(topA), To: color.Alpha(0), Angle: 180},
		)
		p.StrokePath(chart.Line(r, xs, ys, curve).Cap(ui.RoundCap).Join(ui.RoundJoin), 1.75, color)
		if last >= 0 {
			px, py := chart.X(r, xs[last]), chart.Y(r, ys[last])
			p.Fill(ui.Rect{X: px - 4.5, Y: py - 4.5, W: 9, H: 9}, color.Alpha(0.2), 4.5)
			p.Fill(ui.Rect{X: px - 2.25, Y: py - 2.25, W: 4.5, H: 4.5}, color, 2.25)
		}
	})
}

// sparkStats returns the lowest, highest, mean, and count of non-NaN values.
func sparkStats(values []float64) (lo, hi, mean float64, count int) {
	lo, hi = math.Inf(1), math.Inf(-1)
	var sum float64
	for _, v := range values {
		if !math.IsNaN(v) {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
			sum += v
			count++
		}
	}
	if count > 0 {
		mean = sum / float64(count)
	}
	return lo, hi, mean, count
}

// StatValue writes a stat card's number: in full up to 999,999, then
// compact with two decimals (1.28M), so it fits the card.
func StatValue(v float64, k Kind) string {
	if k == Count && math.Abs(v) >= 1e6 {
		return trimZeros(ftoa(v/1e6, 2)) + "M"
	}
	return k.Full(v)
}

// StatData is a KPI stat card: a title, an optional semantic icon, a
// value in big tabular type, its period-over-period change, and a mini
// trend sparkline (or threshold meter bar).
type StatData struct {
	Title string
	Icon  *ui.SVG  // optional semantic icon shown in a soft badge
	Color ui.Color // optional accent for the icon badge & sparkline
	Value float64
	Kind  Kind
	// ValueText, when non-empty, replaces StatValue(Value, Kind) (e.g.
	// formatted durations like "2m 22s").
	ValueText string
	// Prev is the value of the period before; NaN for none (no change
	// shown). Ignored when HasDelta is true.
	Prev float64
	// HasDelta supplies a pre-formatted delta text and sign (-1/0/1).
	HasDelta  bool
	DeltaText string
	DeltaSign int
	DeltaTip  string // tooltip on the delta badge; defaults to "对比上一周期"
	// EmptyDelta, when set, is shown muted when no period comparison is
	// available.
	EmptyDelta string
	// LowerIsBetter makes a rise bad, as crashes or bounce rate: the
	// change is colored as Down. ▲ / ▼ always say the direction, so
	// color is never alone.
	LowerIsBetter bool
	Spark         []float64
	Note          string // a muted subline under the value
	// Meter, when set, draws a thin progress bar (0..1) in MeterColor
	// in place of the sparkline row (e.g. crash-free user rate).
	Meter      *float64
	MeterColor ui.Color
	// OnClick, when set, makes the card clickable for direct drill-down.
	OnClick func()
	Tooltip string
}

// Delta is the relative change from prev to cur, and whether there is
// one: none when prev is 0, NaN or negative.
func Delta(cur, prev float64) (float64, bool) {
	if math.IsNaN(cur) || math.IsNaN(prev) || prev <= 0 {
		return 0, false
	}
	return (cur - prev) / prev, true
}

// DeltaText writes a change: "▲ 12.3%", "▼ 4.0%", "— 0%". Changes of
// percentages are in points: "▲ 0.4 个百分点".
func DeltaText(cur, prev float64, k Kind) (string, int) {
	if k == Percent {
		if math.IsNaN(cur) || math.IsNaN(prev) {
			return "", 0
		}
		pts := (cur - prev) * 100
		return arrow(pts) + trimZeros(ftoa(math.Abs(pts), 1)) + " 个百分点", sign(pts)
	}
	d, ok := Delta(cur, prev)
	if !ok {
		return "", 0
	}
	return arrow(d) + FormatPercent(math.Abs(d), 1), sign(d)
}

func arrow(v float64) string {
	switch sign(v) {
	case 1:
		return "▲ "
	case -1:
		return "▼ "
	}
	return "— "
}

// sign treats changes under 0.05% as none.
func sign(v float64) int {
	switch {
	case v > 0.0005:
		return 1
	case v < -0.0005:
		return -1
	}
	return 0
}

// StatCard draws d as a restrained KPI card: metric title paired with
// inline period delta on the top row, large tabular hero figure (with
// optional quiet sub-note), and a full-width sparkline with mean line
// (or thin threshold meter bar).
func StatCard(c *ui.Context, d StatData) ui.Element {
	pal := PaletteFor(c.Theme())
	accent := d.Color
	if accent.A == 0 {
		accent = pal.Color(0)
	}
	valText := d.ValueText
	if valText == "" {
		valText = StatValue(d.Value, d.Kind)
	}
	deltaText, deltaSign := d.DeltaText, d.DeltaSign
	if !d.HasDelta {
		deltaText, deltaSign = DeltaText(d.Value, d.Prev, d.Kind)
	}
	deltaTip := d.DeltaTip
	if deltaTip == "" {
		deltaTip = "对比上一周期"
	}

	t := c.Theme()
	card := ui.Column(c).Gap(6).Padding(14, 16).Radius(style.RadiusCard).MinWidth(176).Grow(1).Basis(0).
		Background(pal.Plot).Border(1, pal.Hairline).Shadow(0, 1, 3, 0, style.CardShadow(t)).
		Transition(style.TransitionHover()).Label(d.Title + " " + valText)
	if d.Tooltip != "" {
		card.Tooltip(d.Tooltip)
	}
	if d.OnClick != nil {
		card.Cursor(ui.CursorPointer).Role(ui.RoleButton).OnClick(d.OnClick)
		if card.Hovered() {
			card.Border(1, t.Border)
		}
	}
	return card.Children(func() {
		// Header row: muted 14px Phosphor icon + metric title on the left, clean semantic delta text on the right.
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if d.Icon != nil {
				ui.Icon(c, d.Icon).Size(14, 14).TextColor(pal.Muted).Shrink(0)
			}
			ui.Text(c, d.Title).SingleLine().FontSize(12).FontWeight(500).TextColor(pal.Muted).Grow(1).MinWidth(0)
			if deltaText != "" {
				col := pal.Muted
				good := deltaSign > 0
				if d.LowerIsBetter {
					good = deltaSign < 0
				}
				if deltaSign != 0 {
					col = pal.Down
					if good {
						col = pal.Up
					}
				}
				ui.Text(c, deltaText).NoWrap().FontSize(11.5).FontWeight(600).FontFeatures("tnum").
					TextColor(col).Tooltip(deltaTip).ContentTransition(ui.ContentTransition{}).Shrink(0)
			} else if d.EmptyDelta != "" {
				ui.Text(c, d.EmptyDelta).NoWrap().FontSize(11).FontFeatures("tnum").TextColor(pal.Muted).Shrink(0)
			}
		})
		// Hero number.
		ui.Text(c, valText).NoWrap().FontSize(28).FontWeight(700).LetterSpacing(-0.6).FontFeatures("tnum").
			TextColor(pal.Text).ContentTransition(ui.ContentTransition{Numeric: true})

		if d.Meter != nil {
			v := *d.Meter
			if math.IsNaN(v) {
				v = 0
			}
			v = math.Max(0, math.Min(1, v))
			mcol := d.MeterColor
			if mcol.A == 0 {
				mcol = accent
			}
			ui.Box(c).FillWidth().Height(4).Radius(2).Margin(4, 0, 0, 0).Background(pal.Track).Role(ui.RoleMeter).Label(d.Title).Children(func() {
				fill := ui.Box(c.Key("meter")).FillHeight().Radius(2)
				fill.Background(fill.AnimateColor("mcol", mcol, style.AnimMicro()))
				if pct := animPct(c, fill, float32(v*100)); pct > 0 {
					fill.WidthPercent(pct)
				} else {
					fill.Width(0)
				}
			})
		} else if len(d.Spark) > 0 {
			Sparkline(c, d.Spark, accent, 0, 28)
		}

		if d.Note != "" {
			ui.Text(c, d.Note).SingleLine().FontSize(11.5).FontFeatures("tnum").TextColor(pal.Muted)
		}
	})
}

// MeterData is a ratio shown as a bar, as crash-free users.
type MeterData struct {
	Label  string
	Value  float64 // 0..1; NaN draws an empty bar and —
	Detail string  // a muted line under it, as "1,520 人 · 17 人崩溃"
	// Warning and Critical are the levels below which the bar turns the
	// warning and danger color (both 0: no levels).
	Warning, Critical float64
}

// CrashFreeMeter is the meter of a crash-free rate: warning under
// 99.5%, danger under 99%.
func CrashFreeMeter(label string, rate float64, detail string) MeterData {
	return MeterData{Label: label, Value: rate, Detail: detail, Warning: 0.995, Critical: 0.99}
}

// Meter draws d: the label and the value in percent on one line, a
// thin bar under them, and the detail. The bar takes the warning and
// danger colors below the levels.
func Meter(c *ui.Context, d MeterData) ui.Element {
	pal := PaletteFor(c.Theme())
	v := d.Value
	if math.IsNaN(v) {
		v = 0
	}
	v = math.Max(0, math.Min(1, v))
	col := pal.Up
	switch {
	case d.Critical > 0 && v < d.Critical:
		col = pal.Error
	case d.Warning > 0 && v < d.Warning:
		col = pal.Warning
	}
	return ui.Column(c).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.End).Children(func() {
			ui.Text(c, d.Label).SingleLine().FontSize(12).TextColor(pal.Muted).Grow(1)
			ui.Text(c, Percent.Full(d.Value)).NoWrap().FontSize(15).FontWeight(650).FontFeatures("tnum").TextColor(pal.Text)
		})
		ui.Box(c).FillWidth().Height(6).Radius(3).Background(pal.Track).Label(d.Label).Role(ui.RoleMeter).Children(func() {
			fill := ui.Box(c.Key("meter")).FillHeight().Radius(3)
			fill.Background(fill.AnimateColor("mcol", col, style.AnimMicro()))
			if pct := animPct(c, fill, float32(v*100)); pct > 0 {
				fill.WidthPercent(pct)
			} else {
				fill.Width(0)
			}
		})
		if d.Detail != "" {
			ui.Text(c, d.Detail).SingleLine().FontSize(11).TextColor(pal.Muted)
		}
	})
}
