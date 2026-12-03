// Package issue is one crash issue, by id or short ID (M4-5): a scannable
// hero summary with impact metrics and quick actions, plus a two-column
// investigation workbench pairing the stack / tabs on the left with an
// always-visible crash-scene snapshot (device, OS, user, final breadcrumbs,
// symbol status) on the right.
package issue

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/pages/issues"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

// Page is registered in pages.go. hachi://issue/<short ID> opens it.
var Page = nav.Page{
	ID:      "issue",
	Title:   "Issue",
	Group:   nav.GroupNone,
	Path:    "/issues/{ref}",
	Parent:  "issues",
	Links:   []string{"issue/{ref}"},
	Sources: nav.SourcesCrash,
	Build: func(pc nav.PageContext) nav.View {
		return New(pc, pc.Param("ref")).View
	},
}

// Tabs of the event part of the page.
var Tabs = []string{"堆栈", "面包屑 · Tags · Contexts", "附件", "用户时间线", "历史"}

// EventLimit is how many of the issue's latest events the switcher has.
const EventLimit = 50

// State is the page's state.
type State struct {
	pc  nav.PageContext
	ref string

	issue    kit.Resource[*api.Issue]
	events   kit.Resource[*api.IssueEventsResponse]
	event    kit.Resource[*api.CrashEvent]
	timeline kit.Resource[*api.TimelineResponse]

	eventID   string // the event shown; "" = the latest
	Tab       int
	AllFrames bool
	Stack     StackState
	busy      bool // a status change is running
	copied    string

	att map[int64]*attachment
}

type attachment struct {
	loading bool
	open    bool
	text    string
	path    string // saved to a temporary file
	err     error
}

// New is the state of the page of issue ref.
func New(pc nav.PageContext, ref string) *State {
	s := &State{pc: pc, ref: ref, Stack: StackState{Open: map[string]bool{}}, att: map[int64]*attachment{}}
	s.issue.Fetch = func(ctx context.Context, cl *client.Client) (*api.Issue, error) { return cl.Issue(ctx, ref) }
	s.events.Fetch = func(ctx context.Context, cl *client.Client) (*api.IssueEventsResponse, error) {
		return cl.IssueEvents(ctx, ref, api.IssueEventsRequest{Limit: EventLimit})
	}
	return s
}

// View builds the page.
func (s *State) View(c *ui.Context) {
	s.issue.Use(c, s.pc, s.ref)
	s.events.Use(c, s.pc, s.ref)
	s.issue.View(c, func(is *api.Issue) {
		s.registerShortcuts(c, is)
		kit.ScrollPage(c, func() {
			s.header(c, is)
			s.eventPart(c, is)
		})
	})
}

func (s *State) registerShortcuts(c *ui.Context, is *api.Issue) {
	tabKeys := [5]ui.Key{ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5}
	for i, k := range tabKeys {
		idx := i
		c.OnWindowShortcut(ui.Shift, k, func() { s.Tab = idx })
	}
	c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyC, func() {
		if ev, ok := s.event.Value(); ok && ev != nil {
			s.copyMarkdown(ev)
		}
	})
	if issues.CanChange(s.pc) && !s.busy {
		c.OnWindowShortcut(ui.Cmd|ui.Shift, ui.KeyE, func() {
			if is.Status == api.StatusResolved || is.Status == api.StatusIgnored {
				s.run(is, issues.Unresolve)
			} else {
				s.run(is, issues.Resolve)
			}
		})
	}
}

func (s *State) copyMarkdown(ev *api.CrashEvent) {
	mode := crashfmt.FramesInApp
	if s.AllFrames {
		mode = crashfmt.FramesAll
	}
	var b strings.Builder
	crashfmt.EventMarkdown(&b, *ev, mode, s.pc.TZ())
	s.pc.Copy(b.String())
	s.copied = "md"
	s.pc.Toast("已复制 Markdown，可直接贴给 AI 或工单")
}

