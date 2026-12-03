package app

import (
	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/pages/settings"
	"github.com/xcc3641/hachi/console/internal/style"
)

// switcherState is the server switcher's drop-down and its 添加服务器
// dialog.
type switcherState struct {
	open bool

	adding    bool
	addAddr   string
	addName   string
	addErr    string
	addPrimed bool
}

// serverSwitcher is the top bar's server drop-down: the current server's
// status dot, name and env badge; open, every server with its address
// and state, then 添加服务器… and 管理….
func (a *App) serverSwitcher(c *ui.Context) {
	t := c.Theme()
	it := a.cur.item()
	if it == nil {
		return
	}
	_, dot := kit.StateLabel(t, a.cur.conn.Status().State)
	btn := ui.Button(c, "").Label("服务器 " + it.Name).Tooltip(it.Host()).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			kit.Dot(c, dot)
			ui.Text(c, it.Name).FontSize(13).FontWeight(500).SingleLine().MaxWidth(140)
			kit.EnvBadgeFor(c, it.Name, it.Env)
			kit.Chevron(c, a.switcher.open)
		})
	})
	if btn.Clicked() {
		next := !a.switcher.open
		a.closePopovers()
		a.switcher.open = next
	}
	kit.Popover(c, btn, &a.switcher.open, func() {
		pt := c.Theme()
		ui.Column(c).Width(324).Gap(2).Children(func() {
			ui.Scroll(c).MaxHeight(300).Shrink(1).Children(func() {
				ui.Column(c).Gap(2).Children(func() {
					for _, srv := range a.cfg.Servers {
						s := a.sess[srv.ID]
						if s == nil {
							continue
						}
						label, color := kit.StateLabel(pt, s.conn.Status().State)
						id := srv.ID
						row := ui.Row(c.Key("srv-"+id)).Gap(10).MinHeight(40).Padding(7, 10).Radius(style.RadiusChip).AlignItems(ui.Center).Cursor(ui.CursorPointer).
							Transition(style.TransitionHover())
						if s == a.cur {
							row.Background(pt.SurfaceHover)
						} else if row.Hovered() {
							row.Background(pt.SurfaceHover.Alpha(0.6))
						}
						row.Label(srv.Name + " " + srv.Host()).Role(ui.RoleButton).OnClick(func() { a.Switch(id) }).Children(func() {
							kit.Dot(c, color)
							ui.Column(c).Gap(2).Grow(1).MinWidth(0).Children(func() {
								ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
									ui.Text(c, srv.Name).FontSize(13).FontWeight(600).SingleLine()
									kit.EnvBadgeFor(c, srv.Name, srv.Env)
								})
								ui.Text(c, srv.Host()+" · "+label).FontSize(11).Font("monospace").TextColor(pt.TextMuted).SingleLine()
							})
							if s == a.cur {
								ui.Icon(c, kit.IconCheck).Size(kit.IconSM, kit.IconSM).TextColor(style.AccentInkOf(pt))
							}
						})
					}
				})
			})
			ui.Box(c).Height(1).Background(style.Hairline(pt)).Margin(4, 0)
			ui.Row(c).Gap(8).Children(func() {
				if ui.Button(c, "添加服务器…").Clicked() {
					a.switcher.open = false
					a.switcher.adding, a.switcher.addPrimed = true, false
				}
				ui.Spacer(c)
				if ui.Button(c, "管理…").Clicked() {
					a.switcher.open = false
					settings.ShowConnections()
					if a.cur.conn.Status().State.Paired() && !a.cur.repair {
						a.cur.Go("/settings")
					}
				}
			})
		})
	})
}

// addDialog asks for a new server's address and name; adding switches to
// it, and its pair page shows.
func (a *App) addDialog(c *ui.Context) {
	sw := &a.switcher
	if !sw.adding {
		return
	}
	if !sw.addPrimed {
		sw.addAddr, sw.addName, sw.addErr, sw.addPrimed = conn.DefaultServer, "", "", true
	}
	t := c.Theme()
	submit := func() {
		if err := (serversAPI{a}).Add(sw.addAddr, sw.addName); err != nil {
			sw.addErr = err.Error()
			return
		}
		sw.adding = false
	}
	kit.Modal(c, &sw.adding, func() {
		ui.Column(c).Width(440).Gap(14).Children(func() {
			ui.Text(c, "添加服务器").Bold().FontSize(15)
			ui.Text(c, "加进列表后到它的配对页填配对码；别的服务器保持连接。").FontSize(12).TextColor(t.TextMuted)
			ui.Form(c, func() {
				ui.Field(c, "地址", func() {
					if ui.TextInput(c, &sw.addAddr).Placeholder(conn.DefaultServer).Changed() {
						sw.addErr = ""
					}
				}).Description("本机开发实例是 http://127.0.0.1:18100")
				ui.Field(c, "名称", func() {
					in := ui.TextInput(c, &sw.addName).Placeholder("不填 = 主机名")
					if in.Submitted() {
						submit()
					}
				})
			})
			if sw.addErr != "" {
				ui.Text(c, sw.addErr).FontSize(12).TextColor(t.Danger).Role(ui.RoleAlert)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					sw.adding = false
				}
				if ui.PrimaryButton(c, "添加").Clicked() {
					submit()
				}
			})
		})
	})
}
