package widgets

import (
	"fmt"
	"math"

	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"

	"github.com/egoist/mygo/ui"
)

// Sizes of the retention grid.
const (
	retCell    = float32(52)
	retCellH   = float32(28)
	retGap     = float32(3)
	retLabel   = float32(76)
	retUsers   = float32(60)
	retMaxRows = 15 // more rows scroll under the fixed header
)

// RetentionGrid draws d as a heat map: a row per cohort (start and size),
// a column per period, each cell the share back, shaded by RetentionScale
// with text that keeps its contrast; cells of periods not come yet are
// left blank. Above the cohorts, fixed while they scroll, are the column
// names and the weighted average. A cell's tooltip has the people.
func RetentionGrid(c *ui.Context, d RetentionData) ui.Element {
	pal := PaletteFor(c.Theme())
	unit := "天"
	if d.Interval == api.IntervalWeek {
		unit = "周"
	}
	top := RetentionScale(d)
	return ui.Column(c).Gap(retGap).Children(func() {
		header(c, pal, nil, d.Title, nil)
		if len(d.Rows) == 0 || d.Periods == 0 {
			noData(c, pal, 120)
			return
		}
		ui.Row(c).Gap(retGap).Margin(4, 0, 2, 0).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "群组").FontSize(11).TextColor(pal.Muted).Width(retLabel).Shrink(0)
			ui.Text(c, "人数").FontSize(11).TextColor(pal.Muted).Width(retUsers).Shrink(0).TextAlign(ui.End).Margin(0, 8, 0, 0)
			for k := range d.Periods {
				ui.Text(c, fmt.Sprintf("第 %d %s", k, unit)).NoWrap().FontSize(11).TextColor(pal.Muted).Width(retCell).Shrink(0).TextAlign(ui.Center)
			}
		})
		var total int64
		for _, r := range d.Rows {
			total += r.Users
		}
		ui.Row(c).Gap(retGap).Margin(0, 0, 2, 0).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "加权平均").Bold().NoWrap().FontSize(12).TextColor(pal.Text).Width(retLabel).Shrink(0)
			ui.Text(c, FormatInt(float64(total))).NoWrap().FontSize(12).FontFeatures("tnum").TextColor(pal.Muted).Width(retUsers).Shrink(0).TextAlign(ui.End).Margin(0, 8, 0, 0)
			for k := range d.Periods {
				v := math.NaN()
				if k < len(d.Average) {
					v = d.Average[k]
				}
				retCellView(c.Key(k), pal, v, !math.IsNaN(v), top, fmt.Sprintf("加权平均 · 第 %d %s：%s", k, unit, Percent.Full(v)), true)
			}
		})
		ui.Box(c).FillWidth().Height(1).Margin(2, 0, 3, 0).Background(pal.Hairline)
		rows := func() {
			for i, r := range d.Rows {
				ui.Row(c.Key(i)).Gap(retGap).AlignItems(ui.Center).Children(func() {
					ui.Text(c, r.Label).SingleLine().FontSize(12).FontFeatures("tnum").TextColor(pal.Text).Width(retLabel).Shrink(0)
					ui.Text(c, FormatInt(float64(r.Users))).NoWrap().FontSize(12).FontFeatures("tnum").TextColor(pal.Muted).Width(retUsers).Shrink(0).TextAlign(ui.End).Margin(0, 8, 0, 0)
					for k := range d.Periods {
						v, due := r.Rate(k)
						tip := ""
						if due {
							tip = fmt.Sprintf("%s 起始的 %s 人 · 第 %d %s 回访 %s 人（%s）",
								r.Label, FormatInt(float64(r.Users)), k, unit, FormatInt(float64(r.Retained[k])), Percent.Full(v))
						}
						retCellView(c.Key(k), pal, v, due, top, tip, false)
					}
				})
			}
		}
		if len(d.Rows) > retMaxRows {
			ui.Scroll(c).MaxHeight(retMaxRows * (retCellH + retGap)).Children(func() {
				ui.Column(c).Gap(retGap).Children(rows)
			})
		} else {
			rows()
		}
	})
}

func retCellView(c *ui.Context, pal Palette, v float64, due bool, top float64, tip string, strong bool) {
	box := ui.Box(c).Size(retCell, retCellH).Radius(5).Center()
	if !due {
		return // not come yet: blank
	}
	f := 0.0
	if top > 0 && !math.IsNaN(v) {
		f = v / top
	}
	bg, fg := pal.SeqAt(f)
	box.Background(bg).Border(1.5, ui.Transparent).Tooltip(tip).Label(tip).Transition(style.TransitionHover())
	if box.Hovered() {
		box.Border(1.5, pal.Text)
	}
	box.Children(func() {
		t := ui.Text(c, RetentionPercent(v)).NoWrap().FontSize(11).FontFeatures("tnum").TextColor(fg)
		if strong {
			t.Bold()
		}
	})
}

// RetentionPercent writes a cell: 42%, 4.5%, 0%, — for none.
func RetentionPercent(v float64) string {
	switch {
	case math.IsNaN(v):
		return "—"
	case v > 0 && v < 0.1:
		return FormatPercent(v, 1)
	default:
		return FormatPercent(v, 0)
	}
}

// RetentionScale is the share that takes the darkest shade: the highest
// of periods 1 and later (period 0 is near 100% when the start and the
// return event are the same, and would wash the rest out), at least 5%.
// Period 0 above it is drawn darkest.
func RetentionScale(d RetentionData) float64 {
	hi := 0.0
	from := 1
	if d.Periods <= 1 {
		from = 0
	}
	for _, r := range d.Rows {
		for k := from; k < len(r.Retained); k++ {
			if v, _ := r.Rate(k); v > hi {
				hi = v
			}
		}
	}
	return math.Max(hi, 0.05)
}
