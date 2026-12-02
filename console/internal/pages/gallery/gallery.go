// Package gallery is the dev page of the console's parts (sidebar group
// 开发, shown with HACHI_CONSOLE_DEV=1): every chart widget in each of
// its states, on fixed fake data that goes through the same adapters as
// real responses, plus the spike's 100,000-row ui.Table and stack view.
// Widget screenshots are made from Samples
// (HACHI_WIDGET_SHOTS, gallery_test.go).
package gallery

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/console/internal/widgets"
)

// Page is registered in pages.go.
var Page = nav.Page{
	ID:    "gallery",
	Title: "组件样例",
	Icon:  kit.IconGallery,
	Group: nav.GroupDev,
	Build: func(pc nav.PageContext) nav.View {
		g := NewState()
		return func(c *ui.Context) { g.view(c, pc) }
	},
}

// Tabs of the page.
var Tabs = []string{"折线", "柱状", "漏斗 · 留存", "小零件", "10 万行表", "堆栈", "图标"}

// Sample is one widget in one state: a card of the page, and a
// screenshot. Hover, when set, is where the shot puts the pointer, as
// fractions of the plot named HoverLabel.
type Sample struct {
	ID         string
	Tab        int
	Width      int // of the shot; 0 is 960
	Height     int // of the shot
	Build      func(c *ui.Context, s *State)
	HoverLabel string
	HoverX     float32
	HoverY     float32
}

// Data is made once; the view only reads it.
var (
	dLine30         = line30()
	dDense1         = dense(1)
	dDense3         = dense(3)
	dEmpty          = lineEmpty()
	dZero           = lineZero()
	dSingle         = lineSingle()
	dGaps           = lineGaps()
	dHourly         = lineHourly()
	dMonthly        = lineMonthly()
	dMany           = lineMany()
	dBig, dTiny     = lineExtreme()
	dBar            = barSingle()
	dStack          = barStacked()
	dFew            = barFew()
	dMany90         = barMany()
	dCrash          = crashFree()
	dFunnel4        = funnel4()
	dFunnel8        = funnel8()
	dRet14          = retention(14, "day", 14)
	dRetWeek        = retention(8, "week", 8)
	dRetLong        = retentionLong()
	dStats          = stats()
	dEmptyFunnel    = widgets.FunnelData{Title: "漏斗 · 空"}
	dEmptyRetention = widgets.RetentionData{Title: "留存 · 空"}
	dEmptyBar       = widgets.BarData{Title: "柱状 · 空"}
	dEmptyRank      = widgets.RankData{Title: "排行 · 空"}
	plot            = func(title string) string { return title + " 绘图区" }
	line            = func(i int) func(c *ui.Context, s *State) {
		return func(c *ui.Context, s *State) { widgets.LineChart(c, &s.Lines[i], lineData[i]) }
	}
	bar = func(i int) func(c *ui.Context, s *State) {
		return func(c *ui.Context, s *State) { widgets.BarChart(c, &s.Bars[i], barData[i]) }
	}
)

var lineData = []widgets.LineData{dLine30, dDense1, dDense3, dEmpty, dZero, dSingle, dGaps, dHourly, dMonthly, dMany, dBig, dTiny}
var barData = []widgets.BarData{dBar, dStack, dFew, dMany90, dEmptyBar}

