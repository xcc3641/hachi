package settings

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/buildinfo"
	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/servers"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
)

// aboutTab is the connection: the servers (rename, env, notifications,
// pair again, delete, add), the current server and its version, this
// device, the system notifications, and 断开连接.
type aboutTab struct {
	disconnecting bool

	renaming bool
	renameID string
	newName  string
	renErr   string

	deleting bool
	delSrv   nav.ServerView

	adding  bool
	addAddr string
	addName string
	addErr  string
}

var envLabels = []string{servers.Local.Label(), servers.Production.Label()}

func (a *aboutTab) view(c *ui.Context, s *state) {
	pc := s.pc
	t := c.Theme()
	st := pc.Conn().Status()
	kit.ScrollPage(c, func() {
		a.serverList(c, s)
		kit.Card(c, func() {
			ui.Text(c, "当前服务器："+pc.Servers().Current().Name).Bold()
			kit.KeyValue(c, "地址", st.Server)
			if v := pc.Server(); v != nil {
				kit.KeyValue(c, "版本", buildinfo.ServerLabel(v))
				kit.KeyValue(c, "默认时区", v.TZ)
			} else {
				kit.KeyValue(c, "版本", "—")
			}
		}).Label("服务器")
		kit.Card(c, func() {
			ui.Text(c, "这台设备").Bold()
			if me := pc.Me(); me != nil {
				kit.KeyValue(c, "名称", me.Name)
				kit.KeyValue(c, "角色", RoleLabel(me.Role))
				kit.KeyValue(c, "项目范围", scope(me.Projects))
			}
		}).Label("这台设备")
		bi := buildinfo.Current()
		srv := pc.Server()
		kit.Card(c, func() {
			header(c, "关于", func() {
				copyButton(c, pc, "复制版本信息", bi.CopyText(srv, nil), "版本信息")
			})
			kit.KeyValue(c, "控制台", bi.AppLabel())
			if bt := bi.BuildTimeDisplay(nil); bt != "" {
				kit.KeyValue(c, "构建时间", bt)
			}
			kit.KeyValue(c, "服务器", buildinfo.ServerLabel(srv))
		}).Label("关于")
		if GetThemeMode != nil && SetThemeMode != nil {
			kit.Card(c, func() {
				ui.Text(c, "外观").Bold()
				modes := []style.ThemeMode{style.ThemeLight, style.ThemeDark, style.ThemeSystem}
				labels := []string{"浅色（暖瓷）", "深色（石墨）", "跟随系统"}
				cur := GetThemeMode()
				idx := 0
				for i, m := range modes {
					if m == cur {
						idx = i
						break
					}
				}
				ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
					if ui.Segmented(c, &idx, labels...).Label("外观模式").Changed() {
						SetThemeMode(modes[idx])
					}
					ui.Text(c, "快捷键 ⌘⇧D 或在 ⌘K 里搜索「外观」").FontSize(12).TextColor(t.TextMuted)
				})
			}).Label("外观")
		}
		if Notifier != nil {
			kit.Card(c, func() {
				ui.Text(c, "系统通知").Bold()
				p := Notifier.Prefs()
				was := p
				ui.Form(c, func() {
					ui.Field(c, "新 issue 和回归时通知", func() { ui.Switch(c, &p.Enabled) })
					ui.Field(c, "只通知 error 及以上", func() { ui.Switch(c, &p.ErrorOnly).Disabled(!p.Enabled) })
				})
				if p != was {
					Notifier.SetPrefs(p)
				}
				ui.Text(c, "App 开着时每分钟查一次所有已连接的服务器，通知里标出来自哪台；每台在上面的列表里单独开关（默认线上开、本地关）。点通知切到那台并打开 issue。首次连接不补发以前的。").FontSize(12).TextColor(t.TextMuted)
			}).Label("系统通知")
		}
		kit.Card(c, func() {
			ui.Text(c, "连接").Bold()
			msg := "断开后要重新配对才能再连；别的服务器不受影响。"
			if s.admin() {
				msg = "断开会在服务端吊销这台设备，之后要新的配对码才能再连；别的服务器不受影响。"
			}
			ui.Text(c, msg).FontSize(12).TextColor(t.TextMuted)
			ui.Row(c).Children(func() {
				if ui.Button(c, "断开连接").Clicked() {
					a.disconnecting = true
				}
			})
		}).Label("连接")
	})
	if ui.AlertDialog(c, &a.disconnecting, "断开和 "+conn.HostOf(st.Server)+" 的连接？", "这台 Mac 上的设备凭据会被删除。", "取消", "断开连接") == 1 {
		go func() {
			if err := pc.Conn().Disconnect(context.Background()); err != nil {
				pc.Post(func() { pc.Toast("已断开；服务端吊销失败：" + conn.Message(err)) })
			}
		}()
	}
	a.renameDialog(c, s)
	a.deleteDialog(c, s)
	a.addDialog(c, s)
}

var serverCols = []string{"名称", "地址", "环境", "状态", "角色", "上次连接", "通知", ""}
var serverWidths = []float32{104, 0, 128, 68, 56, 72, 42, 206}

