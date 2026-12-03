// Package kit holds the console's shared parts that are not charts
// (those are in widgets): empty, loading and error states, the
// placeholder of pages not built yet, cards, the pager, the time range
// picker, the project switcher, icons and the Resource loader.
package kit

import (
	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
)

// LoadingState is a skeleton of the content to come: a heading, a chart
// block and two lines in soft gray, with text as a quiet line under them
// (and the name assistive technology reads).
func LoadingState(c *ui.Context, text string) ui.Element {
	t := c.Theme()
	fill := style.Skeleton(t)
	block := func(pct, h float32) {
		ui.Box(c).WidthPercent(pct).Height(h).Radius(min(h/2, style.RadiusControl)).Background(fill)
	}
	return ui.Column(c).Grow(1).Gap(style.S3).Padding(style.S2, 0).Label(text).Children(func() {
		style.SkeletonPulse(ui.Column(c.Key("skel-blocks")).Gap(style.S3)).Children(func() {
			block(32, 12)
			block(100, 120)
			block(86, 10)
			block(64, 10)
		})
		ui.Text(c, text).FontSize(style.SizeTiny).TextColor(t.TextMuted)
	})
}

// Splash is the window before the session is up: the mark, a spinner
// and what it waits for.
func Splash(c *ui.Context, text string) ui.Element {
	t := c.Theme()
	return ui.Column(c).Grow(1).Center().Gap(style.S4).Padding(style.S8).Children(func() {
		LogoMark(c, 56)
		ui.Row(c).Gap(style.S2).AlignItems(ui.Center).Children(func() {
			ui.Spinner(c).Size(14, 14)
			ui.Text(c, text).FontSize(style.SizeSmall).TextColor(t.TextMuted)
		})
	})
}

// EmptyState is a request that came back empty: a crisp line icon over
// one centered sentence, where the content would be.
func EmptyState(c *ui.Context, text string) ui.Element {
	t := c.Theme()
	return ui.Column(c).Grow(1).Center().Gap(style.S3).Padding(style.S8, style.S4).Children(func() {
		ui.Icon(c, IconInbox).Size(IconXL, IconXL).TextColor(t.TextMuted.Alpha(0.65))
		ui.Text(c, text).FontSize(style.SizeBody).TextColor(t.TextMuted).TextAlign(ui.Center)
	})
}

// ErrorState is a failed request in place of the page: the sentence of
// conn.Message, the server's detail, and 重试 when retry is set.
func ErrorState(c *ui.Context, err error, retry func()) ui.Element {
	t := c.Theme()
	return ui.Column(c).Grow(1).Center().Gap(style.S2).Padding(style.S8, style.S4).Children(func() {
		ui.Icon(c, IconAlert).Size(IconXL, IconXL).TextColor(t.Danger)
		ui.Text(c, conn.Message(err)).TextColor(t.Text).FontWeight(600).Role(ui.RoleAlert)
		if d := conn.Detail(err); d != "" {
			ui.Text(c, d).FontSize(11).TextColor(t.TextMuted).Font("monospace").Selectable()
		}
		if retry != nil && ui.Button(c, "重试").Clicked() {
			retry()
		}
	})
}

// ErrorLine is a failed refresh over a page that still shows its last
// value.
func ErrorLine(c *ui.Context, err error, retry func()) ui.Element {
	t := c.Theme()
	return ui.Row(c.Key("err-line")).Gap(8).Padding(8, 12).Radius(style.RadiusControl).AlignItems(ui.Center).
		Background(t.Background).Border(1, style.Hairline(t)).Transition(style.TransitionCollapse()).Children(func() {
		ui.Icon(c, IconAlert).Size(IconSM, IconSM).TextColor(t.Danger).Shrink(0)
		ui.Text(c, "刷新失败："+conn.Message(err)).FontSize(12).TextColor(t.Text).Grow(1).Role(ui.RoleAlert)
		if retry != nil && ui.Button(c, "重试").Clicked() {
			retry()
		}
	})
}

// Card is a panel on a page: the card color, a hairline, round corners,
// 20 DIPs inside.
func Card(c *ui.Context, fn func()) ui.Element {
	t := c.Theme()
	return style.Card(t, ui.Column(c).Padding(style.S5).Gap(style.S3)).Children(fn)
}