// Samples are the cards of the chart tabs, in order.
var Samples = []Sample{
	{ID: "line-3series-compare", Tab: 0, Height: 380, Build: line(0), HoverLabel: plot(dLine30.Title), HoverX: 0.55, HoverY: 0.35},
	{ID: "line-3series-hover-edge", Tab: -1, Height: 380, Build: line(0), HoverLabel: plot(dLine30.Title), HoverX: 0.98, HoverY: 0.95},
	{ID: "line-365-area", Tab: 0, Height: 320, Build: line(1)},
	{ID: "line-365x3", Tab: 0, Height: 320, Build: line(2), HoverLabel: plot(dDense3.Title), HoverX: 0.7, HoverY: 0.2},
	{ID: "line-empty", Tab: 0, Height: 300, Build: line(3)},
	{ID: "line-zero", Tab: 0, Height: 320, Build: line(4)},
	{ID: "line-single", Tab: 0, Height: 340, Build: line(5)},
	{ID: "line-gaps", Tab: 0, Height: 340, Build: line(6)},
	{ID: "line-hourly", Tab: 0, Height: 340, Build: line(7)},
	{ID: "line-monthly", Tab: 0, Height: 340, Build: line(8)},
	{ID: "line-many-series", Tab: 0, Height: 400, Build: line(9), HoverLabel: plot(dMany.Title), HoverX: 0.3, HoverY: 0.5},
	{ID: "line-extreme-big", Tab: 0, Height: 340, Build: line(10)},
	{ID: "line-extreme-tiny", Tab: 0, Height: 340, Build: line(11)},
	{ID: "bar-single", Tab: 1, Height: 320, Build: bar(0)},
	{ID: "bar-stacked", Tab: 1, Height: 340, Build: bar(1), HoverLabel: plot(dStack.Title), HoverX: 0.62, HoverY: 0.4},
	{ID: "bar-few", Tab: 1, Height: 300, Build: bar(2)},
	{ID: "bar-90", Tab: 1, Height: 300, Build: bar(3)},
	{ID: "bar-empty", Tab: 1, Height: 300, Build: bar(4)},
	{ID: "rank-crashes", Tab: 1, Height: 260, Build: func(c *ui.Context, s *State) { widgets.RankBars(c, dCrash.Ranking()) }},
	{ID: "rank-empty", Tab: 1, Height: 160, Build: func(c *ui.Context, s *State) { widgets.RankBars(c, dEmptyRank) }},
	{ID: "funnel-4", Tab: 2, Height: 260, Build: func(c *ui.Context, s *State) { widgets.FunnelBars(c, dFunnel4) }},
	{ID: "funnel-8-long-zero", Tab: 2, Height: 380, Build: func(c *ui.Context, s *State) { widgets.FunnelBars(c, dFunnel8) }},
	{ID: "funnel-empty", Tab: 2, Height: 200, Build: func(c *ui.Context, s *State) { widgets.FunnelBars(c, dEmptyFunnel) }},
	{ID: "retention-14x14", Tab: 2, Width: 1060, Height: 640, Build: func(c *ui.Context, s *State) { widgets.RetentionGrid(c, dRet14) }},
	{ID: "retention-weekly", Tab: 2, Height: 380, Build: func(c *ui.Context, s *State) { widgets.RetentionGrid(c, dRetWeek) }},
	{ID: "retention-scroll", Tab: 2, Height: 460, Build: func(c *ui.Context, s *State) { widgets.RetentionGrid(c, dRetLong) }},
	{ID: "retention-empty", Tab: 2, Height: 200, Build: func(c *ui.Context, s *State) { widgets.RetentionGrid(c, dEmptyRetention) }},
	{ID: "statcards", Tab: 3, Width: 1060, Height: 176, Build: statRow},
	{ID: "tokens", Tab: 3, Width: 1060, Height: 250, Build: colorTokens},
	{ID: "meters", Tab: 3, Height: 560, Build: meters},
	{ID: "sparklines-legend", Tab: 3, Height: 200, Build: sparks},
}

// State is the page's state: one per chart sample.
type State struct {
	tab   int
	Lines []widgets.LineState
	Bars  []widgets.BarState

	table    ui.ListState
	tableRow int

	stack       widgets.StackState
	stackCopied bool
}

// NewState is the page's state at the start.
func NewState() *State {
	return &State{
		Lines:    make([]widgets.LineState, len(lineData)),
		Bars:     make([]widgets.BarState, len(barData)),
		tableRow: -1,
		stack:    widgets.StackState{Open: map[int]bool{}},
	}
}

