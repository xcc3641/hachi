// Package issues is the crash issue list (M4-5): a virtual table of the
// current project's issues in the top bar's time range, a filter bar,
// cursor pages loaded as the table scrolls to its end, and bulk resolve
// / ignore for members. logic.go holds the pure parts the issue and
// releases pages share.
package issues

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// Page is registered in pages.go. hachi://project/<slug>/issues opens it
// on that project.
var Page = nav.Page{
	ID:      "issues",
	Title:   "Issues",
	Icon:    kit.IconIssues,
	Group:   nav.GroupCrash,
	Links:   []string{"project/{project}/issues"},
	Sources: nav.SourcesCrash,
	Build: func(pc nav.PageContext) nav.View {
		s := newList(pc, false)
		return s.view
	},
}

// AllPage is the cross-project issue inbox placed under 总览 in the sidebar:
// it queries GET /v1/issues with project="" (all projects visible to the token),
// shows a project badge column, and switches to the issue's project on click.
var AllPage = nav.Page{
	ID:        "all-issues",
	Title:     "全部 Issues",
	Icon:      kit.IconIssues,
	Group:     nav.GroupHome,
	Global:    true,
	ShowRange: true,
	Links:     []string{"issues"},
	Build: func(pc nav.PageContext) nav.View {
		s := newList(pc, true)
		return s.view
	},
}

// CanChange says whether the session may change issue status (member+).
func CanChange(pc nav.PageContext) bool {
	me := pc.Me()
	return me != nil && me.Role.Allows(api.RoleMember)
}

// list is the page's state.
type list struct {
	pc          nav.PageContext
	allProjects bool
	projectSlug string // optional project filter when allProjects is true ("" = all)
	filter      Filter
	search      string // the search box, applied to filter.Query after SearchDelay
	edited      time.Time

	first *kit.Resource[*api.IssueListResponse]
	base  *api.IssueListResponse // the first page the rows start from
	rows  []api.Issue
	next  string
	more  bool // a next page is loading
	gen   int  // bumped with base: a next page of an older base is dropped

	table  ui.ListState
	cursor int
	picked map[int64]bool
	busy   bool // a bulk change is running
}

func newList(pc nav.PageContext, allProjects bool) *list {
	s := &list{pc: pc, allProjects: allProjects, cursor: -1, picked: map[int64]bool{}}
	s.first = &kit.Resource[*api.IssueListResponse]{
		EmptyText: "这个范围内没有 issue",
		Empty:     func(r *api.IssueListResponse) bool { return len(r.Issues) == 0 },
	}
	s.table.Key = func(row int) any {
		if row < len(s.rows) {
			return s.rows[row].ID
		}
		return row
	}
	s.table.Label = func(row int) string {
		if row < len(s.rows) {
			return s.rows[row].ShortID + " " + s.rows[row].Title
		}
		return ""
	}
	return s
}

func (s *list) request(cursor string) api.IssueListRequest {
	from, to := s.pc.Range().Ms(time.Now(), s.pc.TZ())
	proj := s.projectSlug
	if !s.allProjects {
		proj = s.pc.Project().Slug
	}
	return s.filter.Request(proj, from, to, cursor)
}

func (s *list) openIssue(is api.Issue) {
	if s.allProjects && is.Project != "" {
		s.pc.SetProject(is.Project)
	}
	s.pc.OpenIssue(is.ShortID)
}

func (s *list) view(c *ui.Context) {
	pc := s.pc
	if !s.allProjects && pc.Project() == nil {
		kit.EmptyState(c, "没有项目")
		return
	}
	if !s.allProjects {
		s.filter.Variant = pc.Variant()
		if pf, ok := takePendingFilter(); ok {
			pf.Variant = pc.Variant()
			s.filter = pf
			s.search = pf.Query
		}
	} else {
		s.filter.Variant = ""
	}
	s.debounce(c)
	req := s.request("")
	s.first.Fetch = func(ctx context.Context, cl *client.Client) (*api.IssueListResponse, error) {
		return cl.Issues(ctx, req)
	}
	scopeKey := "all:" + s.projectSlug
	if !s.allProjects {
		scopeKey = pc.Project().Slug
	}
	s.first.Use(c, pc, scopeKey, pc.Range().Key(), s.filter.Key())
	if v, ok := s.first.Value(); ok && v != s.base {
		s.base, s.rows, s.next, s.more = v, append([]api.Issue(nil), v.Issues...), v.NextCursor, false
		s.gen++
		if s.cursor >= len(s.rows) {
			s.cursor = -1
		}
	}
	kit.Page(c, func() {
		s.quickTriageBar(c)
		s.filterBar(c)
		s.actionBar(c)
		kit.TableCard(c, func() {
			s.first.View(c, func(*api.IssueListResponse) { s.tableView(c) })
		})
	})
}