// shownID is the event the page shows: the one picked, else the latest.
func (s *State) shownID(is *api.Issue) string {
	if s.eventID != "" {
		return s.eventID
	}
	if evs, ok := s.events.Value(); ok && len(evs.Events) > 0 {
		return evs.Events[0].EventID
	}
	if is.LatestEvent != nil {
		return is.LatestEvent.EventID
	}
	return ""
}

func (s *State) header(c *ui.Context, is *api.Issue) {
	t := c.Theme()
	kit.Card(c, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
			ui.Text(c, is.ShortID).Bold().Font("monospace").FontSize(13).TextColor(t.TextMuted).Selectable()
			label, tone := issues.Badge(*is)
			issues.Pill(c, label, tone)
			issues.Pill(c, string(is.Level), issues.LevelTone(is.Level))
			if is.Platform != "" {
				pm := kit.LookupPlatform(is.Platform)
				ui.Row(c).Gap(5).AlignItems(ui.Center).Shrink(0).Children(func() {
					ui.Icon(c, pm.Icon).Size(kit.IconSM, kit.IconSM).TextColor(t.TextMuted).Shrink(0)
					ui.Text(c, pm.Label).FontSize(12).FontWeight(500).TextColor(t.TextMuted)
				})
			}
			ui.Spacer(c)
			if s.busy {
				ui.Spinner(c)
			}
			link := api.IssueDeepLink(is.ShortID)
			if ui.Button(c, "复制链接").Tooltip(link).Clicked() {
				s.pc.Copy(link)
				s.pc.Toast("已复制 " + link)
			}
			if issues.CanChange(s.pc) {
				s.actions(c, is)
			}
		})

		ui.Column(c).Gap(4).Children(func() {
			ui.Text(c, is.Title).FontWeight(700).FontSize(19).LetterSpacing(-0.25).MaxLines(2).Selectable()
			if is.Culprit != "" {
				ui.Text(c, is.Culprit).Font("monospace").FontSize(12).TextColor(t.TextMuted).MaxLines(1).Selectable()
			}
		})

		ui.Box(c).Height(1).Background(style.Hairline(t))

		tz := s.pc.TZ()
		now := c.Now()
		verSpan := issues.ReleaseSpan(is.FirstRelease, is.LastRelease)
		verSub := "首发 " + orDash(issues.ShortRelease(is.FirstRelease))
		verCol := t.Text
		if is.RegressedRelease != "" {
			verSub = fmt.Sprintf("第 %d 次回归于 %s", max(1, int(is.RegressionCount)), issues.ShortRelease(is.RegressedRelease))
			verCol = t.Danger
		}
		ui.Grid(c).Columns(4).Gap(style.S4).Children(func() {
			heroFact(c, "影响用户", widgets.FormatInt(float64(is.UserCount)), fmt.Sprintf("%d 个指纹", max(1, int(is.FingerprintCount))), t.Text, true)
			heroFact(c, "崩溃次数", widgets.FormatInt(float64(is.Count)), "首次 "+issues.RelTime(now, is.FirstSeenMs, tz), t.Text, true)
			heroFact(c, "最近出现", issues.RelTime(now, is.LastSeenMs, tz), crashfmt.Time(is.LastSeenMs, tz), t.Text, false)
			heroFact(c, "涉及版本", verSpan, verSub, verCol, false)
		})
	})
}