func (g *State) view(c *ui.Context, pc nav.PageContext) {
	ui.Column(c).Grow(1).Children(func() {
		ui.Row(c).Padding(12, style.S6, 0, style.S6).Children(func() {
			ui.Segmented(c, &g.tab, Tabs...).Label("样例")
		})
		ui.Column(c.Key(g.tab)).Grow(1).Transition(style.TransitionReveal()).Children(func() {
			switch g.tab {
			case 4:
				g.tableTab(c)
			case 5:
				g.stackTab(c, pc)
			case 6:
				g.iconsTab(c)
			default:
				kit.ScrollPage(c, func() {
					for _, s := range Samples {
						if s.Tab == g.tab {
							kit.Card(c.Key(s.ID), func() { s.Build(c, g) })
						}
					}
				})
			}
		})
	})
}

func statRow(c *ui.Context, _ *State) {
	ui.Row(c).Gap(12).AlignItems(ui.Stretch).Children(func() {
		for i, d := range dStats {
			widgets.StatCard(c.Key(i), d)
		}
	})
}

func colorTokens(c *ui.Context, _ *State) {
	t := c.Theme()
	ui.Text(c, "Coral 50–900 · 语义 Token").FontWeight(600).FontSize(13)
	ui.Row(c).Gap(4).Children(func() {
		for _, sw := range style.CoralScale {
			fg := widgets.InkOn(sw.Color)
			ui.Column(c.Key("coral-"+sw.Name)).Grow(1).Basis(0).MinWidth(0).Padding(8, 6).Radius(style.RadiusChip).
				Background(sw.Color).Border(1, style.Hairline(t)).AlignItems(ui.Center).Gap(2).Children(func() {
				ui.Text(c, sw.Name).FontSize(11).FontWeight(650).TextColor(fg).SingleLine()
				ui.Text(c, sw.Hex).FontSize(10).Font("monospace").TextColor(fg).SingleLine()
			})
		}
	})
	ui.Row(c).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
		kit.Chip(c, "Accent · Coral700", style.AccentInk)
		kit.Chip(c, "Danger · 回归", style.Danger)
		kit.Chip(c, "Warning · 未解决", style.Warning)
		kit.Chip(c, "Success · 已解决", style.Success)
		kit.Chip(c, "Info · 信息", style.Info)
		kit.Chip(c, "Muted · 已忽略", style.TextMuted)
	})
}

func meters(c *ui.Context, _ *State) {
	ui.Text(c, "无崩溃用户率 · 按版本").FontWeight(600).FontSize(13)
	ui.Column(c).Gap(14).Children(func() {
		widgets.Meter(c, widgets.CrashFreeMeter("全部版本", dCrash.Overall,
			fmt.Sprintf("%s 人 · %s 人崩溃", widgets.FormatInt(float64(dCrash.Users)), widgets.FormatInt(float64(dCrash.Crashed)))))
		for i, r := range dCrash.Rows {
			widgets.Meter(c.Key(i), widgets.CrashFreeMeter(r.Version, r.Rate,
				fmt.Sprintf("%s 人 · %s 人崩溃", widgets.FormatInt(float64(r.Users)), widgets.FormatInt(float64(r.Crashed)))))
		}
	})
}

