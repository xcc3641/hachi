// Package releases is the 版本 page (U5): every release of the current
// project, newest version first, with its events, issues, whether its
// debug files are all there (the missing ones listed) and its crash-free
// user rate; a ranking of crash events by version on top. A click on a
// version opens the issue list filtered to it.
package releases

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/pages/issues"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

// Page is registered in pages.go.
var Page = nav.Page{
	ID:      "releases",
	Title:   "版本",
	Icon:    kit.IconReleases,
	Group:   nav.GroupCrash,
	Sources: nav.SourcesCrash,
	Build: func(pc nav.PageContext) nav.View {
		s := &state{pc: pc, cursor: -1}
		return s.view
	},
}

// Limits of the page's requests.
const (
	ReleaseLimit   = 100
	DebugFileLimit = 200
)

// data is what the page shows: the releases, the project's debug files
// (to say which kinds a missing id has) and, when the releases lack the
// rate, the crash-free rows of the top bar's range.
type data struct {
	Releases  []api.Release
	Files     []api.DebugFile
	CrashFree []api.CrashFreeRow
}

type state struct {
	pc     nav.PageContext
	res    kit.Resource[*data]
	table  ui.ListState
	cursor int
}

func (s *state) fetch(project string, from, to int64, tz string) func(ctx context.Context, cl *client.Client) (*data, error) {
	return func(ctx context.Context, cl *client.Client) (*data, error) {
		rels, err := cl.Releases(ctx, api.ReleaseListRequest{Project: project, Sort: api.ReleaseSortVersion, Limit: ReleaseLimit})
		if err != nil {
			return nil, err
		}
		d := &data{Releases: rels.Releases}
		if files, err := cl.DebugFiles(ctx, api.DebugFileListRequest{Project: project, Limit: DebugFileLimit}); err == nil {
			d.Files = files.DebugFiles
		}
		if NeedsCrashFree(d.Releases) {
			// Best effort: without analytics the column shows —.
			if cf, err := cl.CrashFree(ctx, api.CrashFreeRequest{Filter: api.Filter{Project: project, FromMs: from, ToMs: to, TZ: tz}, Limit: 50}); err == nil {
				d.CrashFree = cf.Rows
			}
		}
		return d, nil
	}
}

func (s *state) view(c *ui.Context) {
	pc := s.pc
	p := pc.Project()
	if p == nil {
		kit.EmptyState(c, "没有项目")
		return
	}
	from, to := pc.Range().Ms(time.Now(), pc.TZ())
	s.res.Fetch = s.fetch(p.Slug, from, to, pc.TZ().String())
	s.res.EmptyText = "这个项目还没有版本"
	s.res.Empty = func(d *data) bool { return len(d.Releases) == 0 }
	s.res.Use(c, pc, p.Slug, pc.Range().Key())
	kit.Page(c, func() {
		s.res.View(c, func(d *data) {
			if s.cursor >= len(d.Releases) {
				s.cursor = -1
			}
			if s.cursor < 0 && len(d.Releases) > 0 {
				s.cursor = 0
			}
			if summary, hasMiss := ReleaseInsight(d.Releases, d.CrashFree); summary != "" {
				t := c.Theme()
				dot := t.Success
				actLabel := ""
				var act func()
				if hasMiss {
					dot = t.Warning
					actLabel = "复制 reprocess 命令"
					act = func() {
						cmd := ReprocessCommand(p.Slug)
						s.pc.Copy(cmd)
						s.pc.Toast("已复制 " + cmd)
					}
				}
				kit.InsightBar(c.Key("rel-insight"), dot, summary, actLabel, act)
			}
			kit.Card(c, func() { widgets.RankBars(c, Ranking(d.Releases)) })
			kit.TableCard(c, func() { s.tableView(c, d) })
			if s.cursor >= 0 {
				s.detail(c, d, d.Releases[s.cursor])
			}
		})
	})
}

var columns = []ui.TableColumn{
	{Title: "版本", MinWidth: 200},
	{Title: "首个事件", Width: 132, MinWidth: 100},
	{Title: "最近事件", Width: 132, MinWidth: 100},
	{Title: "issue", Width: 64, MinWidth: 50, Align: ui.End},
	{Title: "事件", Width: 64, MinWidth: 50, Align: ui.End},
	{Title: "符号", Width: 96, MinWidth: 70},
	{Title: "无崩溃用户率", Width: 170, MinWidth: 120},
}

