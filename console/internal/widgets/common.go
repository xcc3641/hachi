package widgets

import (
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"github.com/xcc3641/hachi/console/internal/style"
)

// LegendItem is one entry of a legend.
type LegendItem struct {
	Name   string
	Color  ui.Color
	Hidden bool // drawn faded, as a series switched off
	Dashed bool // a comparison line
}

// Legend is a row of swatches and names. With clickable set, each entry
// is a button and Legend returns the index clicked this frame (else -1).
func Legend(c *ui.Context, items []LegendItem, clickable bool) int {
	pal := PaletteFor(c.Theme())
	clicked := -1
	ui.Row(c).Gap(4).Wrap().Children(func() {
		for i, it := range items {
			row := ui.Row(c.Key(i)).Gap(5).Padding(2, 4).Radius(6).AlignItems(ui.Center).
				Transition(style.TransitionHover())
			if clickable {
				row.MinHeight(28).Padding(4, 8).Gap(6).
					Role(ui.RoleButton).Cursor(ui.CursorPointer).Label(it.Name).
					Description("显示或隐藏这条序列").Focusable()
				if row.Pressed() {
					row.Background(pal.Text.Alpha(0.10))
				} else if row.Hovered() {
					row.Background(pal.Text.Alpha(0.06))
				}
				if row.Clicked() {
					clicked = i
				}
			}
			op := float32(1)
			if it.Hidden {
				op = 0.4
			}
			row.Opacity(row.AnimateTo("vis", op, style.AnimMicroFade()))
			row.Children(func() {
				sw := ui.Box(c).Size(12, 10)
				if it.Dashed {
					sw.Draw(func(p *ui.Painter, r ui.Rect) {
						y := r.Y + r.H/2
						p.StrokePath((&ui.Path{}).MoveTo(r.X, y).LineTo(r.X+r.W, y).Cap(ui.ButtCap).Dash(0, 3, 2), 1.5, it.Color)
					})
				} else if it.Hidden {
					sw.Size(8, 8).Radius(4).Border(1.5, it.Color)
				} else {
					sw.Size(8, 8).Radius(4).Background(it.Color)
				}
				ui.Text(c, it.Name).SingleLine().MaxWidth(180).FontSize(11.5).TextColor(pal.Muted)
			})
		}
	})
	return clicked
}

// axisLabel is the tick label of every chart.
func axisLabel(c *ui.Context, pal Palette) func(side chart.Side, t chart.Tick) {
	return func(side chart.Side, t chart.Tick) {
		ui.Text(c, t.Label).NoWrap().FontSize(tickFont).FontFeatures("tnum").TextColor(pal.Muted)
	}
}

// yTicks are the left axis's ticks.
func yTicks(y YScale, k Kind) []chart.Tick {
	out := make([]chart.Tick, len(y.Ticks))
	for i, v := range y.Ticks {
		out[i] = chart.Tick{At: y.At(v), Value: v, Label: k.Axis(v, y.Step)}
	}
	return out
}

// xTicks places the axis's labels at the bucket positions at.
func xTicks(ticks []XTick, at func(i int) float32) []chart.Tick {
	out := make([]chart.Tick, len(ticks))
	for i, t := range ticks {
		out[i] = chart.Tick{At: at(t.Index), Label: t.Label}
	}
	return out
}

// tipRow is one line of a chart's tooltip: swatch, name, value.
type tipRow struct {
	Color  ui.Color // zero: no swatch (a total)
	Name   string
	Value  string
	Strong bool
	Dashed bool
}

// tipSize estimates a tooltip's size, so it can be placed before it is
// laid out; tooltipCard is built at that width.
func tipSize(title string, rows []tipRow) (w, h float32) {
	w = labelWidth(title, 12) + 4
	for _, r := range rows {
		w = max(w, 8+6+labelWidth(r.Name, 12)+16+labelWidth(r.Value, 12))
	}
	w = min(max(w+20, 140), 300)
	h = 16 + 18 + float32(len(rows))*20
	return w, h
}