func (s *list) quickTriageBar(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
		ui.Text(c, "快捷视图").FontSize(style.SizeTiny).FontWeight(600).TextColor(t.TextMuted).Margin(0, 4, 0, 0)
		isDefault := s.filter.Status == 0 && s.filter.Level == 0 && !s.filter.UnhandledOnly
		if kit.QuickChip(c.Key("q-open"), "待处理", isDefault) {
			s.filter.Status, s.filter.Level, s.filter.UnhandledOnly = 0, 0, false
		}
		if kit.QuickChip(c.Key("q-reg"), "只看回归", s.filter.Status == 1) {
			if s.filter.Status == 1 {
				s.filter.Status = 0
			} else {
				s.filter.Status = 1
			}
		}
		if kit.QuickChip(c.Key("q-fatal"), "只看 fatal", s.filter.Level == 1) {
			if s.filter.Level == 1 {
				s.filter.Level = 0
			} else {
				s.filter.Level = 1
			}
		}
		if kit.QuickChip(c.Key("q-unhandled"), "仅未捕获", s.filter.UnhandledOnly) {
			s.filter.UnhandledOnly = !s.filter.UnhandledOnly
		}
		ui.Spacer(c)
		if s.first.Loading() {
			ui.Spinner(c)
		} else {
			ui.Text(c, s.countLabel()).FontSize(12).FontFeatures(style.Tnum).TextColor(t.TextMuted).NoWrap()
		}
	})
}

// debounce applies the search box after SearchDelay without typing.
func (s *list) debounce(c *ui.Context) {
	if s.search == s.filter.Query {
		return
	}
	if due, wait := Debounce(c.Now(), s.edited, SearchDelay); due {
		s.filter.Query = s.search
	} else {
		c.After(wait)
	}
}

func (s *list) filterBar(c *ui.Context) {
	ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
		labels := make([]string, len(Statuses))
		for i, st := range Statuses {
			labels[i] = st.Label
		}
		ui.Segmented(c, &s.filter.Status, labels...).Label("状态")
		level := Levels[s.filter.Level].Label
		ll := make([]string, len(Levels))
		for i, l := range Levels {
			ll[i] = l.Label
		}
		if ui.Select(c, &level, ll).Label("级别").Width(130).Changed() {
			for i, l := range ll {
				if l == level {
					s.filter.Level = i
				}
			}
		}
		plat := Platforms[s.filter.Platform].Label
		pl := make([]string, len(Platforms))
		for i, p := range Platforms {
			pl[i] = p.Label
		}
		if ui.Select(c, &plat, pl).Label("平台").Width(112).Changed() {
			for i, l := range pl {
				if l == plat {
					s.filter.Platform = i
				}
			}
		}
		sort := Sorts[s.filter.Sort].Label
		sl := make([]string, len(Sorts))
		for i, so := range Sorts {
			sl[i] = so.Label
		}
		if ui.Select(c, &sort, sl).Label("排序").Width(110).Changed() {
			for i, l := range sl {
				if l == sort {
					s.filter.Sort = i
				}
			}
		}
		ui.Checkbox(c, &s.filter.UnhandledOnly, "只看未捕获")
	})
	ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
		if s.allProjects {
			opts := []string{"全部项目"}
			slugs := []string{""}
			curLabel := "全部项目"
			for _, p := range s.pc.Projects() {
				if p.Disabled {
					continue
				}
				lbl := p.Name
				if lbl == "" {
					lbl = p.Slug
				}
				opts = append(opts, lbl)
				slugs = append(slugs, p.Slug)
				if p.Slug == s.projectSlug {
					curLabel = lbl
				}
			}
			if ui.Select(c, &curLabel, opts).Label("项目").Width(148).Changed() {
				for i, l := range opts {
					if l == curLabel {
						s.projectSlug = slugs[i]
						break
					}
				}
			}
		}
		if ui.SearchField(c, &s.search).Placeholder("搜索标题、culprit、短 ID").Label("搜索 issue").Grow(1).MinWidth(180).Changed() {
			s.edited = c.Now()
		}
		ui.TextInput(c, &s.filter.Environment).Placeholder("环境").Label("环境").Width(132)
		ui.TextInput(c, &s.filter.Release).Placeholder("版本（release，完整串）").Label("版本").Width(200)
		if (s.filter.HasActive(s.search) || (s.allProjects && s.projectSlug != "")) && ui.Button(c, "重置筛选").Clicked() {
			s.filter = s.filter.Reset()
			s.search = ""
			s.projectSlug = ""
		}
	})
}