func heroFact(c *ui.Context, k, v, sub string, subCol ui.Color, large bool) {
	t := c.Theme()
	size := float32(15)
	weight := 650
	if large {
		size = 22
		weight = 700
	}
	ui.Column(c).Gap(2).MinWidth(0).Children(func() {
		ui.Text(c, k).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
		ui.Text(c, v).FontSize(size).FontWeight(weight).LetterSpacing(-0.4).FontFeatures(style.Tnum).SingleLine().Selectable().Tooltip(v)
		if sub != "" {
			col := t.TextMuted
			if subCol != t.Text {
				col = subCol
			}
			ui.Text(c, sub).FontSize(style.SizeTiny).FontFeatures(style.Tnum).TextColor(col).SingleLine().Tooltip(sub)
		}
	})
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// actions are the status changes a member may make.
func (s *State) actions(c *ui.Context, is *api.Issue) {
	switch is.Status {
	case api.StatusResolved, api.StatusIgnored:
		label := "取消解决"
		if is.Status == api.StatusIgnored {
			label = "取消忽略"
		}
		if ui.Button(c, label).Disabled(s.busy).Tooltip("⌘⇧E").Clicked() {
			s.run(is, issues.Unresolve)
		}
	default:
		resolve := ui.SplitButton(c, "解决")
		resolve.Group.Disabled(s.busy)
		resolve.Button.Tooltip("标记已解决（⌘⇧E）")
		resolve.Arrow.Label("更多解决选项").Menu(func(m *ui.Menu) {
			for _, a := range []issues.Action{issues.ResolveInLatest, issues.ResolveInNext} {
				if m.Item(a.Label()).Disabled(s.busy).Chosen() {
					s.run(is, a)
				}
			}
		})
		if resolve.Button.Clicked() {
			s.run(is, issues.Resolve)
		}
		if ui.Button(c, "忽略").Disabled(s.busy).Clicked() {
			s.run(is, issues.Ignore)
		}
	}
}

// run changes the issue's status, then reloads it.
func (s *State) run(is *api.Issue, a issues.Action) {
	cl := s.pc.API()
	if cl == nil || s.busy {
		return
	}
	s.busy = true
	ctx, ref, project, last := s.pc.Context(), is.ShortID, is.Project, is.LastRelease
	go func() {
		release := ""
		var err error
		if a == issues.ResolveInLatest {
			var rels *api.ReleaseListResponse
			if rels, err = cl.Releases(ctx, api.ReleaseListRequest{Project: project, Sort: api.ReleaseSortVersion, Limit: 50}); err == nil {
				release = issues.LatestRelease(rels.Releases, last)
			}
		}
		var got *api.Issue
		if err == nil {
			got, err = cl.UpdateIssue(ctx, ref, issues.Patch(a, release))
		}
		s.pc.Post(func() {
			s.busy = false
			if err != nil {
				s.pc.Toast(a.Label() + "失败：" + conn.Message(err))
				return
			}
			label, _ := issues.Badge(*got)
			s.pc.Toast(ref + " " + label)
			s.issue.Refresh()
		})
	}()
}

// eventPart is the two-column crash workbench: event switcher + tabs on the
// left (70%) and an always-visible crash-scene snapshot on the right (30%).
func (s *State) eventPart(c *ui.Context, is *api.Issue) {
	id := s.shownID(is)
	if id == "" {
		kit.Card(c, func() { kit.EmptyState(c, "这个 issue 还没有事件") })
		return
	}
	project := is.Project
	s.event.Fetch = func(ctx context.Context, cl *client.Client) (*api.CrashEvent, error) {
		return cl.CrashEvent(ctx, id, api.CrashEventRequest{Project: project})
	}
	s.event.Use(c, s.pc, id)

	ui.Row(c).Gap(style.S4).AlignItems(ui.Start).Children(func() {
		// Left primary workbench (stack, details, attachments, timeline, history)
		kit.Card(c, func() {
			s.switcher(c, id)
			s.event.View(c, func(ev *api.CrashEvent) {
				ui.Tabs(c, &s.Tab, Tabs...).Label("事件详情")
				ui.Column(c.Key(s.Tab)).Gap(10).Transition(style.TransitionReveal()).Children(func() {
					switch s.Tab {
					case 0:
						s.stackTab(c, ev)
					case 1:
						s.detailTab(c, ev)
					case 2:
						s.attachmentsTab(c, ev)
					case 3:
						s.timelineTab(c, ev)
					case 4:
						s.historyTab(c, is)
					}
				})
				t := c.Theme()
				ui.Box(c).Height(1).Background(style.Hairline(t)).Margin(4, 0, 0, 0)
				ui.Text(c, "快捷键：⌘⇧C 复制 Markdown · ⌘⇧E 解决/取消解决 · ⇧1–5 切标签 · ⌘[ 返回").
					FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
			})
		}).Grow(7).Basis(0).MinWidth(0)

		// Right always-visible crash-scene snapshot (zero tab switching needed)
		if ev, ok := s.event.Value(); ok && ev != nil {
			ui.Column(c).Width(316).Shrink(0).Gap(style.S4).Children(func() {
				s.snapshotRail(c, is, ev)
			})
		}
	})
}

// snapshotRail puts the key crash-scene facts (device, OS, country, handled,
// user, last 3 breadcrumbs, symbol status) right beside the stacktrace.
func (s *State) snapshotRail(c *ui.Context, is *api.Issue, ev *api.CrashEvent) {
	t := c.Theme()
	snap := ExtractSnapshot(*ev)

	kit.Card(c, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			kit.CardTitle(c, "案发环境").Grow(1)
			if snap.Handled != nil {
				if !*snap.Handled {
					kit.Chip(c, "未捕获", t.Danger)
				} else {
					kit.Chip(c, "已捕获", t.TextMuted)
				}
			}
		})
		ui.Column(c).Gap(6).Selectable().Children(func() {
			if snap.Device != "" {
				snapKV(c, "设备", snap.Device)
			}
			if snap.OS != "" {
				snapKV(c, "系统", snap.OS)
			}
			if snap.Release != "" {
				snapKV(c, "版本", snap.Release)
			}
			if snap.Environment != "" {
				snapKV(c, "环境", snap.Environment)
			}
			if snap.Country != "" {
				snapKV(c, "地区", kit.CountryLabel(snap.Country))
			}
			if ev.Symbolication == api.SymOK {
				snapKVColor(c, "符号", "已还原", t.Success)
			} else if len(ev.MissingDebugIDs) > 0 {
				snapKVColor(c, "符号", fmt.Sprintf("缺 %d 个文件", len(ev.MissingDebugIDs)), t.Warning)
			}
		})
		if len(ev.MissingDebugIDs) > 0 {
			ui.Box(c).Height(1).Background(style.Hairline(t))
			ui.Row(c).Gap(6).Wrap().Children(func() {
				if ui.Button(c, "复制缺失 ID").Clicked() {
					s.pc.Copy(strings.Join(ev.MissingDebugIDs, "\n"))
					s.pc.Toast("已复制缺失 Debug ID")
				}
				if ui.Button(c, "复制 reprocess 命令").Clicked() {
					cmd := ReprocessCommand(is.Project)
					s.pc.Copy(cmd)
					s.pc.Toast("已复制 " + cmd)
				}
			})
		}
	}).Label("案发环境")

	if ev.DistinctID != "" {
		kit.Card(c, func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				kit.CardTitle(c, "触发用户").Grow(1)
				if ui.Button(c, "看时间线 →").Clicked() {
					s.Tab = 3
				}
			})
			userBtn := ui.ButtonBase(c).Label("打开用户详情 " + ev.DistinctID).Tooltip("打开用户详情 " + ev.DistinctID).
				FillWidth().MinHeight(34).Padding(5, 8).Gap(8).Radius(style.RadiusChip).
				AlignItems(ui.Center).Justify(ui.Start).Transition(style.TransitionHover())
			if userBtn.Pressed() {
				userBtn.Background(t.SurfacePressed)
			} else if userBtn.Hovered() {
				userBtn.Background(t.SurfaceHover)
			}
			userBtn.Children(func() {
				kit.UserAvatar(c, ev.DistinctID, 24)
				u := ui.Text(c, ev.DistinctID).Font("monospace").FontSize(12).FontWeight(500).SingleLine().Grow(1).MinWidth(0)
				if userBtn.Hovered() {
					u.TextColor(style.LinkOf(t))
				}
				ui.Icon(c, kit.IconArrow).Size(12, 12).TextColor(t.TextMuted).Shrink(0)
			})
			if userBtn.Clicked() {
				s.pc.Go("/users/" + url.PathEscape(ev.DistinctID))
			}
			if ev.SessionID != "" {
				snapKV(c, "会话", ev.SessionID)
			}
		}).Label("触发用户")
	}

	if len(snap.RecentCrumbs) > 0 {
		tz := s.pc.TZ()
		kit.Card(c, func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				kit.CardTitle(c, fmt.Sprintf("崩前最后 %d 步", len(snap.RecentCrumbs))).Grow(1)
				if len(ev.Breadcrumbs) > len(snap.RecentCrumbs) {
					if ui.Button(c, fmt.Sprintf("全部 %d →", len(ev.Breadcrumbs))).Clicked() {
						s.Tab = 1
					}
				}
			})
			ui.Column(c).Gap(8).Children(func() {
				for i, b := range snap.RecentCrumbs {
					col := issues.ToneColor(c, issues.LevelTone(b.Level))
					switch b.Level {
					case api.LevelInfo:
						col = style.InfoOf(t)
					case "", api.LevelDebug:
						col = t.TextMuted
					}
					ui.Row(c.Key(i)).Gap(8).AlignItems(ui.Start).Children(func() {
						ui.Box(c).Size(6, 6).Radius(3).Background(col).Margin(5, 0, 0, 0).Shrink(0)
						ui.Column(c).Gap(1).Grow(1).MinWidth(0).Children(func() {
							ui.Row(c).Gap(6).AlignItems(ui.Baseline).Children(func() {
								cat := b.Category
								if cat == "" {
									cat = b.Type
								}
								ui.Text(c, orDash(cat)).FontSize(11.5).FontWeight(600).SingleLine().Grow(1).MinWidth(0)
								ui.Text(c, time.UnixMilli(b.TS).In(tz).Format("15:04:05")).Font("monospace").FontSize(10.5).TextColor(t.TextMuted).NoWrap().Shrink(0)
							})
							if b.Message != "" {
								ui.Text(c, b.Message).FontSize(11.5).TextColor(t.TextMuted).MaxLines(2)
							}
						})
					})
				}
			})
		}).Label("崩前面包屑")
	}
}

