// Package widgets holds the console's chart and data parts. Pages build
// charts only through this package; it is the one place that touches
// mygo's ui/chart, which is still 0.x and may change.
package widgets

import (
	"math"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/style"
)

// Palette is the chart colors derived from the theme and style tokens. Series
// colors follow the entity in a fixed order (never cycled, never reassigned
// when a series is hidden); text stays in the theme's text colors, never a
// series color.
type Palette struct {
	Series []ui.Color // 8 categorical colors
	// Seq is a one-hue Coral ramp, from near the page (low) to strong (high),
	// for magnitudes (retention cells). SeqText is the text on each step.
	Seq     []ui.Color
	SeqText []ui.Color
	Grid    ui.Color
	Text    ui.Color
	Muted   ui.Color
	Surface ui.Color // tooltips and cards
	Plot    ui.Color // the page behind the marks, for 2px gaps
	Border  ui.Color
	// Hairline is the border of cards, softer than Border.
	Hairline ui.Color
	Accent   ui.Color
	Track    ui.Color // the empty part of bars and meters, cells not due yet
	// Semantic colors. Up and Down are good and bad changes (a rise in
	// crashes is Down); they always come with ▲ / ▼, never alone.
	Up, Down       ui.Color
	Warning, Error ui.Color
}

// MaxSeries is how many series a chart shows; the adapters fold the rest
// into 其他.
const MaxSeries = 8

// PaletteFor returns the chart palette for the theme the view builds with.
func PaletteFor(t *ui.Theme) Palette {
	series := style.ChartSeries
	seq := style.RetentionRamp
	gridAlpha := float32(0.055)
	trackAlpha := float32(0.055)
	if t != nil && t.Dark {
		series = style.DarkChartSeries
		seq = style.DarkRetentionRamp
		gridAlpha = 0.08
		trackAlpha = 0.09
	}
	p := Palette{
		Series:   append([]ui.Color(nil), series...),
		Seq:      append([]ui.Color(nil), seq...),
		Text:     t.Text,
		Muted:    t.TextMuted,
		Surface:  t.Surface,
		Plot:     t.Background,
		Border:   t.Border,
		Hairline: style.Hairline(t),
		Accent:   t.Accent,
		Grid:     t.Text.Alpha(gridAlpha),
		Track:    t.Text.Alpha(trackAlpha),
		Up:       t.Success,
		Down:     t.Danger,
		Warning:  t.Warning,
		Error:    t.Danger,
	}
	p.SeqText = make([]ui.Color, len(p.Seq))
	for i, bg := range p.Seq {
		p.SeqText[i] = InkOn(bg)
	}
	return p
}

// Color returns the color of series i, in the fixed order.
func (p Palette) Color(i int) ui.Color {
	if i >= 0 && i < len(p.Series) {
		return p.Series[i]
	}
	return p.Muted // past 8: 其他
}

// ColorFor is the color of series k named name: 其他 (the folded rest)
// is muted, so it does not read as one more entity.
func (p Palette) ColorFor(k int, name string) ui.Color {
	if name == nameOther || isOther(name) {
		return p.Muted
	}
	return p.Color(k)
}

// SeriesColor returns the display color of series k: its explicit Color
// when set, otherwise ColorFor(k, se.Name).
func (p Palette) SeriesColor(k int, se Series) ui.Color {
	if se.Color.A > 0 {
		return se.Color
	}
	return p.ColorFor(k, se.Name)
}

// SeqAt returns the ramp step for f in [0,1] and the text color on it.
func (p Palette) SeqAt(f float64) (bg, fg ui.Color) {
	i := seqIndex(f, len(p.Seq))
	return p.Seq[i], p.SeqText[i]
}

func seqIndex(f float64, n int) int {
	if math.IsNaN(f) || f < 0 {
		f = 0
	}
	if f > 1 {
		f = 1
	}
	return int(math.Round(f * float64(n-1)))
}

// InkOn is the text color with the better contrast on bg: dark ink or white.
func InkOn(bg ui.Color) ui.Color {
	if Contrast(bg, style.InkDark) >= Contrast(bg, style.InkLight) {
		return style.InkDark
	}
	return style.InkLight
}

// Contrast is the WCAG 2 contrast ratio of two opaque colors (1–21).
func Contrast(a, b ui.Color) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func luminance(c ui.Color) float64 {
	lin := func(v uint8) float64 {
		x := float64(v) / 255
		if x <= 0.04045 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}