// CardTitle is a card's heading: semibold, the body size.
func CardTitle(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).FontSize(style.SizeCard).FontWeight(600).SingleLine()
}

// SectionHeader is a dashboard group heading: a compact muted title and
// an optional right-side slot (range hint, alert count, etc.).
func SectionHeader(c *ui.Context, _ *ui.SVG, title string, right func()) ui.Element {
	t := c.Theme()
	return ui.Row(c).Gap(style.S2).AlignItems(ui.Center).Padding(2, 0, 0, 0).Children(func() {
		ui.Text(c, title).FontSize(style.SizeSmall).FontWeight(600).TextColor(t.TextMuted).SingleLine()
		ui.Spacer(c)
		if right != nil {
			right()
		}
	})
}

// CardHeader is a card's title row with an optional 16px muted leading
// icon and an optional right-side slot (actions, tabs, query time).
func CardHeader(c *ui.Context, ic *ui.SVG, title string, right func()) ui.Element {
	t := c.Theme()
	return ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		if ic != nil {
			ui.Icon(c, ic).Size(IconMD, IconMD).TextColor(t.TextMuted).Shrink(0)
		}
		ui.Text(c, title).FontSize(style.SizeCard).FontWeight(600).SingleLine().Grow(1).MinWidth(0)
		if right != nil {
			right()
		}
	})
}

// CompactEmptyState is an empty state inside a card (rankings, lists):
// a crisp 20px line icon above one centered sentence.
func CompactEmptyState(c *ui.Context, ic *ui.SVG, text string) ui.Element {
	t := c.Theme()
	if ic == nil {
		ic = IconInbox
	}
	return ui.Column(c).Grow(1).Center().Gap(style.S2).Padding(style.S6, style.S4).Children(func() {
		ui.Icon(c, ic).Size(IconLG, IconLG).TextColor(t.TextMuted.Alpha(0.65))
		ui.Text(c, text).FontSize(style.SizeSmall).TextColor(t.TextMuted).TextAlign(ui.Center)
	})
}

// ScrollPage is a page of cards that scrolls, 24 DIPs from the edges.
func ScrollPage(c *ui.Context, fn func()) ui.Element {
	return ui.Scroll(c).Grow(1).Children(func() {
		ui.Column(c).Padding(style.S6).Gap(style.S4).Children(fn)
	})
}

// Page is a full-height flex page (tables, split views), matching
// ScrollPage's 24 DIP outer inset and 16 DIP section gap.
func Page(c *ui.Context, fn func()) ui.Element {
	return ui.Column(c).Grow(1).Padding(style.S6).Gap(style.S4).Children(fn)
}

// TableCard is a full-height card frame around a virtual table and its
// optional footer.
func TableCard(c *ui.Context, fn func()) ui.Element {
	t := c.Theme()
	return style.Card(t, ui.Themed(c, style.Table(t)).Grow(1).Padding(style.S2, style.S3).Gap(style.S2)).Children(fn)
}

// Placeholder is the view of a page another card builds: its title and
// which card.
func Placeholder(title, card string) nav.View {
	return func(c *ui.Context) {
		t := c.Theme()
		ui.Column(c).Grow(1).Center().Gap(8).Children(func() {
			ui.Text(c, title).Bold().FontSize(20)
			ui.Text(c, card+" 待做").TextColor(t.TextMuted)
		})
	}
}

// KeyValue is a row of a muted label and a value, for detail cards.
func KeyValue(c *ui.Context, key, value string) ui.Element {
	return KeyValueWidth(c, 96, key, value)
}

// KeyValueWidth is KeyValue with a custom key column width, baseline-aligned
// so muted labels and body values sit on the same typographic line.
func KeyValueWidth(c *ui.Context, keyWidth float32, key, value string) ui.Element {
	t := c.Theme()
	return ui.Row(c).Gap(style.S3).AlignItems(ui.Baseline).Children(func() {
		ui.Text(c, key).Width(keyWidth).Shrink(0).FontSize(style.SizeSmall).TextColor(t.TextMuted)
		ui.Text(c, value).FontSize(style.SizeBody).FontFeatures(style.Tnum).Selectable().Grow(1).MinWidth(0)
	})
}