func snapKV(c *ui.Context, k, v string) {
	snapKVColor(c, k, v, c.Theme().Text)
}

func snapKVColor(c *ui.Context, k, v string, col ui.Color) {
	t := c.Theme()
	ui.Row(c).Gap(8).AlignItems(ui.Baseline).Children(func() {
		ui.Text(c, k).Width(46).Shrink(0).FontSize(style.SizeSmall).TextColor(t.TextMuted)
		ui.Text(c, v).FontSize(style.SizeSmall).FontWeight(500).FontFeatures(style.Tnum).TextColor(col).SingleLine().Grow(1).MinWidth(0).Tooltip(v)
	})
}

// switcher is 最新 / 上一条 / 下一条 over the issue's latest events.
func (s *State) switcher(c *ui.Context, id string) {
	t := c.Theme()
	evs, _ := s.events.Value()
	var list []api.CrashEventSummary
	if evs != nil {
		list = evs.Events
	}
	i := EventIndex(list, id)
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "事件").Bold()
		if i >= 0 {
			e := list[i]
			tz := s.pc.TZ()
			parts := []string{fmt.Sprintf("第 %d / %d 条", i+1, len(list)), time.UnixMilli(e.TS).In(tz).Format("2006-01-02 15:04:05")}
			if e.Release != "" {
				parts = append(parts, issues.ShortRelease(e.Release))
			}
			ui.Text(c, strings.Join(parts, " · ")).FontSize(12).FontFeatures(style.Tnum).TextColor(t.TextMuted).SingleLine().Grow(1).Shrink(1).MinWidth(0)
		} else {
			ui.Text(c, id).Font("monospace").FontSize(12).TextColor(t.TextMuted).Grow(1).MinWidth(0)
		}
		if ui.Button(c, "最新").Disabled(i <= 0).Clicked() {
			s.pick(list, 0)
		}
		if ui.Button(c, "上一条").Disabled(i <= 0).Tooltip("更新的一条").Clicked() {
			s.pick(list, i-1)
		}
		if ui.Button(c, "下一条").Disabled(i < 0 || i >= len(list)-1).Tooltip("更早的一条").Clicked() {
			s.pick(list, i+1)
		}
	})
}

