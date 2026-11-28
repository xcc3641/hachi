package widgets

import (
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
)

// Sparkline is a small line of values, w×h DIPs (w <= 0 fills width),
// with no axes: the trend of a stat card. It spans its lowest to its
// highest value, so the shape shows (a flat series sits in the middle);
// NaN breaks it. A zero color is the first series color.
func Sparkline(c *ui.Context, values []float64, color ui.Color, w, h float32) ui.Element {
	pal := PaletteFor(c.Theme())
	if color.A == 0 {
		color = pal.Color(0)
	}
	n := len(values)
	lo, hi := sparkRange(values)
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
	return box.Draw(func(p *ui.Painter, r ui.Rect) {
		r = ui.Rect{X: r.X + 2, Y: r.Y + 3, W: r.W - 5, H: r.H - 6} // room for stroke + end dot
		if r.W <= 0 || r.H <= 0 {
			return
		}
		if n == 1 {
			if last == 0 {
				p.Fill(ui.Rect{X: chart.X(r, 0.5) - 2.5, Y: chart.Y(r, ys[0]) - 2.5, W: 5, H: 5}, color, 2.5)
			}
			return
		}
		p.FillPath(chart.Area(r, xs, nil, ys, chart.CurveLinear), color.Alpha(0.11))
		p.StrokePath(chart.Line(r, xs, ys, chart.CurveLinear), 1.7, color)
		if last >= 0 {
			px, py := chart.X(r, xs[last]), chart.Y(r, ys[last])
			p.Fill(ui.Rect{X: px - 2.25, Y: py - 2.25, W: 4.5, H: 4.5}, color, 2.25)
		}
	})
}

// sparkRange is the lowest and highest non-NaN value.
func sparkRange(values []float64) (lo, hi float64) {
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, v := range values {
		if !math.IsNaN(v) {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	return lo, hi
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

// StatCard draws d in a PostHog-inspired KPI card: header with title
// and semantic icon badge, big tabular hero figure, optional muted note,
// and a bottom row pairing the period-over-period pill with the mini
// trend sparkline (or threshold meter bar).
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

	return ui.Column(c).Gap(8).Padding(14, 16).Radius(12).MinWidth(172).Grow(1).Basis(0).
		Background(pal.Plot).Border(1, pal.Hairline).Label(d.Title + " " + valText).Children(func() {
		// Header row: metric title + semantic icon badge.
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, d.Title).SingleLine().FontSize(12).FontWeight(500).TextColor(pal.Muted).Grow(1).MinWidth(0)
			if d.Icon != nil {
				ui.Box(c).Size(24, 24).Radius(6).Background(accent.Alpha(0.11)).Center().Shrink(0).Children(func() {
					ui.Icon(c, d.Icon).Size(14, 14).TextColor(accent)
				})
			}
		})
		// Hero number (never cramped by inline notes).
		ui.Text(c, valText).NoWrap().FontSize(26).FontWeight(700).LetterSpacing(-0.5).FontFeatures("tnum").TextColor(pal.Text)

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
			ui.Column(c).Gap(6).Children(func() {
				ui.Box(c).FillWidth().Height(5).Radius(2.5).Background(pal.Track).Role(ui.RoleMeter).Label(d.Title).Children(func() {
					ui.Box(c).WidthPercent(float32(v * 100)).FillHeight().Radius(2.5).Background(mcol)
				})
				if d.Note != "" {
					ui.Text(c, d.Note).SingleLine().FontSize(11).FontFeatures("tnum").TextColor(pal.Muted)
				}
			})
			return
		}

		// Comparison pill + sparkline row.
		ui.Row(c).Gap(8).AlignItems(ui.Center).MinHeight(26).Children(func() {
			ui.Column(c).Gap(3).Grow(1).MinWidth(0).Children(func() {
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
					ui.Row(c).Children(func() {
						ui.Text(c, deltaText).NoWrap().FontSize(11).FontWeight(600).FontFeatures("tnum").
							Padding(2, 6).Radius(6).TextColor(col).Background(col.Alpha(0.11)).Tooltip(deltaTip)
					})
				} else if d.EmptyDelta != "" {
					ui.Text(c, d.EmptyDelta).SingleLine().FontSize(11).TextColor(pal.Muted)
				}
				if d.Note != "" {
					ui.Text(c, d.Note).SingleLine().FontSize(11).FontFeatures("tnum").TextColor(pal.Muted)
				}
			})
			if len(d.Spark) > 0 {
				Sparkline(c, d.Spark, accent, 68, 26)
			}
		})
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
			ui.Box(c).WidthPercent(float32(v * 100)).FillHeight().Radius(3).Background(col)
		})
		if d.Detail != "" {
			ui.Text(c, d.Detail).SingleLine().FontSize(11).TextColor(pal.Muted)
		}
	})
}