func (a *aboutTab) serverList(c *ui.Context, s *state) {
	pc := s.pc
	t := c.Theme()
	list := pc.Servers().List()
	kit.Card(c, func() {
		header(c, "服务器", func() {
			if ui.Button(c, "添加服务器").Clicked() {
				a.adding, a.addAddr, a.addName, a.addErr = true, conn.DefaultServer, "", ""
			}
		})
		listBox(c, 940, func() {
			headRow(c, serverCols, serverWidths)
			for _, v := range list {
				id := v.ID
				row(c, "srv-"+id, false, func() {
					ui.Row(c).Gap(6).Width(serverWidths[0]).Shrink(0).AlignItems(ui.Center).Children(func() {
						if v.Current {
							kit.Dot(c, style.Accent)
						}
						name := ui.Text(c, v.Name).SingleLine().FontSize(12).Grow(1).MinWidth(0)
						if v.Current {
							name.FontWeight(600)
						}
					})
					mono(c, serverWidths[1], v.Addr)
					env := v.Env.Label()
					ui.Row(c).Width(serverWidths[2]).Shrink(0).AlignItems(ui.Center).Children(func() {
						if ui.Select(c.Key("env-"+id), &env, envLabels).Label(v.Name + " 环境").Width(serverWidths[2]).Changed() {
							e := servers.Local
							if env == servers.Production.Label() {
								e = servers.Production
							}
							pc.Servers().SetEnv(id, e)
						}
					})
					label, color := kit.StateLabel(t, v.State)
					ui.Row(c).Gap(6).AlignItems(ui.Center).Width(serverWidths[3]).Shrink(0).Children(func() {
						kit.Dot(c, color)
						ui.Text(c, label).FontSize(12).SingleLine()
					})
					role := "—"
					if v.Me != nil {
						role = RoleLabel(v.Me.Role)
					}
					cell(c, serverWidths[4], role, true)
					cell(c, serverWidths[5], ago(v.SeenMs, time.Now()), true)
					on := v.NotifyOn()
					ui.Row(c).Width(serverWidths[6]).Shrink(0).AlignItems(ui.Center).Children(func() {
						if ui.Switch(c.Key("notify-"+id), &on).Label(v.Name + " 通知").Changed() {
							pc.Servers().SetNotify(id, on)
						}
					})
					ui.Row(c).Gap(6).Width(serverWidths[7]).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Children(func() {
						if ui.Button(c.Key("ren-"+id), "改名").Label("改名 " + v.Name).Clicked() {
							a.renaming, a.renameID, a.newName, a.renErr = true, id, v.Name, ""
						}
						if ui.Button(c.Key("pair-"+id), "重新配对").Label("重新配对 " + v.Name).Clicked() {
							pc.Servers().Repair(id)
						}
						if ui.Button(c.Key("del-"+id), "删除").Label("删除 " + v.Name).Disabled(len(list) < 2).Clicked() {
							a.deleting, a.delSrv = true, v
						}
					})
				})
			}
		})
	}).Label("服务器列表")
}

func (a *aboutTab) renameDialog(c *ui.Context, s *state) {
	if !a.renaming {
		return
	}
	t := c.Theme()
	save := func() {
		if err := s.pc.Servers().Rename(a.renameID, a.newName); err != nil {
			a.renErr = err.Error()
			return
		}
		a.renaming = false
	}
	kit.Modal(c, &a.renaming, func() {
		ui.Column(c).Width(400).Gap(14).Children(func() {
			ui.Text(c, "改名").FontWeight(650).FontSize(16)
			ui.Field(c, "名称", func() {
				if ui.TextInput(c, &a.newName).Submitted() {
					save()
				}
			})
			if a.renErr != "" {
				ui.Text(c, a.renErr).FontSize(12).TextColor(t.Danger).Role(ui.RoleAlert)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					a.renaming = false
				}
				if ui.PrimaryButton(c, "保存").Clicked() {
					save()
				}
			})
		})
	})
}

func (a *aboutTab) deleteDialog(c *ui.Context, s *state) {
	v := a.delSrv
	msg := "这台 Mac 上它的设备凭据会从钥匙串删除，要再用得重新配对。"
	if v.Me != nil && v.Me.Role == api.RoleAdmin {
		msg = "这是 admin 设备：先在服务端吊销它自己，再从钥匙串删除凭据，要再用得新的配对码。"
	}
	if v.Current {
		msg += "删除后切到列表里的下一台。"
	}
	if ui.AlertDialog(c, &a.deleting, "删除服务器「"+v.Name+"」？", msg, "取消", "删除") == 1 {
		if err := s.pc.Servers().Remove(v.ID); err != nil {
			s.pc.Toast(err.Error())
		}
	}
}

func (a *aboutTab) addDialog(c *ui.Context, s *state) {
	if !a.adding {
		return
	}
	t := c.Theme()
	submit := func() {
		if err := s.pc.Servers().Add(a.addAddr, a.addName); err != nil {
			a.addErr = err.Error()
			return
		}
		a.adding = false
	}
	kit.Modal(c, &a.adding, func() {
		ui.Column(c).Width(440).Gap(14).Children(func() {
			ui.Text(c, "添加服务器").FontWeight(650).FontSize(16)
			ui.Form(c, func() {
				ui.Field(c, "地址", func() {
					ui.TextInput(c, &a.addAddr).Placeholder(conn.DefaultServer)
				}).Description("本机开发实例是 http://127.0.0.1:18100")
				ui.Field(c, "名称", func() {
					if ui.TextInput(c, &a.addName).Placeholder("不填 = 主机名").Submitted() {
						submit()
					}
				})
			})
			if a.addErr != "" {
				ui.Text(c, a.addErr).FontSize(12).TextColor(t.Danger).Role(ui.RoleAlert)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					a.adding = false
				}
				if ui.PrimaryButton(c, "添加").Clicked() {
					submit()
				}
			})
		})
	})
}