func (s *State) pick(list []api.CrashEventSummary, i int) {
	if i >= 0 && i < len(list) {
		s.eventID = list[i].EventID
		s.Stack.Open = map[string]bool{}
	}
}

// stackTab is the exception chain and its frames.
func (s *State) stackTab(c *ui.Context, ev *api.CrashEvent) {
	mode := crashfmt.FramesInApp
	if s.AllFrames {
		mode = crashfmt.FramesAll
	}
	ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
		which := 0
		if s.AllFrames {
			which = 1
		}
		if ui.Segmented(c, &which, "只看 in-app", "全部帧").Label("帧").Changed() {
			s.AllFrames = which == 1
		}
		symbolsNote(c, ev)
		ui.Spacer(c)
		if ui.Button(c, s.copiedLabel("text", "复制堆栈文本")).Clicked() {
			s.pc.Copy(StackText(*ev, mode))
			s.copied = "text"
		}
		if ui.PrimaryButton(c, s.copiedLabel("md", "复制为 Markdown")).Tooltip("⌘⇧C").Clicked() {
			s.copyMarkdown(ev)
		}
	})
	StackView(c, &s.Stack, Chains(*ev, mode), !s.AllFrames)
}

func (s *State) copiedLabel(id, label string) string {
	if s.copied == id {
		return "已复制"
	}
	return label
}