func sparks(c *ui.Context, _ *State) {
	pal := widgets.PaletteFor(c.Theme())
	ui.Text(c, "Sparkline · Legend · 分类色板").FontWeight(600).FontSize(13)
	ui.Row(c).Gap(16).Children(func() {
		for i, d := range dStats[:3] {
			widgets.Sparkline(c.Key(i), d.Spark, pal.Color(i), 120, 36)
		}
		widgets.Sparkline(c.Key("one"), []float64{3}, ui.Color{}, 120, 36)
	})
	items := make([]widgets.LegendItem, 0, 9)
	for i := range widgets.MaxSeries {
		items = append(items, widgets.LegendItem{Name: fmt.Sprintf("序列 %d", i+1), Color: pal.Color(i), Hidden: i == 6})
	}
	items = append(items, widgets.LegendItem{Name: "上一周期", Color: pal.Muted, Dashed: true})
	widgets.Legend(c, items, false)
	ui.Row(c).Gap(2).Children(func() {
		for i := range pal.Seq {
			bg, fg := pal.Seq[i], pal.SeqText[i]
			ui.Box(c.Key(i)).Size(52, 26).Radius(3).Center().Background(bg).Children(func() {
				ui.Text(c, fmt.Sprintf("%d%%", i*100/(len(pal.Seq)-1))).FontSize(11).TextColor(fg)
			})
		}
	})
}

var tableColumns = []ui.TableColumn{
	{Title: "时间", Width: 220, MinWidth: 120},
	{Title: "事件", Width: 130, MinWidth: 80},
	{Title: "用户", Width: 132, MinWidth: 96},
	{Title: "平台", Width: 94, MinWidth: 64},
	{Title: "版本", Width: 100, MinWidth: 60},
	{Title: "属性", MinWidth: 120},
}

// tableTab is how a long event list is built: ui.Table with a ListState,
// rows made on demand, the selected row's muted text in AccentText.
func (g *State) tableTab(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Grow(1).Padding(style.S5, style.S6).Gap(10).Children(func() {
		ui.Row(c).Gap(8).Children(func() {
			ui.Text(c, fmt.Sprintf("%s 行", widgets.FormatInt(eventRows))).TextColor(t.TextMuted)
			if g.tableRow >= 0 {
				ui.Text(c, fmt.Sprintf("· 选中第 %s 行", widgets.FormatInt(float64(g.tableRow+1)))).TextColor(t.TextMuted)
			}
			ui.Spacer(c)
			if ui.Button(c, "到顶部").Clicked() {
				g.table.ScrollTo(0, ui.Start)
			}
			if ui.Button(c, "到底部").Clicked() {
				g.table.ScrollToEnd()
			}
		})
		g.table.Selected = &g.tableRow
		mono := "monospace"
		ui.Table(c, &g.table, tableColumns, eventRows, func(row, col int) {
			e := eventAt(row)
			switch col {
			case 0:
				ui.Text(c, e.Time).SingleLine().Font(mono).FontSize(12)
			case 1:
				ui.Text(c, e.Name).SingleLine()
			case 2:
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					kit.UserAvatar(c, e.User, 18)
					ui.Text(c, e.User).SingleLine().Font(mono).FontSize(12)
				})
			case 3:
				muted := t.TextMuted
				if row == g.tableRow {
					muted = t.AccentText
				}
				pm := kit.LookupPlatform(e.Platform)
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, pm.Icon).Size(kit.IconSM, kit.IconSM).TextColor(muted).Shrink(0)
					ui.Text(c, pm.Label).SingleLine()
				})
			case 4:
				ui.Text(c, e.Version).SingleLine()
			case 5:
				muted := t.TextMuted
				if row == g.tableRow {
					muted = t.AccentText // muted text does not show on the accent
				}
				ui.Text(c, e.Props).SingleLine().MaxLines(1).Font(mono).FontSize(12).TextColor(muted)
			}
		}).Grow(1).Label("事件流")
	})
}