func (s *list) countLabel() string {
	n := fmt.Sprintf("%d 个", len(s.rows))
	if s.next != "" {
		n += "+"
	}
	return n
}

// actionBar acts on the checked rows (members) and the cursor row.
// Hidden when nothing is checked or selected so the table gets full height.
func (s *list) actionBar(c *ui.Context) {
	t := c.Theme()
	can := CanChange(s.pc)
	cur := s.current()
	n := 0
	if can {
		n = s.pickedCount()
	}
	if n == 0 && cur == nil && !s.busy {
		return
	}
	ui.Row(c).Gap(8).AlignItems(ui.Center).Wrap().Children(func() {
		if can && (n > 0 || s.busy) {
			if n > 0 {
				ui.Text(c, fmt.Sprintf("已选 %d 个", n)).FontSize(12).TextColor(t.TextMuted)
			}
			if ui.Button(c, "解决").Disabled(n == 0 || s.busy).Clicked() {
				s.bulk(Resolve)
			}
			if ui.Button(c, "忽略").Disabled(n == 0 || s.busy).Clicked() {
				s.bulk(Ignore)
			}
			if n > 0 && ui.Button(c, "清除勾选").Disabled(s.busy).Clicked() {
				clear(s.picked)
			}
			if s.busy {
				ui.Spinner(c)
			}
		}
		ui.Spacer(c)
		if cur != nil {
			ui.Text(c, cur.ShortID).FontSize(12).Font("monospace").TextColor(t.TextMuted)
			if ui.Button(c, "复制短 ID").Clicked() {
				s.pc.Copy(cur.ShortID)
				s.pc.Toast("已复制 " + cur.ShortID)
			}
			if ui.Button(c, "复制链接").Clicked() {
				link := api.IssueDeepLink(cur.ShortID)
				s.pc.Copy(link)
				s.pc.Toast("已复制 " + link)
			}
			if ui.PrimaryButton(c, "打开").Clicked() {
				s.openIssue(*cur)
			}
		}
	})
}

func (s *list) current() *api.Issue {
	if s.cursor >= 0 && s.cursor < len(s.rows) {
		return &s.rows[s.cursor]
	}
	return nil
}

func (s *list) pickedCount() int {
	n := 0
	for _, is := range s.rows {
		if s.picked[is.ID] {
			n++
		}
	}
	return n
}