// symbolsNote says when the event still lacks debug files.
func symbolsNote(c *ui.Context, ev *api.CrashEvent) {
	t := c.Theme()
	switch {
	case len(ev.MissingDebugIDs) > 0:
		ui.Text(c, fmt.Sprintf("缺 %d 个符号文件：%s", len(ev.MissingDebugIDs), strings.Join(ev.MissingDebugIDs, ", "))).
			FontSize(12).TextColor(t.Warning).MaxLines(1).Shrink(1).Selectable()
	case ev.Symbolication == api.SymOK:
		ui.Text(c, "已还原符号").FontSize(12).TextColor(t.Success)
	}
}

// --- attachments ---

func (s *State) attachmentsTab(c *ui.Context, ev *api.CrashEvent) {
	t := c.Theme()
	if len(ev.Attachments) == 0 {
		kit.EmptyState(c, "这个事件没有附件")
		return
	}
	for _, a := range ev.Attachments {
		st := s.att[a.ID]
		if st == nil {
			st = &attachment{}
			s.att[a.ID] = st
		}
		ui.Column(c.Key(a.ID)).Gap(8).Padding(10).Radius(8).Border(1, t.Border).Children(func() {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, a.Filename).Bold().Selectable()
				ui.Text(c, orDash(a.ContentType)).FontSize(12).TextColor(t.TextMuted)
				ui.Text(c, crashfmt.Bytes(a.Size)).FontSize(12).TextColor(t.TextMuted)
				if a.AttachmentType != "" && a.AttachmentType != "event.attachment" {
					ui.Text(c, a.AttachmentType).FontSize(12).TextColor(t.TextMuted)
				}
				ui.Spacer(c)
				if st.loading {
					ui.Spinner(c)
				}
				if Inline(a) {
					label := "查看"
					if st.open {
						label = "收起"
					}
					if ui.Button(c, label).Disabled(st.loading).Clicked() {
						st.open = !st.open
						if st.open && st.text == "" {
							s.fetchAttachment(a, st, false)
						}
					}
					if st.open && st.text != "" && ui.Button(c, "复制全文").Clicked() {
						s.pc.Copy(st.text)
						s.pc.Toast("已复制 " + a.Filename)
					}
				} else if ui.Button(c, "保存到…").Disabled(st.loading).Tooltip("先下载到临时文件").Clicked() {
					s.fetchAttachment(a, st, true)
				}
			})
			if st.err != nil {
				ui.Text(c, "下载失败："+conn.Message(st.err)).FontSize(12).TextColor(t.Danger)
			}
			if st.path != "" {
				ui.Text(c, "已存到 "+st.path).FontSize(12).TextColor(t.TextMuted).Selectable()
			}
			if st.open && st.text != "" {
				ui.Scroll(c).MaxHeight(360).Radius(6).Background(style.Code(t)).Children(func() {
					ui.Text(c, st.text).Font("monospace").FontSize(12).Selectable().Padding(10).PreserveSpaces()
				})
			}
		})
	}
}