// stackTab is a stack trace: in ui.Scroll (not ui.List, which selects
// only the rows built), selectable, and 复制为 Markdown.
func (g *State) stackTab(c *ui.Context, pc nav.PageContext) {
	t := c.Theme()
	ui.Column(c).Grow(1).Padding(style.S5, style.S6).Gap(12).Children(func() {
		ui.Row(c).Gap(10).Children(func() {
			ui.Column(c).Gap(4).Grow(1).Selectable().Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, kit.IconAlert).Size(kit.IconSM, kit.IconSM).TextColor(t.Danger).Shrink(0)
					ui.Text(c, crashTitle).Bold().FontSize(16).TextColor(t.Text)
				})
				ui.Text(c, crashMessage).FontSize(13)
				ui.Text(c, "CLIPAPP-1F3 · clipapp 2.4.1 (412) · iOS 26.1 · iPhone 16 Pro").FontSize(11).TextColor(t.TextMuted)
			})
			if ui.Button(c, "全部展开").Clicked() {
				for _, s := range groupStarts() {
					g.stack.Open[s] = true
				}
			}
			label := "复制为 Markdown"
			if g.stackCopied {
				label = "已复制"
			}
			if ui.PrimaryButton(c, label).Clicked() {
				pc.Copy(widgets.StackMarkdown(crashTitle, crashMessage, crashFrames))
				g.stackCopied = true
			}
		})
		ui.Scroll(c).Grow(1).Radius(8).Border(1, t.Border).Children(func() {
			ui.Box(c).Padding(8).Children(func() {
				widgets.StackTrace(c, &g.stack, crashFrames)
			})
		})
		ui.Text(c, fmt.Sprintf("%d 帧", len(crashFrames))).FontSize(11).TextColor(t.TextMuted)
	})
}

func groupStarts() []int {
	var out []int
	for i, f := range crashFrames {
		if !f.InApp && (i == 0 || crashFrames[i-1].InApp) {
			out = append(out, i)
		}
	}
	return out
}

// iconsTab displays the complete Phosphor Icons v2.1.1 family (Regular
// default, paired Fill for active/selected states) and its size tiers.
func (g *State) iconsTab(c *ui.Context) {
	t := c.Theme()
	kit.ScrollPage(c, func() {
		kit.Card(c, func() {
			ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("Phosphor Icons v2.1.1 · 统一图标库（%d 个）", len(kit.AllIcons))).FontWeight(650).FontSize(14).Grow(1)
				ui.Text(c, "256×256 fill path · Regular 默认 / Fill 选中态 · MIT License").FontSize(12).TextColor(t.TextMuted)
			})
			ui.Row(c).Gap(24).Padding(6, 0, 2, 0).AlignItems(ui.Center).Children(func() {
				for _, tier := range []struct {
					label string
					size  float32
				}{
					{"SM · 14px（指标 / 状态 / 平台）", kit.IconSM},
					{"MD · 16px（导航 / 卡片标题 / 工具栏）", kit.IconMD},
					{"LG · 20px（卡片空状态）", kit.IconLG},
					{"XL · 24px（整页空状态）", kit.IconXL},
				} {
					ui.Row(c.Key(tier.label)).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Icon(c, kit.IconShieldCheck).Size(tier.size, tier.size).TextColor(t.TextMuted)
						ui.Text(c, tier.label).FontSize(11.5).TextColor(t.TextMuted)
					})
				}
			})
			ui.Box(c).Height(1).Background(style.Hairline(t))
			ui.Grid(c).Columns(6).Gap(10).Children(func() {
				for _, ic := range kit.AllIcons {
					ui.Column(c.Key(ic.Name)).Gap(6).Padding(12, 8).Radius(8).Border(1, style.Hairline(t)).AlignItems(ui.Center).Children(func() {
						ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
							ui.Icon(c, ic.Regular).Size(kit.IconLG, kit.IconLG).TextColor(t.Text)
							if ic.Fill != nil {
								ui.Icon(c, ic.Fill).Size(kit.IconLG, kit.IconLG).TextColor(t.Text)
							}
						})
						ui.Text(c, ic.Name).FontSize(12).FontWeight(500).SingleLine()
						ui.Text(c, ic.Phosphor).FontSize(10.5).Font("monospace").TextColor(t.TextMuted).SingleLine()
					})
				}
			})
		})
	})
}