func (s *state) tableView(c *ui.Context, d *data) {
	t := c.Theme()
	tz := s.pc.TZ()
	s.table.Selected = &s.cursor
	tbl := ui.Table(c, &s.table, columns, len(d.Releases), func(row, col int) {
		r := d.Releases[row]
		muted := t.TextMuted
		if row == s.cursor {
			muted = t.AccentText
		}
		switch col {
		case 0:
			link := ui.Column(c).Gap(1).Cursor(ui.CursorPointer).Children(func() {
				ui.Text(c, Label(r)).SingleLine().Bold()
				ui.Text(c, r.Version).SingleLine().MaxLines(1).FontSize(11).Font("monospace").TextColor(muted)
			}).Tooltip("看这个版本的 issue")
			if link.Clicked() {
				issues.OpenWithRelease(s.pc.Go, r.Version)
			}
		case 1:
			ui.Text(c, crashfmt.Time(r.FirstEventMs, tz)).SingleLine().FontSize(12).FontFeatures(style.Tnum)
		case 2:
			ui.Text(c, crashfmt.Time(r.LastEventMs, tz)).SingleLine().FontSize(12).FontFeatures(style.Tnum)
		case 3:
			ui.Text(c, widgets.FormatInt(float64(r.IssueCount))).SingleLine().FontFeatures(style.Tnum)
		case 4:
			ui.Text(c, widgets.FormatInt(float64(r.EventCount))).SingleLine().FontFeatures(style.Tnum)
		case 5:
			label, tone := Symbols(r)
			issues.PillOn(c, label, tone, row == s.cursor)
		case 6:
			rate := CrashFree(r, d.CrashFree)
			if rate == nil {
				ui.Text(c, "—").TextColor(muted)
				return
			}
			compactMeter(c, *rate, row == s.cursor)
		}
	}).Grow(1).MinHeight(160).Label("版本列表")
	if tbl.Submitted() && s.cursor >= 0 {
		issues.OpenWithRelease(s.pc.Go, d.Releases[s.cursor].Version)
	}
}

// compactMeter is a crash-free rate on one table line: the percent and a
// short bar with CrashFreeMeter's levels.
func compactMeter(c *ui.Context, rate float64, selected bool) {
	d := widgets.CrashFreeMeter("无崩溃用户率", rate, "")
	col := c.Theme().Text
	switch {
	case selected:
		col = c.Theme().AccentText
	case rate < d.Critical:
		col = c.Theme().Danger
	case rate < d.Warning:
		col = c.Theme().Warning
	}
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, widgets.Percent.Full(rate)).NoWrap().FontSize(12).Bold().FontFeatures(style.Tnum).TextColor(col).Width(52).Shrink(0).TextAlign(ui.End)
		ui.Meter(c, rate, 0, 1, &ui.MeterLevels{Warning: d.Warning, Critical: d.Critical}).Label(d.Label).Width(90)
	})
}

// detail is the selected release: its missing debug files and a way to
// its issues.
func (s *state) detail(c *ui.Context, d *data, r api.Release) {
	t := c.Theme()
	kit.Card(c.Key("rel-detail"), func() {
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, Label(r)).FontWeight(650).FontSize(16)
			ui.Text(c, r.Version).Font("monospace").FontSize(12).TextColor(t.TextMuted).Selectable()
			label, tone := Symbols(r)
			issues.Pill(c, "符号 "+label, tone)
			ui.Spacer(c)
			if ui.PrimaryButton(c, "看这个版本的 issue").Clicked() {
				issues.OpenWithRelease(s.pc.Go, r.Version)
			}
		})
		if rate := CrashFree(r, d.CrashFree); rate != nil && !math.IsNaN(*rate) {
			widgets.Meter(c, widgets.CrashFreeMeter("无崩溃用户率", *rate, ""))
		}
		miss := MissingOf(r, d.Files)
		switch {
		case len(miss) > 0:
			ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
				ui.Text(c, "缺的符号文件（上传后用 hachi admin reprocess 重新还原）").FontSize(12).TextColor(t.TextMuted).Grow(1)
				if ui.Button(c, "复制缺失 ID").Clicked() {
					ids := make([]string, len(miss))
					for i, m := range miss {
						ids[i] = m.DebugID
					}
					s.pc.Copy(strings.Join(ids, "\n"))
					s.pc.Toast("已复制缺失 Debug ID")
				}
				if ui.Button(c, "复制 reprocess 命令").Clicked() {
					slug := ""
					if p := s.pc.Project(); p != nil {
						slug = p.Slug
					}
					cmd := ReprocessCommand(slug)
					s.pc.Copy(cmd)
					s.pc.Toast("已复制 " + cmd)
				}
			})
			ui.Column(c).Gap(4).Selectable().Children(func() {
				for i, m := range miss {
					ui.Row(c.Key(i)).Gap(12).AlignItems(ui.Baseline).Children(func() {
						ui.Text(c, m.DebugID).Font("monospace").FontSize(12).Width(300).Shrink(0)
						ui.Text(c, m.KindsText()).FontSize(12).TextColor(t.Warning).Grow(1).MinWidth(0)
					})
				}
			})
		case r.Symbols == api.SymbolsComplete:
			ui.Text(c, "这个版本崩溃用到的符号文件都在").FontSize(12).TextColor(t.Success)
		default:
			ui.Text(c, "还没有事件，没法判断符号齐不齐").FontSize(12).TextColor(t.TextMuted)
		}
	}).Transition(style.TransitionReveal())
}
