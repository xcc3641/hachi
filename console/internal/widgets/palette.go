// Package widgets holds the console's chart and data parts. Pages build
// charts only through this package; it is the one place that touches
// mygo's ui/chart, which is still 0.x and may change.
package widgets

import (
	"math"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/style"
)

// Palette is the chart colors for one theme. Series colors follow the
// entity in a fixed order (never cycled, never reassigned when a series
// is hidden); text stays in the theme's text colors, never a series color.
type Palette struct {
	Series []ui.Color // 8 categorical colors
	// Seq is a one-hue ramp, from near the page (low) to strong (high),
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
	Dark           bool
}

// The categorical hues, in this order: hachi's orange, indigo, teal,
// violet, pink, sky, green, red. The brand leads, so a one-series chart
// is in the brand color and App / Web read orange / indigo; the rest are
// mid tones that sit with it, apart in hue and lightness (CVD-safe), the
// green (6) and the red (7) never neighbors. Dark steps are lighter.
var (
	seriesLight = []string{"#e8692e", "#4f6bed", "#12a594", "#8e5cf0", "#e0558b", "#2f9bd6", "#46a758", "#e5484d"}
	seriesDark  = []string{"#ee7639", "#7088f5", "#1fb8a6", "#a07cf8", "#ec6f9f", "#4cb1e6", "#57bb69", "#ef5f63"}

	// Brand-orange ramps, low to high. Steps (not a blend) so that no
	// cell falls where neither dark nor white text reaches 4.5:1
	// (palette_test).
	seqLight = []string{"#fdf3ed", "#fbe3d4", "#f8ccb2", "#f4b08a", "#f09262", "#ea7a42", "#c4511d", "#a3421a", "#7f3416"}
	seqDark  = []string{"#221a16", "#33221a", "#47291c", "#5e3220", "#7a3e24", "#9a4b29", "#f0915f", "#f5b28a", "#f9d2b8"}

	inkDark  = ui.Hex("#0d1726")
	inkLight = ui.Hex("#ffffff")
)

// MaxSeries is how many series a chart shows; the adapters fold the rest
// into 其他.
const MaxSeries = 8

// PaletteFor returns the palette of the theme the view builds with.
func PaletteFor(t *ui.Theme) Palette {
	p := Palette{
		Text:     t.Text,
		Muted:    t.TextMuted,
		Surface:  t.Surface,
		Plot:     t.Background,
		Border:   t.Border,
		Hairline: style.Hairline(t),
		Accent:   t.Accent,
		Up:       t.Success,
		Down:     t.Danger,
		Warning:  t.Warning,
		Error:    t.Danger,
		Dark:     t.Dark,
	}
	src, seq := seriesLight, seqLight
	p.Grid = t.Text.Alpha(0.06)
	p.Track = t.Text.Alpha(0.05)
	if t.Dark {
		src, seq = seriesDark, seqDark
		p.Grid = t.Text.Alpha(0.08)
		p.Track = t.Text.Alpha(0.07)
	}
	for _, h := range src {
		p.Series = append(p.Series, ui.Hex(h))
	}
	for _, h := range seq {
		bg := ui.Hex(h)
		p.Seq = append(p.Seq, bg)
		p.SeqText = append(p.SeqText, InkOn(bg))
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

// InkOn is the text color with the better contrast on bg: near-black or
// white.
func InkOn(bg ui.Color) ui.Color {
	if Contrast(bg, inkDark) >= Contrast(bg, inkLight) {
		return inkDark
	}
	return inkLight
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