// fetchAttachment downloads one attachment: into the page when it is
// text, else into a temporary file (the save dialog is for later).
func (s *State) fetchAttachment(a api.AttachmentMeta, st *attachment, save bool) {
	cl := s.pc.API()
	if cl == nil {
		return
	}
	st.loading, st.err = true, nil
	ctx := s.pc.Context()
	go func() {
		got, err := cl.Attachment(ctx, a.ID)
		var path string
		if err == nil && save {
			path, err = saveTemp(a, got.Data)
		}
		s.pc.Post(func() {
			st.loading = false
			if err != nil {
				st.err = err
				return
			}
			if save {
				st.path = path
				return
			}
			st.text = strings.ToValidUTF8(string(got.Data), "")
		})
	}()
}

// saveTemp writes an attachment under the temporary directory.
func saveTemp(a api.AttachmentMeta, data []byte) (string, error) {
	dir := filepath.Join(os.TempDir(), "hachi-console-attachments")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := filepath.Base(a.Filename)
	if name == "." || name == "/" || name == "" {
		name = "attachment"
	}
	p := filepath.Join(dir, fmt.Sprintf("%d-%s", a.ID, name))
	return p, os.WriteFile(p, data, 0o600)
}

// --- user timeline (X1) ---

func (s *State) timelineTab(c *ui.Context, ev *api.CrashEvent) {
	t := c.Theme()
	who := ev.DistinctID
	if who == "" {
		kit.EmptyState(c, "这个事件没有 user.id，查不到用户时间线")
		return
	}
	from, to := TimelineWindow(ev.TS)
	project := ev.Project
	s.timeline.Fetch = func(ctx context.Context, cl *client.Client) (*api.TimelineResponse, error) {
		return cl.PersonTimeline(ctx, who, api.TimelineRequest{Project: project, FromMs: from, ToMs: to, Limit: TimelineLimit})
	}
	s.timeline.Use(c, s.pc, who, ev.EventID)
	if err := s.timeline.Err(); err != nil && unavailable(err) {
		kit.EmptyState(c, "用户时间线暂不可用（服务端还没有这个接口）")
		return
	}
	ui.Row(c).Gap(16).AlignItems(ui.Center).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "用户").FontSize(12).TextColor(t.TextMuted)
			kit.UserAvatar(c, who, 18)
			ui.Text(c, who).Font("monospace").FontSize(12).Selectable()
		})
		if ev.SessionID != "" {
			ui.Row(c).Gap(6).AlignItems(ui.Baseline).Children(func() {
				ui.Text(c, "会话").FontSize(12).TextColor(t.TextMuted)
				ui.Text(c, ev.SessionID).Font("monospace").FontSize(12).Selectable()
			})
		}
	})
	s.timeline.EmptyText = "崩溃前没有这个用户的事件"
	s.timeline.Empty = func(r *api.TimelineResponse) bool { return len(r.Items) == 0 }
	s.timeline.View(c, func(r *api.TimelineResponse) {
		if r.Partial {
			ui.Text(c, "分析库暂时不可用，只列出了崩溃").FontSize(12).TextColor(t.Warning)
		}
		ui.Text(c, fmt.Sprintf("崩溃前最近 %d 条（新 → 旧），以这次崩溃为锚点", len(r.Items))).FontSize(12).TextColor(t.TextMuted)
		TimelineView(c, r.Items, ev.EventID, ev.ShortID, s.pc.TZ(), func(ref string) { s.pc.OpenIssue(ref) })
	})
}

// unavailable says the server has no timeline (yet): 404 / 501.
func unavailable(err error) bool {
	var ae *api.Error
	if errors.As(err, &ae) {
		return ae.Status == 404 || ae.Status == 501
	}
	return false
}
