package settings

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

type formFrom struct {
	slug   string
	geo    bool
	ev, cr int
}

type projectsTab struct {
	s    *state
	list kit.Resource[[]api.Project]
	keys kit.Resource[[]api.IngestKey]
	sel  string // the project shown below the list
	// showDisabled lists the disabled projects too (the <app>-web ones
	// merged into their App, D33); hidden by default.
	showDisabled bool

	// 新建项目
	creating                   bool
	newSlug, newName, newShort string

	// the selected project's settings, as edited, and what they were
	// loaded from (a change on the server, or 还原, loads them again)
	loaded         formFrom
	geo            bool
	evDays, crDays float64

	// 新建 key
	keying  bool
	keyName string
}

func (p *projectsTab) init(s *state) {
	p.s = s
	p.list = kit.Resource[[]api.Project]{
		EmptyText: "还没有项目",
		Empty:     func(v []api.Project) bool { return len(v) == 0 },
		Fetch: func(ctx context.Context, cl *client.Client) ([]api.Project, error) {
			r, err := cl.Projects(ctx)
			if err != nil {
				return nil, err
			}
			return r.Projects, nil
		},
	}
	p.keys = kit.Resource[[]api.IngestKey]{
		EmptyText: "这个项目还没有 ingest key",
		Empty:     func(v []api.IngestKey) bool { return len(v) == 0 },
		Fetch: func(ctx context.Context, cl *client.Client) ([]api.IngestKey, error) {
			r, err := cl.Keys(ctx, api.KeyListRequest{Project: p.sel, Kind: "all"})
			if err != nil {
				return nil, err
			}
			return r.Keys, nil
		},
	}
}

// selected is the project shown in detail: the chosen one, else the
// shell's current one, else the first.
func (p *projectsTab) selected(list []api.Project) *api.Project {
	if p.sel == "" {
		if cur := p.s.pc.Project(); cur != nil {
			p.sel = cur.Slug
		}
	}
	for i := range list {
		if list[i].Slug == p.sel {
			return &list[i]
		}
	}
	if len(list) == 0 {
		return nil
	}
	p.sel = list[0].Slug
	return &list[0]
}

var projectCols = []string{"", "项目", "来源", "短 ID 前缀", "创建时间", ""}
var projectWidths = []float32{36, 0, 90, 120, 130, 68}

func (p *projectsTab) view(c *ui.Context) {
	s, pc := p.s, p.s.pc
	p.list.Use(c, pc)
	admin := s.admin()
	kit.ScrollPage(c, func() {
		kit.Card(c, func() {
			list, _ := p.list.Value()
			off := disabledCount(list)
			header(c, "项目", func() {
				if off > 0 {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, fmt.Sprintf("显示已停用（%d）", off)).FontSize(12).TextColor(c.Theme().TextMuted)
						ui.Switch(c, &p.showDisabled).Label("显示已停用的项目")
					})
				}
				if admin && ui.Button(c, "新建项目").Clicked() {
					p.creating, p.newSlug, p.newName, p.newShort = true, "", "", ""
				}
			})
			p.list.View(c, func(list []api.Project) {
				sel := p.selected(list)
				headRow(c, projectCols, projectWidths)
				for _, pr := range list {
					if pr.Disabled && !p.showDisabled && (sel == nil || pr.Slug != sel.Slug) {
						continue
					}
					row(c, "project-"+pr.Slug, pr.Disabled, func() {
						ui.Row(c).Width(projectWidths[0]).Shrink(0).AlignItems(ui.Center).Children(func() {
							on := slices.Contains(pc.Starred(), pr.Slug)
							if kit.StarButton(c, on, pr.Slug) {
								pc.SetStarred(pr.Slug, !on)
							}
						})
						ui.Row(c).Gap(12).AlignItems(ui.Center).Grow(1).Basis(0).MinWidth(0).Children(func() {
							kit.ProjectAvatar(c, pr, pc.ProjectIcon(pr.Slug), 30)
							ui.Column(c).Gap(2).MinWidth(0).Children(func() {
								name := pr.Name
								if name == "" {
									name = pr.Slug
								}
								ui.Text(c, name).FontSize(13).FontWeight(550).SingleLine()
								ui.Text(c, pr.Slug).FontSize(11).TextColor(c.Theme().TextMuted).SingleLine().Selectable()
							})
						})
						cell(c, projectWidths[2], sourcesText(pr), true)
						mono(c, projectWidths[3], pr.ShortPrefix+"-")
						cell(c, projectWidths[4], when(pr.CreatedMs, pc.TZ()), true)
						ui.Row(c).Width(projectWidths[5]).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Children(func() {
							if sel != nil && pr.Slug == sel.Slug {
								tag(c, "查看中", style.AccentInkOf(c.Theme()))
							} else if ui.Button(c, "查看").Label("查看 " + pr.Slug).Clicked() {
								p.sel = pr.Slug
							}
						})
					})
				}
			})
		}).Label("项目列表")
		list, _ := p.list.Value()
		if sel := p.selected(list); sel != nil {
			p.detail(c, *sel, admin)
			p.sourceCards(c, *sel, admin)
		}
	})
	p.createDialog(c)
	p.keyDialog(c)
}

