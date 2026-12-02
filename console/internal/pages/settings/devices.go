package settings

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

type devicesTab struct {
	s    *state
	list kit.Resource[[]api.Device]

	// 改名
	renaming   bool
	renameID   int64
	renameText string

	// 吊销
	revoking  bool
	revokeDev api.Device

	// 新增设备: the form, then the code (only in this dialog)
	adding   bool
	role     int
	devName  string
	scope    map[string]bool
	code     *api.PairCode
	codeLink string
}

func (d *devicesTab) init(s *state) {
	d.s = s
	d.list = kit.Resource[[]api.Device]{
		EmptyText: "没有已配对的设备",
		Empty:     func(v []api.Device) bool { return len(v) == 0 },
		Fetch: func(ctx context.Context, cl *client.Client) ([]api.Device, error) {
			r, err := cl.Devices(ctx)
			if err != nil {
				return nil, err
			}
			return r.Devices, nil
		},
	}
}

var deviceCols = []string{"名称", "角色", "项目范围", "配对时间", "最后使用", ""}
var deviceWidths = []float32{0, 68, 136, 128, 80, 128}

func (d *devicesTab) view(c *ui.Context) {
	s, pc := d.s, d.s.pc
	if !s.admin() {
		kit.ScrollPage(c, func() { adminOnly(c, "设备管理") })
		return
	}
	d.list.Use(c, pc)
	t := c.Theme()
	kit.ScrollPage(c, func() {
		kit.Card(c, func() {
			header(c, "已配对设备", func() {
				if ui.PrimaryButton(c, "新增设备").Clicked() {
					d.adding, d.role, d.devName, d.scope, d.code, d.codeLink = true, 2, "", map[string]bool{}, nil, ""
				}
			})
			d.list.View(c, func(list []api.Device) {
				headRow(c, deviceCols, deviceWidths)
				now := c.Now()
				for _, dv := range list {
					if dv.RevokedMs > 0 {
						continue
					}
					row(c, fmt.Sprint("device-", dv.ID), false, func() {
						ui.Row(c).Gap(6).Grow(1).Basis(0).MinWidth(0).AlignItems(ui.Center).Children(func() {
							ui.Text(c, dv.Name).FontSize(12).SingleLine().Shrink(1)
							if dv.Current {
								tag(c, "这台", style.AccentInkOf(c.Theme()))
							}
						})
						cell(c, deviceWidths[1], RoleLabel(dv.Role), false)
						cell(c, deviceWidths[2], scope(dv.Projects), true)
						cell(c, deviceWidths[3], when(dv.CreatedMs, pc.TZ()), true)
						cell(c, deviceWidths[4], ago(dv.LastUsedMs, now), true)
						ui.Row(c).Width(deviceWidths[5]).Shrink(0).Gap(6).Justify(ui.End).AlignItems(ui.Center).Children(func() {
							if ui.Button(c, "改名").Label("改名 " + dv.Name).Clicked() {
								d.renaming, d.renameID, d.renameText = true, dv.ID, dv.Name
							}
							if ui.Button(c, "吊销").Label("吊销 " + dv.Name).Disabled(s.busy).Clicked() {
								d.revoking, d.revokeDev = true, dv
							}
						})
					})
				}
			})
		}).Label("已配对设备")
		ui.Text(c, "吊销后那台设备的请求立即失效（服务端缓存最长 30 秒），会回到配对页。").FontSize(12).TextColor(t.TextMuted)
	})
	d.renameDialog(c)
	d.revokeDialog(c)
	d.addDialog(c)
}

func (d *devicesTab) renameDialog(c *ui.Context) {
	s := d.s
	kit.Modal(c, &d.renaming, func() {
		ui.Column(c).Width(360).Gap(12).Children(func() {
			ui.Text(c, "设备改名").FontWeight(650).FontSize(16)
			name := strings.TrimSpace(d.renameText)
			submit := ui.TextInput(c, &d.renameText).Label("设备名").AutoFocus().Submitted()
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "取消").Clicked() {
					d.renaming = false
				}
				if (ui.PrimaryButton(c, "保存").Disabled(name == "" || s.busy).Clicked() || submit) && name != "" {
					id := d.renameID
					s.run(func(ctx context.Context, cl *client.Client) error {
						_, err := cl.RenameDevice(ctx, id, name)
						return err
					}, func() {
						d.renaming = false
						d.list.Refresh()
					})
				}
			})
		})
	})
}

func (d *devicesTab) revokeDialog(c *ui.Context) {
	s, pc := d.s, d.s.pc
	dv := d.revokeDev
	msg := "那台设备会立即失去访问权限，要再用得重新配对。"
	if dv.Current {
		msg = "这是当前这台设备：吊销后会断开连接，回到配对页。"
	}
	if ui.AlertDialog(c, &d.revoking, "吊销「"+dv.Name+"」？", msg, "取消", "吊销") != 1 {
		return
	}
	if dv.Current {
		// Revoking this one is disconnecting: conn revokes itself (admin)
		// and forgets the token, and the window goes to the pair page.
		go func() {
			err := pc.Conn().Disconnect(context.Background())
			if err != nil {
				pc.Post(func() { pc.Toast("已断开；服务端吊销失败，请在其他设备上吊销") })
			}
		}()
		return
	}
	id := dv.ID
	s.run(func(ctx context.Context, cl *client.Client) error {
		_, err := cl.RevokeDevice(ctx, id)
		return err
	}, func() {
		d.list.Refresh()
		pc.Toast("已吊销 " + dv.Name)
	})
}

