package widgets

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/style"
)

// FunnelBars draws d's steps (2–8) as rows: the step's name, a bar as
// long as its share of step 1 with the drop from the step before shown
// faded behind it, then people, the overall and step-to-step conversion
// and how many dropped. A step after one of 0 people shows — for its
// ratios. Names too long are cut; the row's tooltip has all of it.
// d.Groups (breakdowns) are not drawn in v1.
func FunnelBars(c *ui.Context, d FunnelData) ui.Element {
	pal := PaletteFor(c.Theme())
	return ui.Column(c).Gap(6).Children(func() {
		header(c, pal, nil, d.Title, nil)
		if len(d.Steps) == 0 || d.Steps[0].Users <= 0 {
			noData(c, pal, 120)
			return
		}
		stats := FunnelStats(d.Steps)
		col := func(text string, w float32) ui.Element {
			return ui.Text(c, text).NoWrap().Width(w).Shrink(0).TextAlign(ui.End).FontSize(11).TextColor(pal.Muted)
		}
		ui.Row(c).Gap(12).Padding(0, 6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "步骤").FontSize(11).TextColor(pal.Muted).Width(funnelName).Shrink(0)
			ui.Spacer(c)
			col("人数", 72)
			col("总转化", 56)
			col("上一步", 56)
			col("流失", 64)
		})
		bar := pal.Color(0)
		for i, st := range d.Steps {
			s := stats[i]
			prevShare := 1.0
			if i > 0 {
				prevShare = stats[i-1].FromFirst
			}
			row := ui.Row(c.Key(i)).Gap(12).Height(34).Padding(0, 6).Radius(8).AlignItems(ui.Center).
				Transition(style.TransitionHover())
			if row.Hovered() {
				row.Background(pal.Text.Alpha(0.04))
			}
			row.Tooltip(funnelTip(i, st, s)).Label(fmt.Sprintf("第 %d 步 %s", i+1, st.Name)).Children(func() {
				ui.Text(c, fmt.Sprintf("%d. %s", i+1, st.Name)).SingleLine().Width(funnelName).Shrink(0).FontSize(12.5).TextColor(pal.Text)
				ui.Box(c).Grow(1).MinWidth(40).Height(22).Radius(6).Background(pal.Track).Children(func() {
					// The drop from the step before, faded, under the bar.
					drop := ui.Box(c.Key("drop")).FillHeight().Radius(6).Background(bar.Alpha(0.14))
					if pct := animPct(c, drop, float32(clamp01(prevShare)*100)); pct > 0 {
						drop.WidthPercent(pct)
					} else {
						drop.Width(0)
					}
					drop.Children(func() {
						fill := ui.Box(c.Key("fill")).FillHeight().Radius(6).Gradient(bar.Alpha(0.84), bar, 90)
						if pct := animPct(c, fill, float32(safeDiv(clamp01(s.FromFirst), clamp01(prevShare))*100)); pct > 0 {
							fill.WidthPercent(pct)
						} else {
							fill.Width(0)
						}
					})
				})
				ui.Text(c, FormatInt(float64(s.Users))).NoWrap().Width(72).Shrink(0).TextAlign(ui.End).FontSize(12).FontWeight(550).FontFeatures("tnum").TextColor(pal.Text)
				ui.Text(c, Percent.Full(s.FromFirst)).NoWrap().Width(56).Shrink(0).TextAlign(ui.End).FontSize(12).FontWeight(550).FontFeatures("tnum").TextColor(pal.Text)
				prev, drop := "", ""
				switch {
				case i > 0 && d.Steps[i-1].Users > 0:
					prev, drop = Percent.Full(s.FromPrev), "−"+FormatInt(float64(s.Dropped))
				case i > 0:
					prev, drop = "—", "—"
				}
				ui.Text(c, prev).NoWrap().Width(56).Shrink(0).TextAlign(ui.End).FontSize(12).FontFeatures("tnum").TextColor(pal.Muted)
				ui.Text(c, drop).NoWrap().Width(64).Shrink(0).TextAlign(ui.End).FontSize(12).FontFeatures("tnum").TextColor(pal.Muted)
			})
		}
	})
}

// funnelName is the width of the step names.
const funnelName = 170

func funnelTip(i int, st FunnelStep, s StepStat) string {
	out := fmt.Sprintf("第 %d 步 %s：%s 人，占第 1 步 %s", i+1, st.Name, FormatInt(float64(s.Users)), Percent.Full(s.FromFirst))
	if i > 0 {
		out += fmt.Sprintf("；上一步转化 %s，流失 %s 人", Percent.Full(s.FromPrev), FormatInt(float64(s.Dropped)))
	}
	if st.MedianMsFromPrev > 0 {
		out += "；中位用时 " + FormatDuration(time.Duration(st.MedianMsFromPrev)*time.Millisecond)
	}
	return out
}

// FormatDuration writes a span briefly: 41 秒, 5.2 分钟, 3.1 小时, 2.4 天.
func FormatDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d 秒", int(d.Seconds()+0.5))
	case d < time.Hour:
		return trimZeros(fmt.Sprintf("%.1f", d.Minutes())) + " 分钟"
	case d < 48*time.Hour:
		return trimZeros(fmt.Sprintf("%.1f", d.Hours())) + " 小时"
	default:
		return trimZeros(fmt.Sprintf("%.1f", d.Hours()/24)) + " 天"
	}
}

func clamp01(v float64) float64 {
	if !(v > 0) {
		return 0
	}
	return min(v, 1)
}

func safeDiv(a, b float64) float64 {
	if b <= 0 {
		return 0
	}
	return a / b
}