// disabledCount is how many projects of list are disabled.
func disabledCount(list []api.Project) int {
	n := 0
	for _, pr := range list {
		if pr.Disabled {
			n++
		}
	}
	return n
}

// sourcesText is a project's sources in the list: App · Web.
func sourcesText(pr api.Project) string {
	out := ""
	for _, src := range pr.Sources {
		if out != "" {
			out += " · "
		}
		out += nav.SourceLabel(src)
	}
	if out == "" {
		return "App"
	}
	return out
}

// dsn is the project's DSN: the server's, else made from its parts.
func dsn(pr api.Project, server string) string {
	if pr.DSN != "" {
		return pr.DSN
	}
	if pr.DSNPublicKey == "" {
		return ""
	}
	return fmt.Sprintf("https://%s@%s/%s", pr.DSNPublicKey, conn.HostOf(server), pr.SentryProject)
}

func (p *projectsTab) detail(c *ui.Context, pr api.Project, admin bool) {
	s, pc := p.s, p.s.pc
	t := c.Theme()
	if from := (formFrom{pr.Slug, pr.Settings.GeoEnabled, pr.Settings.EventRetentionDays, pr.Settings.CrashRetentionDays}); from != p.loaded {
		p.loaded = from
		p.geo = pr.Settings.GeoEnabled
		p.evDays = float64(pr.Settings.EventRetentionDays)
		p.crDays = float64(pr.Settings.CrashRetentionDays)
	}
	kit.Card(c, func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			kit.ProjectAvatar(c, pr, pc.ProjectIcon(pr.Slug), 36)
			ui.Column(c).Gap(2).Grow(1).Children(func() {
				ui.Text(c, kit.ProjectLabel(pr)).FontSize(15).FontWeight(650)
				ui.Text(c, sourcesText(pr)).FontSize(12).TextColor(t.TextMuted)
			})
		})
		kit.KeyValue(c, "短 ID", pr.ShortPrefix+"-<编号>")
		kit.KeyValue(c, "Sentry 项目", pr.SentryProject)
		ui.Box(c).Height(1).Background(style.Hairline(t))
		ui.Text(c, "设置").FontWeight(600)
		ui.Form(c, func() {
			ui.Field(c, "记录国家/地区（geo）", func() { ui.Switch(c, &p.geo).Disabled(!admin) })
			ui.Field(c, "分析事件保留（天）", func() {
				ui.NumberInput(c, &p.evDays, 1, 3650, 1).Width(140).Disabled(!admin)
			})
			ui.Field(c, "崩溃事件保留（天）", func() {
				ui.NumberInput(c, &p.crDays, 1, 3650, 1).Width(140).Disabled(!admin)
			})
		})
		changed := p.geo != pr.Settings.GeoEnabled || int(p.evDays) != pr.Settings.EventRetentionDays || int(p.crDays) != pr.Settings.CrashRetentionDays
		if admin {
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "还原").Disabled(!changed || s.busy).Clicked() {
					p.loaded = formFrom{}
				}
				if ui.PrimaryButton(c, "保存设置").Disabled(!changed || s.busy).Clicked() {
					geo, ev, cr := p.geo, int(p.evDays), int(p.crDays)
					slug := pr.Slug
					s.run(func(ctx context.Context, cl *client.Client) error {
						_, err := cl.UpdateProject(ctx, slug, api.ProjectPatch{GeoEnabled: &geo, EventRetentionDays: &ev, CrashRetentionDays: &cr})
						return err
					}, func() {
						p.list.Refresh()
						pc.Toast("已保存 " + slug + " 的设置")
					})
				}
			})
		} else {
			ui.Text(c, "改设置需要 admin 设备").FontSize(12).TextColor(t.TextMuted)
		}
	}).Label("项目详情")
}