// Pager is a cursor pager's bar: 上一页 / 下一页 with what it shows.
// It reports which was clicked.
func Pager(c *ui.Context, label string, hasPrev, hasNext bool) (prev, next bool) {
	t := c.Theme()
	ui.Row(c).Gap(8).Padding(8, 0).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).Grow(1)
		prev = ui.Button(c, "上一页").Disabled(!hasPrev).Clicked()
		next = ui.Button(c, "下一页").Disabled(!hasNext).Clicked()
	})
	return prev, next
}

// Dot is a clean 6px status indicator with no glow.
func Dot(c *ui.Context, color ui.Color) ui.Element {
	d := ui.Box(c).Size(6, 6).Radius(3).Shrink(0)
	return d.Background(d.AnimateColor("dot", color, style.AnimMicro()))
}

// Chip is a small semantic label on a quiet tinted fill. When passed a theme
// semantic color (Accent, Danger, Warning, Success, Info), it maps to the
// matching high-contrast ink and subtle fill token for both light and dark.
func Chip(c *ui.Context, text string, color ui.Color) ui.Element {
	t := c.Theme()
	fg, bg := color, color.Alpha(0.12)
	switch color {
	case style.Accent, style.AccentInk, style.AccentInkStrong, t.Accent:
		fg, bg = style.AccentInkOf(t), style.AccentSubtleOf(t)
	case style.Danger, t.Danger:
		fg, bg = t.Danger, style.DangerSubtleOf(t)
	case style.Warning, t.Warning:
		fg, bg = t.Warning, style.WarningSubtleOf(t)
	case style.Success, t.Success:
		fg, bg = t.Success, style.SuccessSubtleOf(t)
	case style.Info, style.DarkInfo:
		fg, bg = style.InfoOf(t), style.InfoSubtleOf(t)
	case style.TextMuted, t.TextMuted:
		fg, bg = t.TextMuted, style.MutedSubtleOf(t)
	}
	return ui.Text(c, text).FontSize(style.SizeTiny).FontWeight(600).Padding(2, 7).Radius(style.RadiusChip).
		TextColor(fg).Background(bg).SingleLine()
}

// InsightBar renders a restrained one-line conclusion banner on a clean card
// surface (no left colored bar, no tinted panel fill): an 8px semantic dot,
// one clear sentence, and an optional right-side action button.
func InsightBar(c *ui.Context, dotColor ui.Color, summary, actionLabel string, onAction func()) ui.Element {
	t := c.Theme()
	return style.Card(t, ui.Row(c).Padding(12, 16).Gap(10).AlignItems(ui.Center)).Children(func() {
		ui.Box(c).Size(8, 8).Radius(4).Background(dotColor).Shrink(0)
		ui.Text(c, summary).FontSize(13).FontWeight(550).FontFeatures(style.Tnum).TextColor(t.Text).Grow(1).MinWidth(0)
		if actionLabel != "" && onAction != nil {
			if ui.Button(c, actionLabel).Shrink(0).Clicked() {
				onAction()
			}
		}
	})
}

// QuickChip renders a compact, restrained toggle chip for one-click presets
// and filters. Active chips use the theme's subtle accent fill and ink;
// inactive chips stay calm on the card/surface neutral.
func QuickChip(c *ui.Context, label string, active bool) bool {
	t := c.Theme()
	btn := ui.ButtonBase(c).Label(label).MinHeight(30).Padding(5, 12).Radius(style.RadiusChip).
		AlignItems(ui.Center).Transition(style.TransitionHover())
	if active {
		btn.Background(style.AccentSubtleOf(t)).Border(1, style.AccentBorderOf(t))
	} else {
		bg := t.Surface
		if btn.Pressed() {
			bg = t.SurfacePressed
		} else if btn.Hovered() {
			bg = t.SurfaceHover
		}
		btn.Background(bg).Border(1, style.Hairline(t))
	}
	btn.Children(func() {
		tx := ui.Text(c, label).FontSize(style.SizeSmall).NoWrap()
		if active {
			tx.FontWeight(600).TextColor(style.AccentInkOf(t))
		} else {
			tx.FontWeight(500).TextColor(t.TextMuted)
		}
	})
	return btn.Clicked()
}