// bulk changes the checked issues one PATCH at a time (the contract has
// no bulk endpoint), then reloads.
func (s *list) bulk(a Action) {
	var refs []string
	for _, is := range s.rows {
		if s.picked[is.ID] {
			refs = append(refs, is.ShortID)
		}
	}
	cl := s.pc.API()
	if cl == nil || len(refs) == 0 {
		return
	}
	s.busy = true
	ctx := s.pc.Context()
	go func() {
		var failed []string
		var firstErr error
		for _, ref := range refs {
			if _, err := cl.UpdateIssue(ctx, ref, Patch(a, "")); err != nil {
				failed = append(failed, ref)
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		s.pc.Post(func() {
			s.busy = false
			clear(s.picked)
			s.first.Refresh()
			verb := "已解决"
			if a == Ignore {
				verb = "已忽略"
			}
			if len(failed) == 0 {
				s.pc.Toast(fmt.Sprintf("%s %d 个", verb, len(refs)))
				return
			}
			s.pc.Toast(fmt.Sprintf("%s %d 个，%d 个失败（%s）：%s", verb, len(refs)-len(failed), len(failed),
				strings.Join(failed, "、"), conn.Message(firstErr)))
		})
	}()
}

// loadMore asks for the next cursor page when the table shows its end.
func (s *list) loadMore() {
	if s.more || s.next == "" {
		return
	}
	cl := s.pc.API()
	if cl == nil {
		return
	}
	s.more = true
	gen, req := s.gen, s.request(s.next)
	go func() {
		r, err := cl.Issues(s.pc.Context(), req)
		s.pc.Post(func() {
			if gen != s.gen {
				return
			}
			s.more = false
			if err != nil {
				s.pc.Toast("加载更多失败：" + conn.Message(err))
				return
			}
			s.rows = append(s.rows, r.Issues...)
			s.next = r.NextCursor
		})
	}()
}

const mono = "monospace"

func (s *list) columns() []ui.TableColumn {
	verWidth := float32(126)
	if s.allProjects {
		verWidth = 88
	}
	cols := []ui.TableColumn{
		{Title: "ID", Width: 90, MinWidth: 74},
		{Title: "标题", MinWidth: 250},
		{Title: "平台", Width: 88, MinWidth: 76},
		{Title: "级别", Width: 68, MinWidth: 56},
		{Title: "状态", Width: 84, MinWidth: 72},
		{Title: "次数", Width: 50, MinWidth: 42, Align: ui.End},
		{Title: "用户", Width: 46, MinWidth: 38, Align: ui.End},
		{Title: "最近", Width: 72, MinWidth: 60},
		{Title: "版本", Width: verWidth, MinWidth: 76},
	}
	if s.allProjects {
		cols = append([]ui.TableColumn{{Title: "项目", Width: 124, MinWidth: 96}}, cols...)
	}
	if CanChange(s.pc) {
		cols = append([]ui.TableColumn{{Title: "", ID: "pick", Width: 30, Fixed: true}}, cols...)
	}
	return cols
}

func (s *list) tableView(c *ui.Context) {
	t := c.Theme()
	now := c.Now()
	tz := s.pc.TZ()
	can := CanChange(s.pc)
	projects := s.pc.Projects()
	s.table.Selected = &s.cursor
	cols := s.columns()
	tbl := ui.Table(c, &s.table, cols, len(s.rows), func(row, col int) {
		is := s.rows[row]
		if can {
			if col == 0 {
				on := s.picked[is.ID]
				if ui.Checkbox(c, &on, "").Label("勾选 " + is.ShortID).Changed() {
					s.picked[is.ID] = on
				}
				return
			}
			col--
		}
		muted := t.TextMuted
		if row == s.cursor {
			muted = t.AccentText
		}
		if s.allProjects {
			if col == 0 {
				proj, name := ProjectForIssue(is.Project, projects)
				cell := ui.Row(c).Gap(6).AlignItems(ui.Center).Grow(1).MinWidth(0).Cursor(ui.CursorPointer).Tooltip(is.Project)
				cell.Children(func() {
					kit.ProjectAvatar(c, proj, s.pc.ProjectIcon(is.Project), 18)
					ui.Text(c, name).SingleLine().FontSize(12).FontWeight(500).MinWidth(0)
				})
				if cell.Clicked() {
					s.openIssue(is)
				}
				return
			}
			col--
		}
		cell := ui.Column(c).Grow(1).MinWidth(0).Cursor(ui.CursorPointer)
		if col == 5 || col == 6 {
			cell.AlignItems(ui.End)
		} else {
			cell.AlignItems(ui.Start)
		}
		cell.Children(func() {
			switch col {
			case 0:
				ui.Text(c, is.ShortID).SingleLine().FontSize(12).FontFeatures(style.Tnum).TextColor(muted)
			case 1:
				ui.Text(c, is.Title).SingleLine().MaxLines(1).FontWeight(550)
				if is.Culprit != "" {
					ui.Text(c, is.Culprit).SingleLine().MaxLines(1).FontSize(11).Font(mono).TextColor(muted)
				}
			case 2:
				if is.Platform == "" {
					ui.Text(c, "—").SingleLine().FontSize(12).TextColor(muted)
				} else {
					pm := kit.LookupPlatform(is.Platform)
					ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
						ui.Icon(c, pm.Icon).Size(kit.IconSM, kit.IconSM).TextColor(muted).Shrink(0)
						ui.Text(c, pm.Label).SingleLine().FontSize(12)
					})
				}
			case 3:
				PillOn(c, string(is.Level), LevelTone(is.Level), row == s.cursor)
			case 4:
				label, tone := Badge(is)
				PillOn(c, label, tone, row == s.cursor)
			case 5:
				ui.Text(c, widgets.FormatInt(float64(is.Count))).SingleLine().FontFeatures(style.Tnum)
			case 6:
				ui.Text(c, widgets.FormatInt(float64(is.UserCount))).SingleLine().FontFeatures(style.Tnum)
			case 7:
				ui.Text(c, RelTime(now, is.LastSeenMs, tz)).SingleLine().FontSize(12).TextColor(muted).Tooltip(time.UnixMilli(is.LastSeenMs).In(tz).Format("2006-01-02 15:04:05"))
			case 8:
				span := ReleaseSpan(is.FirstRelease, is.LastRelease)
				shown := span
				if s.allProjects && is.LastRelease != "" {
					shown = ShortRelease(is.LastRelease)
				}
				tip := span
				if is.FirstRelease != "" && is.LastRelease != "" && is.FirstRelease != is.LastRelease {
					tip = is.FirstRelease + " → " + is.LastRelease
				} else if is.LastRelease != "" {
					tip = is.LastRelease
				} else if is.FirstRelease != "" {
					tip = is.FirstRelease
				}
				ui.Text(c, shown).SingleLine().MaxLines(1).FontSize(12).TextColor(muted).Tooltip(tip)
			}
		})
		if cell.Clicked() {
			s.openIssue(is)
		}
	}).Grow(1).Label("issue 列表")
	if tbl.Submitted() {
		if cur := s.current(); cur != nil {
			s.openIssue(*cur)
		}
	}
	if s.next != "" && len(s.rows) > 0 {
		if _, last := s.table.Visible(); last >= len(s.rows)-1 {
			s.loadMore()
		}
	}
	if s.more {
		ui.Row(c).Gap(8).Center().Children(func() {
			ui.Spinner(c)
			ui.Text(c, "正在加载更多…").FontSize(12).TextColor(t.TextMuted)
		})
	}
}

