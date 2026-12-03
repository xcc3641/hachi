package issue

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/pages/issues"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

// detailTab is the breadcrumbs, the tags, the contexts and the user.
func (s *State) detailTab(c *ui.Context, ev *api.CrashEvent) {
	t := c.Theme()
	tz := s.pc.TZ()
	ui.Row(c).Gap(16).AlignItems(ui.Start).Children(func() {
		ui.Column(c).Grow(3).Shrink(1).Basis(0).Gap(6).Children(func() {
			section(c, fmt.Sprintf("面包屑（%d）", len(ev.Breadcrumbs)))
			if len(ev.Breadcrumbs) == 0 {
				ui.Text(c, "没有面包屑").FontSize(12).TextColor(t.TextMuted)
			}
			Breadcrumbs(c, ev.Breadcrumbs, tz)
		})
		ui.Column(c).Grow(2).Shrink(1).Basis(0).Gap(12).Children(func() {
			ui.Column(c).Gap(4).Children(func() {
				section(c, "用户")
				ui.Column(c).Gap(2).Selectable().Children(func() {
					if ev.DistinctID != "" {
						ui.Row(c).Gap(12).Padding(2, 0).AlignItems(ui.Center).Children(func() {
							kvKey(c, "distinct_id")
							ui.Row(c).Gap(6).AlignItems(ui.Center).Grow(1).Shrink(1).MinWidth(0).Children(func() {
								kit.UserAvatar(c, ev.DistinctID, 18)
								ui.Text(c, ev.DistinctID).FontSize(12).Font("monospace").Grow(1).Shrink(1).MinWidth(0).MaxLines(1)
							})
						})
					} else {
						kv(c, "distinct_id", "—")
					}
					kv(c, "session_id", orDash(ev.SessionID))
				})
			})
			ui.Column(c).Gap(4).Children(func() {
				section(c, fmt.Sprintf("Tags（%d）", len(ev.Tags)))
				keys := make([]string, 0, len(ev.Tags))
				for k := range ev.Tags {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				ui.Column(c).Gap(2).Children(func() {
					for _, k := range keys {
						v := ev.Tags[k]
						row := ui.Row(c.Key("tag"+k)).Gap(12).MinHeight(28).Padding(4, 8).Radius(style.RadiusChip).AlignItems(ui.Center).Cursor(ui.CursorPointer).
							Transition(style.TransitionHover())
						if row.Hovered() {
							row.Background(t.Text.Alpha(0.05))
						}
						row.Children(func() {
							shown := v
							if (strings.EqualFold(k, "country") || k == "geo.country_code") && v != "" {
								shown = kit.CountryLabel(v)
							} else if (strings.EqualFold(k, "platform") || strings.EqualFold(k, "os.name")) && v != "" {
								shown = kit.PlatformLabel(v)
							}
							kvKey(c, k)
							ui.Text(c, shown).FontSize(12).Font("monospace").Grow(1).Shrink(1).MinWidth(0).MaxLines(1)
						}).Label("复制 tag " + k).Tooltip(k + "=" + v)
						if row.Clicked() {
							s.pc.Copy(v)
							s.pc.Toast("已复制 " + k + " = " + crashfmt.Truncate(v, 40))
						}
					}
				})
			})
			for _, name := range ContextOrder(ev.Contexts) {
				rows := ContextRows(ev.Contexts[name])
				if len(rows) == 0 {
					continue
				}
				ui.Column(c.Key("ctx" + name)).Gap(4).Children(func() {
					section(c, ContextTitle(name))
					ui.Column(c.Key("ctxrows" + name)).Gap(2).Selectable().Children(func() {
						for i, r := range rows {
							ui.Row(c.Key(i)).Gap(12).Padding(2, 0).AlignItems(ui.Baseline).Children(func() {
								kvKey(c, r[0])
								ui.Text(c, r[1]).FontSize(12).Font("monospace").Grow(1).Shrink(1).MinWidth(0).MaxLines(2)
							})
						}
					})
				})
			}
		})
	})
}

func kvKey(c *ui.Context, k string) {
	ui.Text(c, k).Width(KeyWidth).Shrink(0).FontSize(12).TextColor(c.Theme().TextMuted).MaxLines(1)
}

// kv is a key / value row of the detail tab, the key in KeyWidth.
func kv(c *ui.Context, k, v string) {
	ui.Row(c).Gap(12).Padding(2, 0).AlignItems(ui.Baseline).Children(func() {
		kvKey(c, k)
		ui.Text(c, v).FontSize(12).Font("monospace").Grow(1).Shrink(1).MinWidth(0).MaxLines(1)
	})
}

// KeyWidth is the key column of the tags, contexts and user rows.
const KeyWidth = 132

func section(c *ui.Context, title string) {
	ui.Text(c, title).FontWeight(600).FontSize(13)
}

// Breadcrumbs is a time line of breadcrumbs, the latest last, as the SDK
// sent them: time, category, level, message and data.
func Breadcrumbs(c *ui.Context, bs []api.Breadcrumb, tz *time.Location) {
	t := c.Theme()
	ui.Column(c).Selectable().Children(func() {
		for i, b := range bs {
			col := issues.ToneColor(c, issues.LevelTone(b.Level))
			switch b.Level {
			case api.LevelInfo:
				col = style.InfoOf(t)
			case "", api.LevelDebug:
				col = t.TextMuted
			}
			ui.Row(c.Key(i)).Gap(10).AlignItems(ui.Stretch).Children(func() {
				ui.Text(c, time.UnixMilli(b.TS).In(tz).Format("01-02 15:04:05")).Font("monospace").FontSize(11).TextColor(t.TextMuted).Width(96).Shrink(0).Padding(3, 0)
				ui.Column(c).Width(12).Shrink(0).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(8, 8).Radius(4).Background(col).Margin(6, 0, 0, 0)
					if i < len(bs)-1 {
						ui.Box(c).Width(1).Grow(1).Background(t.Border)
					}
				})
				ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Padding(2, 0, 8, 0).Children(func() {
					ui.Row(c).Gap(8).AlignItems(ui.Baseline).Children(func() {
						cat := b.Category
						if cat == "" {
							cat = b.Type
						}
						ui.Text(c, orDash(cat)).Bold().FontSize(12)
						if b.Level != "" {
							ui.Text(c, string(b.Level)).FontSize(11).TextColor(col)
						}
					})
					if b.Message != "" {
						ui.Text(c, b.Message).FontSize(12).MaxLines(3)
					}
					if d := DataSummary(b.Data, 160); d != "" {
						ui.Text(c, d).Font("monospace").FontSize(11).TextColor(t.TextMuted).MaxLines(2)
					}
				})
			})
		}
	})
}