var keyCols = []string{"名称", "类型", "key", "状态", "创建", "最后使用", ""}
var keyWidths = []float32{128, 84, 0, 48, 128, 80, 132}

// kindLabel is a key kind in the table.
func kindLabel(kind string) string {
	switch kind {
	case api.KeyKindSentry:
		return "DSN"
	case api.KeyKindUmami:
		return "网站 id"
	}
	return "分析"
}

// sourceCards is one card per source of the project (D33): App with its
// DSN and analytics keys, Web with its website ids. Keys need an admin
// device; the DSN shows to everyone.
func (p *projectsTab) sourceCards(c *ui.Context, pr api.Project, admin bool) {
	pc := p.s.pc
	t := c.Theme()
	if admin {
		p.keys.Use(c, pc, pr.Slug)
	}
	all, _ := p.keys.Value()
	d := dsn(pr, pc.Conn().Status().Server)
	for _, src := range api.Sources {
		var keys []api.IngestKey
		for _, k := range all {
			if k.Project == pr.Slug && k.Source == src {
				keys = append(keys, k)
			}
		}
		if !slices.Contains(pr.Sources, src) && len(keys) == 0 && (src != api.SourceApp || d == "") {
			continue
		}
		kit.Card(c.Key("source-"+string(src)), func() {
			header(c, "来源 · "+nav.SourceLabel(src), func() {
				if admin && src == api.SourceApp && ui.Button(c, "新建分析 key").Clicked() {
					p.keying, p.keyName = true, ""
				}
			})
			switch src {
			case api.SourceApp:
				ui.Text(c, "App 的崩溃走 DSN，分析事件走分析 key（hachi_flutter）；本来就公开，明文显示。").FontSize(12).TextColor(t.TextMuted)
				if d != "" {
					ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "DSN").Width(96).FontSize(12).TextColor(t.TextMuted)
						ui.Text(c, d).Font("monospace").FontSize(12).Selectable().Grow(1).MinWidth(0)
						copyButton(c, pc, "复制 DSN", d, " DSN")
					})
				}
			case api.SourceWeb:
				ui.Text(c, "网站的 data-website-id（Umami 原值），script.js 发到 /api/send。").FontSize(12).TextColor(t.TextMuted)
			}
			if !admin {
				ui.Text(c, "key 列表需要 admin 设备").FontSize(12).TextColor(t.TextMuted)
				return
			}
			if len(keys) > 0 {
				p.keyTable(c, keys)
			}
		}).Label("来源 " + nav.SourceLabel(src))
	}
}