// ToneColor is a tone's high-contrast ink color in the current theme.
func ToneColor(c *ui.Context, tone Tone) ui.Color {
	t := c.Theme()
	switch tone {
	case ToneDanger:
		return t.Danger
	case ToneWarning:
		return t.Warning
	case ToneSuccess:
		return t.Success
	case ToneMuted:
		return t.TextMuted
	}
	return style.AccentInkOf(t)
}

func toneColors(c *ui.Context, tone Tone) (fg, bg ui.Color) {
	t := c.Theme()
	switch tone {
	case ToneDanger:
		return t.Danger, style.DangerSubtleOf(t)
	case ToneWarning:
		return t.Warning, style.WarningSubtleOf(t)
	case ToneSuccess:
		return t.Success, style.SuccessSubtleOf(t)
	case ToneMuted:
		return t.TextMuted, style.MutedSubtleOf(t)
	}
	return style.AccentInkOf(t), style.AccentSubtleOf(t)
}

// Pill is a small rounded badge in a tone.
func Pill(c *ui.Context, label string, tone Tone) ui.Element { return PillOn(c, label, tone, false) }

// PillOn is a Pill on a selected table row: in the accent's text color,
// which every tone lacks contrast against.
func PillOn(c *ui.Context, label string, tone Tone, selected bool) ui.Element {
	fg, bg := toneColors(c, tone)
	if selected {
		fg = c.Theme().AccentText
		bg = fg.Alpha(0.18)
	}
	return ui.Row(c).Gap(5).Padding(2, 7).Radius(style.RadiusChip).AlignItems(ui.Center).Background(bg).Shrink(0).Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(fg)
		ui.Text(c, label).NoWrap().FontSize(11).FontWeight(600).TextColor(fg)
	})
}