// TimelineView lists a user's timeline (newest first), the crash the page
// shows highlighted; a click on a crash of another issue opens it.
func TimelineView(c *ui.Context, items []api.TimelineItem, eventID, shortID string, tz *time.Location, open func(ref string)) {
	t := c.Theme()
	ui.Column(c).Gap(2).Children(func() {
		for i, it := range items {
			anchor := IsAnchor(it, eventID)
			other := it.Crash != nil && !anchor && it.Crash.ShortID != shortID
			row := ui.Row(c.Key(i)).Gap(10).MinHeight(30).Padding(6, 8).Radius(style.RadiusChip).AlignItems(ui.Center)
			if other {
				row.Cursor(ui.CursorPointer).Tooltip("打开 " + it.Crash.ShortID).Transition(style.TransitionHover())
				if row.Hovered() {
					row.Background(t.Text.Alpha(0.05))
				}
			}
			row.Children(func() {
				ui.Text(c, time.UnixMilli(it.TS).In(tz).Format("01-02 15:04:05")).Font("monospace").FontSize(11).TextColor(t.TextMuted).Width(96).Shrink(0)
				switch {
				case it.Crash != nil:
					issues.Pill(c, "崩溃", issues.ToneDanger)
					ui.Text(c, it.Crash.ShortID).Font("monospace").FontSize(12).Bold().Shrink(0)
					title := ui.Text(c, it.Crash.Title).FontSize(12).MaxLines(1).Grow(1).Shrink(1).MinWidth(0)
					if anchor {
						title.FontWeight(600)
						ui.Text(c, "← 这次").FontSize(11).Bold().TextColor(t.Danger).Shrink(0)
					}
				case it.Event != nil:
					issues.Pill(c, "事件", issues.ToneNeutral)
					ui.Text(c, it.Event.Name).FontSize(12).Bold().Shrink(0)
					ui.Text(c, DataSummary(it.Event.Props, 120)).Font("monospace").FontSize(11).TextColor(t.TextMuted).MaxLines(1).Grow(1).Shrink(1).MinWidth(0)
				}
			})
			if other && row.Clicked() {
				open(it.Crash.ShortID)
			}
		}
	})
}

// historyTab is the issue's history, oldest first as the server keeps it.
func (s *State) historyTab(c *ui.Context, is *api.Issue) {
	t := c.Theme()
	if len(is.History) == 0 {
		kit.EmptyState(c, "没有历史")
		return
	}
	tz := s.pc.TZ()
	ui.Column(c).Gap(2).Selectable().Children(func() {
		for i, h := range is.History {
			ui.Row(c.Key(i)).Gap(12).Padding(4, 8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, crashfmt.Time(h.AtMs, tz)).Font("monospace").FontSize(12).TextColor(t.TextMuted).Width(124).Shrink(0)
				tone := issues.ToneNeutral
				switch {
				case h.Kind == "regressed":
					tone = issues.ToneDanger
				case h.ToStatus == api.StatusResolved:
					tone = issues.ToneSuccess
				case h.ToStatus == api.StatusIgnored:
					tone = issues.ToneMuted
				}
				issues.Pill(c, HistoryLabel(h), tone)
				if h.Release != "" {
					ui.Text(c, issues.ShortRelease(h.Release)).FontSize(12).Font("monospace")
				}
				ui.Spacer(c)
				ui.Text(c, Actor(h.Actor)).FontSize(12).TextColor(t.TextMuted)
			})
		}
	})
}
