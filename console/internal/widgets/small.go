package widgets

import (
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"
)

// Sparkline is a small line of values, w×h DIPs, with no axes: the trend
// of a stat card. It spans its lowest to its highest value, so the shape
// shows (a flat series sits in the middle); NaN breaks it. A zero color
// is the first series color.
func Sparkline(c *ui.Context, values []float64, color ui.Color, w, h float32) ui.Element {
	pal := PaletteFor(c.Theme())
	if color.A == 0 {
		color = pal.Color(0)
	}
	n := len(values)
	lo, hi := sparkRange(values)
	box := ui.Box(c).Size(w, h)
	if n == 0 {
		return box
	}
	xs := make([]float32, n)
	ys := make([]float32, n)
	for i, v := range values {
		xs[i] = PointX(i, n)
		switch {
		case math.IsNaN(v):
			ys[i] = float32(math.NaN())
		case hi > lo:
			ys[i] = float32((v - lo) / (hi - lo))
		default:
			ys[i] = 0.5
		}
	}
	return box.Draw(func(p *ui.Painter, r ui.Rect) {
		r = ui.Rect{X: r.X + 1, Y: r.Y + 2, W: r.W - 2, H: r.H - 4} // room for the stroke
		if n == 1 {
			p.Fill(ui.Rect{X: chart.X(r, 0.5) - 2, Y: chart.Y(r, ys[0]) - 2, W: 4, H: 4}, color, 2)
			return
		}
		p.FillPath(chart.Area(r, xs, nil, ys, chart.CurveLinear), color.Alpha(0.10))
		p.StrokePath(chart.Line(r, xs, ys, chart.CurveLinear), 1.6, color)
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

// StatData is a stat card: a title, a value in big type, its change
// since Prev and its trend.
type StatData struct {
	Title string
	Value float64
	Kind  Kind
	// Prev is the value of the period before; NaN for none (no change
	// shown).
	Prev float64
	// LowerIsBetter makes a rise bad, as crashes: the change is colored
	// as Down. ▲ / ▼ always say the direction, so color is never alone.
	LowerIsBetter bool
	Spark         []float64
	Note          string // a muted line under the value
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

// StatCard draws d in a card of its own width: the title small and
// muted, the value large in tabular figures, the change as a soft pill
// beside the trend.
func StatCard(c *ui.Context, d StatData) ui.Element {
	pal := PaletteFor(c.Theme())
	return ui.Column(c).Gap(10).Padding(16, 20).Radius(12).MinWidth(164).Grow(1).
		Background(pal.Plot).Border(1, pal.Hairline).Children(func() {
		ui.Text(c, d.Title).SingleLine().FontSize(12).FontWeight(500).TextColor(pal.Muted)
		ui.Row(c).Gap(8).AlignItems(ui.Baseline).Children(func() {
			ui.Text(c, StatValue(d.Value, d.Kind)).NoWrap().FontSize(26).FontWeight(650).LetterSpacing(-0.4).FontFeatures("tnum").TextColor(pal.Text)
			if d.Note != "" {
				ui.Text(c, d.Note).SingleLine().FontSize(12).TextColor(pal.Muted).MinWidth(0)
			}
		})
		text, s := DeltaText(d.Value, d.Prev, d.Kind)
		ui.Row(c).Gap(8).AlignItems(ui.Center).MinHeight(24).Children(func() {
			if text != "" {
				col := pal.Muted
				good := s > 0
				if d.LowerIsBetter {
					good = s < 0
				}
				if s != 0 {
					col = pal.Down
					if good {
						col = pal.Up
					}
				}
				ui.Text(c, text).NoWrap().FontSize(11.5).FontWeight(600).FontFeatures("tnum").Padding(2, 6).Radius(6).
					TextColor(col).Background(col.Alpha(0.1))
			}
			ui.Spacer(c)
			if len(d.Spark) > 0 {
				Sparkline(c, d.Spark, ui.Color{}, 64, 24)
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
