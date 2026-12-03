package issue

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// StackState keeps which runs of system frames are open, by chain and
// first frame ("0:4").
type StackState struct {
	Open map[string]bool
}

// StackView is the exception chain: each exception's header and frames,
// in-app frames marked, runs of system frames folded (click to open),
// file:line on the right, frames without symbols with their address and
// 缺符号. All of it is selectable: drag over it and ⌘C. It is built in
// the page's scroll view, not a List (a List selects only rows built).
// inAppOnly lists the frames as they are, without folding.
func StackView(c *ui.Context, s *StackState, chains []Chain, inAppOnly bool) ui.Element {
	if s.Open == nil {
		s.Open = map[string]bool{}
	}
	pal := widgets.PaletteFor(c.Theme())
	t := c.Theme()
	return ui.Column(c).Selectable().Gap(2).Padding(8).Radius(8).Border(1, t.Border).Children(func() {
		for ci, ch := range chains {
			if ci > 0 {
				ui.Box(c).FillWidth().Height(1).Margin(4, 8).Background(style.Hairline(t)).Unselectable()
			}
			ui.Text(c.Key(fmt.Sprint("h", ci)), ch.Header).FontWeight(600).FontSize(14).TextColor(t.Text).Padding(6, 8, 6, 8)
			ui.Box(c).FillWidth().Height(1).Margin(0, 8, 4, 8).Background(style.Hairline(t)).Unselectable()
			if len(ch.Frames) == 0 {
				ui.Text(c.Key(fmt.Sprint("n", ci)), "（没有帧）").FontSize(12).TextColor(t.TextMuted).Padding(2, 8)
				continue
			}
			for _, g := range GroupFrames(ch.Frames) {
				if g.InApp || inAppOnly || g.Len() == 1 {
					for i := g.Start; i < g.End; i++ {
						frameRow(c, pal, ci, i, ch.Frames[i])
					}
					continue
				}
				key := fmt.Sprintf("%d:%d", ci, g.Start)
				open := s.Open[key]
				arrow := "▸"
				if open {
					arrow = "▾"
				}
				hdr := ui.Row(c.Key("g"+key)).Gap(8).MinHeight(28).Padding(5, 8).Radius(style.RadiusChip).AlignItems(ui.Center).Unselectable().Cursor(ui.CursorPointer).
					Transition(style.TransitionHover())
				if hdr.Hovered() {
					hdr.Background(pal.Text.Alpha(0.05))
				}
				hdr.Children(func() {
					ui.Text(c, fmt.Sprintf("%s %d 个系统帧", arrow, g.Len())).NoWrap().FontSize(12).TextColor(pal.Muted)
					ui.Text(c, SystemLibs(ch.Frames[g.Start:g.End])).NoWrap().FontSize(12).TextColor(pal.Muted).MaxLines(1).Grow(1).Shrink(1)
				})
				hdr.Label(fmt.Sprintf("%d 个系统帧", g.Len()))
				if hdr.Clicked() {
					s.Open[key] = !open
				}
				if open {
					ui.Column(c.Key("gf"+key)).Gap(1).Transition(style.TransitionCollapse()).Children(func() {
						for i := g.Start; i < g.End; i++ {
							frameRow(c, pal, ci, i, ch.Frames[i])
						}
					})
				}
			}
		}
	})
}

func frameRow(c *ui.Context, pal widgets.Palette, chain, i int, f api.Frame) {
	t := c.Theme()
	mono := "monospace"
	row := ui.Row(c.Key(fmt.Sprintf("f%d:%d", chain, i))).Gap(10).Padding(5, 8).Radius(6).AlignItems(ui.Center)
	if chain == 0 && i == 0 && f.InApp {
		row.Background(t.Surface)
	}
	fn := pal.Muted
	if f.InApp {
		fn = pal.Text
	}
	row.Children(func() {
		ui.Text(c, fmt.Sprintf("#%-2d", i)).NoWrap().Font(mono).FontSize(11.5).TextColor(pal.Muted).Width(32).Shrink(0)
		name := ui.Text(c, FrameName(f)).Font(mono).FontSize(12.5).TextColor(fn).Grow(1).Shrink(1).MinWidth(0).MaxLines(1)
		if f.InApp {
			name.Bold()
		}
		if FrameMissing(f) {
			label := "缺符号"
			if f.Symbolication == api.SymFailed {
				label = "还原失败"
			}
			ui.Box(c).Padding(1, 6).Radius(style.RadiusChip).Background(style.WarningSubtleOf(t)).Unselectable().Children(func() {
				ui.Text(c, label).NoWrap().FontSize(10).Bold().TextColor(t.Warning)
			})
		}
		where := FrameWhere(f)
		if FrameMissing(f) && f.Function != "" && f.InstructionAddr != "" && where != f.InstructionAddr {
			where = joinNonEmpty(where, f.InstructionAddr)
		}
		ui.Text(c, where).NoWrap().Font(mono).FontSize(11.5).TextColor(pal.Muted).TextAlign(ui.End).MaxWidth(300).MaxLines(1).Tooltip(where)
	})
}