// PairLink is the deep link a new console opens to pair: the server and
// the code filled in.
func PairLink(server, code string) string {
	q := url.Values{}
	q.Set("server", server)
	q.Set("code", code)
	return "hachi://pair?" + q.Encode()
}

// FormatCode groups a pair code as the pair page takes it: K7QX-4M9P.
func FormatCode(code string) string {
	if len(code) == 8 {
		return code[:4] + "-" + code[4:]
	}
	return code
}

func (d *devicesTab) addDialog(c *ui.Context) {
	s, pc := d.s, d.s.pc
	t := c.Theme()
	if kit.Modal(c, &d.adding, func() {
		ui.Column(c).Width(480).Gap(14).Children(func() {
			if d.code == nil {
				ui.Text(c, "新增设备").FontWeight(650).FontSize(16)
				ui.Text(c, "生成一个配对码，在新的 Mac 上打开 Hachi 控制台填进去。").FontSize(12).TextColor(t.TextMuted)
				ui.Form(c, func() {
					ui.Field(c, "角色", func() { ui.Segmented(c, &d.role, roleLabels...) })
					ui.Field(c, "建议设备名", func() { ui.TextInput(c, &d.devName).Placeholder("可不填，新设备配对时可改") })
					ui.Field(c, "项目范围", func() { projectPicks(c, pc.Projects(), d.scope) }).
						Description("不选 = 全部项目")
				})
				ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
					if ui.Button(c, "取消").Clicked() {
						d.adding = false
					}
					if ui.PrimaryButton(c, "生成配对码").Disabled(s.busy).Clicked() {
						req := api.PairCodeCreate{Role: roles[d.role], DeviceName: strings.TrimSpace(d.devName), Projects: picked(pc.Projects(), d.scope)}
						server := pc.Conn().Status().Server
						var got *api.PairCode
						s.run(func(ctx context.Context, cl *client.Client) error {
							var err error
							got, err = cl.CreatePairCode(ctx, req)
							return err
						}, func() {
							d.code, d.codeLink = got, PairLink(server, got.Code)
						})
					}
				})
				return
			}
			d.codeView(c)
		})
	}).Dismissed() || !d.adding {
		d.code, d.codeLink = nil, "" // the code lives only while the dialog shows
	}
}

func (d *devicesTab) codeView(c *ui.Context) {
	pc := d.s.pc
	t := c.Theme()
	code := d.code
	left := time.UnixMilli(code.ExpiresMs).Sub(c.Now())
	ui.Text(c, "配对码").FontWeight(650).FontSize(16)
	ui.Text(c, fmt.Sprintf("角色 %s · %s · 只能用一次", RoleLabel(code.Role), scope(code.Projects))).FontSize(12).TextColor(t.TextMuted)
	ui.Row(c).Gap(6).Justify(ui.Center).AlignItems(ui.Center).Padding(6, 0).Children(func() {
		for i, r := range code.Code {
			if i == 4 {
				ui.Text(c, "–").FontSize(28).TextColor(t.TextMuted)
			}
			ui.Text(c.Key(fmt.Sprint("code-", i)), string(r)).FontSize(30).Bold().Font("monospace").
				Width(42).Padding(8, 0).Radius(8).Background(style.Code(c.Theme())).Border(1, t.Border).TextAlign(ui.Center)
		}
	}).Label("配对码 " + FormatCode(code.Code))
	if left > 0 {
		ui.Text(c, fmt.Sprintf("%d:%02d 后过期", int(left/time.Minute), int(left%time.Minute/time.Second))).TextColor(t.TextMuted).TextAlign(ui.Center)
		c.After(time.Second)
	} else {
		ui.Text(c, "已过期，关掉重新生成").TextColor(t.Danger).TextAlign(ui.Center)
	}
	ui.Row(c).Gap(8).Justify(ui.Center).Children(func() {
		copyButton(c, pc, "复制配对码", FormatCode(code.Code), "配对码")
		copyButton(c, pc, "复制配对链接", d.codeLink, "配对链接")
	})
	ui.Column(c).Gap(4).Children(func() {
		ui.Text(c, "或在新 Mac 上打开这个链接（已装控制台时自动填好地址和配对码）").FontSize(12).TextColor(t.TextMuted)
		ui.Text(c, d.codeLink).Font("monospace").FontSize(12).Selectable().Padding(8).Radius(6).Background(style.Code(c.Theme()))
	})
	ui.Row(c).Justify(ui.End).Children(func() {
		if ui.PrimaryButton(c, "完成").Clicked() {
			d.adding = false
			d.list.Refresh()
		}
	})
}
