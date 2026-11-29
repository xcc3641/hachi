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
		block(32, 12)
		block(100, 120)
		block(86, 10)
		block(64, 10)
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

// EmptyState is a request that came back empty: an inbox in a soft
// circle over the sentence, centered where the content would be.
func EmptyState(c *ui.Context, text string) ui.Element {
	t := c.Theme()
	return ui.Column(c).Grow(1).Center().Gap(style.S3).Padding(style.S8, style.S4).Children(func() {
		ui.Box(c).Size(40, 40).Radius(20).Background(t.Surface).Center().Children(func() {
			ui.Icon(c, IconInbox).Size(20, 20).TextColor(t.TextMuted)
		})
		ui.Text(c, text).FontSize(style.SizeBody).TextColor(t.TextMuted).TextAlign(ui.Center)
	})
}

// ErrorState is a failed request in place of the page: the sentence of
// conn.Message, the server's detail, and 重试 when retry is set.
func ErrorState(c *ui.Context, err error, retry func()) ui.Element {
	t := c.Theme()
	return ui.Column(c).Grow(1).Center().Gap(style.S2).Padding(style.S8, style.S4).Children(func() {
		ui.Box(c).Size(40, 40).Radius(20).Background(t.Danger.Alpha(0.1)).Center().Children(func() {
			ui.Icon(c, IconAlert).Size(20, 20).TextColor(t.Danger)
		})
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
	return ui.Row(c).Gap(10).Padding(8, 12).Radius(style.RadiusControl).AlignItems(ui.Center).Background(t.Danger.Alpha(0.08)).Border(1, t.Danger.Alpha(0.18)).Children(func() {
		ui.Text(c, "刷新失败："+conn.Message(err)).FontSize(12).TextColor(t.Danger).Grow(1).Role(ui.RoleAlert)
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

// IconBadge is a small semantic icon on a soft tinted rounded tile.
func IconBadge(c *ui.Context, ic *ui.SVG, color ui.Color, size float32) ui.Element {
	if color.A == 0 {
		color = c.Theme().TextMuted
	}
	box := size + 10
	return ui.Box(c).Size(box, box).Radius(style.RadiusChip).Background(color.Alpha(0.11)).Center().Shrink(0).Children(func() {
		ui.Icon(c, ic).Size(size, size).TextColor(color)
	})
}

// SectionHeader is a dashboard group heading: a subtle icon, a compact
// title, and an optional right-side slot (range hint, alert count, etc.).
func SectionHeader(c *ui.Context, ic *ui.SVG, title string, right func()) ui.Element {
	t := c.Theme()
	return ui.Row(c).Gap(style.S2).AlignItems(ui.Center).Padding(2, 0, 0, 0).Children(func() {
		if ic != nil {
			ui.Icon(c, ic).Size(14, 14).TextColor(t.TextMuted)
		}
		ui.Text(c, title).FontSize(style.SizeSmall).FontWeight(600).TextColor(t.TextMuted).SingleLine()
		ui.Spacer(c)
		if right != nil {
			right()
		}
	})
}

// CardHeader is a card's title row with a leading semantic icon and an
// optional right-side slot (actions, tabs, query time).
func CardHeader(c *ui.Context, ic *ui.SVG, title string, right func()) ui.Element {
	t := c.Theme()
	return ui.Row(c).Gap(style.S2).AlignItems(ui.Center).Children(func() {
		if ic != nil {
			ui.Icon(c, ic).Size(15, 15).TextColor(t.TextMuted)
		}
		ui.Text(c, title).FontSize(style.SizeCard).FontWeight(600).SingleLine().Grow(1).MinWidth(0)
		if right != nil {
			right()
		}
	})
}

// CompactEmptyState is an empty state inside a card (rankings, lists):
// a quiet icon circle above one centered line.
func CompactEmptyState(c *ui.Context, ic *ui.SVG, text string) ui.Element {
	t := c.Theme()
	if ic == nil {
		ic = IconInbox
	}
	return ui.Column(c).Grow(1).Center().Gap(style.S2).Padding(style.S6, style.S4).Children(func() {
		ui.Box(c).Size(32, 32).Radius(16).Background(t.Surface).Center().Children(func() {
			ui.Icon(c, ic).Size(16, 16).TextColor(t.TextMuted)
		})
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
	return style.Card(t, ui.Column(c).Grow(1).Padding(style.S2, style.S3).Gap(style.S2)).Children(fn)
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

// Dot is a small round status light, with a soft halo.
func Dot(c *ui.Context, color ui.Color) ui.Element {
	return ui.Box(c).Size(8, 8).Radius(4).Background(color).Shadow(0, 0, 0, 3, color.Alpha(0.16))
}

// Chip is a small label on a soft fill of color: a role, a state.
func Chip(c *ui.Context, text string, color ui.Color) ui.Element {
	return ui.Text(c, text).FontSize(style.SizeTiny).FontWeight(600).Padding(2, 7).Radius(style.RadiusChip).
		TextColor(color).Background(color.Alpha(0.1)).SingleLine()
}
