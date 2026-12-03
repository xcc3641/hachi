package kit

import (
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
)

// RangePicker is the top bar's time range: the presets in a segmented
// control, and two date fields for 自定义. It reports a change.
func RangePicker(c *ui.Context, r *nav.TimeRange, now time.Time) bool {
	idx := 1
	for i, p := range nav.Presets {
		if p == r.Preset {
			idx = i
		}
	}
	labels := make([]string, len(nav.Presets))
	for i, p := range nav.Presets {
		labels[i] = p.Label()
	}
	changed := false
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		if r.Preset == nav.Custom {
			ui.Row(c.Key("custom-range")).Gap(8).AlignItems(ui.Center).Transition(style.TransitionReveal()).Children(func() {
				if ui.DateInput(c, &r.From).Label("开始日期").Changed() {
					changed = true
				}
				ui.Text(c, "–").TextColor(c.Theme().TextMuted)
				if ui.DateInput(c, &r.To).Label("结束日期").Changed() {
					changed = true
				}
			})
		}
		if ui.Segmented(c, &idx, labels...).Label("时间范围").Changed() {
			p := nav.Presets[idx]
			if p == nav.Custom && r.From.IsZero() {
				day := now.Truncate(24 * time.Hour)
				r.From, r.To = day.AddDate(0, 0, -6), day
			}
			r.Preset = p
			changed = true
		}
	})
	return changed
}

// ProjectLabel is how a project is named in the switcher.
func ProjectLabel(p api.Project) string {
	if p.Name == "" || p.Name == p.Slug {
		return p.Slug
	}
	return p.Name + " · " + p.Slug
}

// sourcesLabel is a project's sources in a word: App · Web, App, Web.
func sourcesLabel(p api.Project) string {
	out := ""
	for _, src := range p.Sources {
		if out != "" {
			out += " · "
		}
		out += nav.SourceLabel(src)
	}
	if out == "" {
		out = "App"
	}
	return out
}

// ProjectSwitcher is the sidebar's current project: its icon, name and
// sources on a full-width button; open, every project with its icon and
// a star that stars it (starred / star). It chooses a slug into *slug and
// reports a change.
func ProjectSwitcher(c *ui.Context, projects []api.Project, slug *string, open *bool, icon func(string) ui.ImageSource,
	starred func(string) bool, star func(string, bool)) bool {
	t := c.Theme()
	if len(projects) == 0 {
		ui.Text(c, "没有项目").FontSize(style.SizeSmall).TextColor(t.TextMuted).Padding(8, 10)
		return false
	}
	cur := projects[0]
	for _, p := range projects {
		if p.Slug == *slug {
			cur = p
		}
	}
	btn := ui.ButtonBase(c).Label("项目").Padding(6, 8).Gap(10).AlignItems(ui.Center).Justify(ui.Start).Radius(style.RadiusControl).
		Background(t.Background).Border(1, style.Hairline(t)).Shadow(0, 1, 2, 0, style.ShadowControl).
		Transition(style.TransitionHover())
	if btn.Hovered() || *open {
		btn.Background(t.SurfaceHover)
	}
	btn.Children(func() {
		ProjectAvatar(c, cur, icon(cur.Slug), 28)
		ui.Column(c).Gap(1).Grow(1).MinWidth(0).Children(func() {
			ui.Text(c, projectName(cur)).FontSize(style.SizeBody).FontWeight(600).SingleLine()
			ui.Text(c, sourcesLabel(cur)).FontSize(style.SizeTiny).TextColor(t.TextMuted).SingleLine()
		})
		ui.Icon(c, IconUpDown).Size(14, 14).TextColor(t.TextMuted)
	})
	if btn.Clicked() {
		*open = !*open
	}
	changed := false
	Popover(c, btn, open, func() {
		pt := c.Theme()
		ui.Column(c).Width(304).Gap(2).Children(func() {
			ui.Text(c, "项目").FontSize(style.SizeTiny).FontWeight(600).TextColor(pt.TextMuted).Padding(2, 8, 6, 8)
			ui.Scroll(c).MaxHeight(340).Shrink(1).Children(func() {
				ui.Column(c).Gap(2).Children(func() {
					for _, p := range projects {
						slugP := p.Slug
						ui.Row(c.Key("proj-" + slugP)).Gap(4).AlignItems(ui.Center).Children(func() {
							row := ui.ButtonBase(c).Label(ProjectLabel(p)).MinHeight(34).Padding(6, 8).Gap(10).
								AlignItems(ui.Center).Justify(ui.Start).Radius(style.RadiusChip).
								Grow(1).MinWidth(0).Transition(style.TransitionHover())
							if slugP == cur.Slug {
								row.Background(pt.Surface)
							}
							if row.Pressed() {
								row.Background(pt.SurfacePressed)
							} else if row.Hovered() {
								row.Background(pt.SurfaceHover)
							}
							row.Children(func() {
								ProjectAvatar(c, p, icon(slugP), 22)
								ui.Text(c, projectName(p)).FontSize(style.SizeBody).SingleLine().Grow(1).MinWidth(0)
								ui.Text(c, p.Slug).FontSize(style.SizeTiny).TextColor(pt.TextMuted).SingleLine()
								if slugP == cur.Slug {
									ui.Icon(c, IconCheck).Size(14, 14).TextColor(style.AccentInkOf(pt))
								} else {
									ui.Box(c).Size(14, 14)
								}
							})
							if row.Clicked() {
								*open = false
								if slugP != *slug {
									*slug = slugP
									changed = true
								}
							}
							if on := starred(slugP); StarButton(c, on, slugP) {
								star(slugP, !on)
							}
						})
					}
				})
			})
		})
	})
	return changed
}

// projectName is a project's display name: its name, else its slug.
func projectName(p api.Project) string {
	if p.Name == "" {
		return p.Slug
	}
	return p.Name
}