func (p *projectsTab) keyTable(c *ui.Context, keys []api.IngestKey) {
	s, pc := p.s, p.s.pc
	now := c.Now()
	headRow(c, keyCols, keyWidths)
	for _, k := range keys {
		row(c, fmt.Sprint("key-", k.ID), k.Disabled, func() {
			cell(c, keyWidths[0], k.Name, false)
			kind := kindLabel(k.Kind)
			if k.Variant != "" {
				kind += " · " + k.Variant
			}
			cell(c, keyWidths[1], kind, true)
			mono(c, keyWidths[2], k.Key)
			if k.Disabled {
				cell(c, keyWidths[3], "停用", true)
			} else {
				cell(c, keyWidths[3], "启用", false)
			}
			cell(c, keyWidths[4], when(k.CreatedMs, pc.TZ()), true)
			cell(c, keyWidths[5], ago(k.LastUsedMs, now), true)
			ui.Row(c).Width(keyWidths[6]).Shrink(0).Gap(6).Justify(ui.End).AlignItems(ui.Center).Children(func() {
				copyButton(c, pc, "复制", k.Key, " key")
				label := "停用"
				if k.Disabled {
					label = "启用"
				}
				if ui.Button(c, label).Label(label + " " + k.Name).Disabled(s.busy).Clicked() {
					id, off := k.ID, !k.Disabled
					s.run(func(ctx context.Context, cl *client.Client) error {
						_, err := cl.UpdateKey(ctx, id, api.KeyPatch{Disabled: &off})
						return err
					}, func() { p.keys.Refresh(); p.list.Refresh() })
				}
			})
		})
	}
}

func (p *projectsTab) createDialog(c *ui.Context) {
	s, pc := p.s, p.s.pc
	kit.Modal(c, &p.creating, func() {
		ui.Column(c).Width(420).Gap(12).Children(func() {
			ui.Text(c, "新建项目").FontWeight(650).FontSize(16)
			short := strings.ToUpper(strings.TrimSpace(p.newShort))
			ui.Form(c, func() {
				ui.Field(c, "slug", func() { ui.TextInput(c, &p.newSlug).Placeholder("clipapp").AutoFocus() })
				ui.Field(c, "名称", func() { ui.TextInput(c, &p.newName).Placeholder("Clipapp") })
				ui.Field(c, "短 ID 前缀", func() { ui.TextInput(c, &p.newShort).Placeholder("CLIPAPP") }).
					Description("issue 短 ID 的前缀，大写字母开头；建好不能改")
			})
			ok := strings.TrimSpace(p.newSlug) != "" && short != ""
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					p.creating = false
				}
				if ui.PrimaryButton(c, "创建").Disabled(!ok || s.busy).Clicked() {
					req := api.ProjectCreate{Slug: strings.TrimSpace(p.newSlug), Name: strings.TrimSpace(p.newName), ShortPrefix: short}
					if req.Name == "" {
						req.Name = req.Slug
					}
					s.run(func(ctx context.Context, cl *client.Client) error {
						_, err := cl.CreateProject(ctx, req)
						return err
					}, func() {
						p.creating = false
						p.sel = req.Slug
						p.list.Refresh()
						pc.Toast("已创建项目 " + req.Slug + "；顶栏的项目列表点「刷新」后出现")
					})
				}
			})
		})
	})
}

func (p *projectsTab) keyDialog(c *ui.Context) {
	s, pc := p.s, p.s.pc
	kit.Modal(c, &p.keying, func() {
		ui.Column(c).Width(380).Gap(12).Children(func() {
			ui.Text(c, "新建 ingest key · "+p.sel).FontWeight(650).FontSize(16)
			ui.Field(c, "名称", func() { ui.TextInput(c, &p.keyName).Placeholder("ios-prod").AutoFocus() })
			name := strings.TrimSpace(p.keyName)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					p.keying = false
				}
				if ui.PrimaryButton(c, "创建 key").Disabled(name == "" || s.busy).Clicked() {
					req := api.KeyCreate{Project: p.sel, Name: name}
					s.run(func(ctx context.Context, cl *client.Client) error {
						_, err := cl.CreateKey(ctx, req)
						return err
					}, func() {
						p.keying = false
						p.keys.Refresh()
						pc.Toast("已新建 key " + name)
					})
				}
			})
		})
	})
}