// tooltipCard builds a tooltip card of width w: a title and rows.
func tooltipCard(c *ui.Context, pal Palette, w float32, title string, rows []tipRow) {
	ui.Column(c.Key("chart-tip")).Gap(5).Padding(9, 11).Radius(10).Width(w).
		Background(pal.Plot).Border(1, pal.Border).
		Shadow(0, 10, 28, -4, style.ShadowTooltip).
		Transition(style.TransitionTooltip()).
		PassThrough().Children(func() {
		ui.Text(c, title).SingleLine().FontSize(11.5).FontWeight(600).TextColor(pal.Text)
		for i, r := range rows {
			if r.Strong && i > 0 {
				ui.Box(c).FillWidth().Height(1).Margin(1, 0, 1, 0).Background(pal.Hairline)
			}
			ui.Row(c).Gap(6).Height(16).AlignItems(ui.Center).Children(func() {
				if r.Dashed {
					ui.Box(c).Size(8, 8).Radius(4).Border(1.5, r.Color)
				} else if r.Color.A > 0 {
					ui.Box(c).Size(8, 8).Radius(4).Background(r.Color)
				}
				name := ui.Text(c, r.Name).SingleLine().FontSize(12).TextColor(pal.Muted).Grow(1).Shrink(1)
				val := ui.Text(c, r.Value).NoWrap().FontSize(12).FontFeatures("tnum").TextColor(pal.Text).Margin(0, 0, 0, 12)
				if r.Strong {
					name.TextColor(pal.Text).Bold()
					val.Bold()
				}
			})
		}
	})
}

// showTip anchors a tooltip in a plot of size (w, h), next to the
// pointer at (px, py), kept inside the plot. Moving between buckets glides
// smoothly; entering hover snaps directly to the pointer.
func showTip(c *ui.Context, area ui.Element, wasHover bool, pal Palette, w, h, px, py float32, title string, rows []tipRow) {
	if w <= 0 || h <= 0 {
		return
	}
	tw, th := tipSize(title, rows)
	x, y := TipPos(px, py, w, h, tw, th)
	tx, ty := x/w, 1-y/h
	if !wasHover {
		tx = area.Jump("tip-x", tx)
		ty = area.Jump("tip-y", ty)
	} else {
		tx = area.AnimateTo("tip-x", tx, style.AnimMicro())
		ty = area.AnimateTo("tip-y", ty, style.AnimMicro())
	}
	chart.Anchor(c, tx, ty, ui.Start, ui.Start, func() {
		tooltipCard(c, pal, tw, title, rows)
	})
}

// animPct animates a bar/meter percentage width in [0, 100]: grows gently
// from 0 on first mount (unless ReduceMotion or DisableAnimations is active)
// and interpolates smoothly on subsequent updates.
func animPct(c *ui.Context, el ui.Element, target float32) float32 {
	seen := ui.Local(el, "pct-seen", func() bool { return false })
	if seen != nil && !*seen {
		*seen = true
		if !c.Instant() && !c.Preferences().ReduceMotion && target > 0 {
			el.Jump("pct", 0)
		}
	}
	return el.AnimateTo("pct", target, style.AnimChart())
}

// noData is the line in an empty plot.
func noData(c *ui.Context, pal Palette, h float32) {
	ui.Column(c).Height(h).Center().Radius(8).Border(1, pal.Grid).Children(func() {
		ui.Text(c, "这段时间没有数据").FontSize(12).TextColor(pal.Muted)
	})
}

// header is a chart's title row with an optional 16px muted leading
// icon and a legend on the right.
func header(c *ui.Context, pal Palette, ic *ui.SVG, title string, legend func()) {
	if title == "" && legend == nil && ic == nil {
		return
	}
	ui.Row(c).Gap(6).AlignItems(ui.Center).MinHeight(22).Children(func() {
		if ic != nil {
			ui.Icon(c, ic).Size(16, 16).TextColor(pal.Muted).Shrink(0)
		}
		if title != "" {
			ui.Text(c, title).FontWeight(600).FontSize(13).TextColor(pal.Text).NoWrap()
		}
		ui.Spacer(c)
		if legend != nil {
			legend()
		}
	})
}

// maxOf is the largest non-NaN value of vs (0 with none).
func maxOf(hi float64, vs []float64) float64 {
	for _, v := range vs {
		if !math.IsNaN(v) && v > hi {
			hi = v
		}
	}
	return hi
}
