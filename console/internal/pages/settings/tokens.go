package settings

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

type tokensTab struct {
	s    *state
	list kit.Resource[[]api.Token]

	// 新建: the form, then the secret, shown in this dialog only
	creating bool
	kind     int // 0 cli, 1 upload
	name     string
	role     int
	scope    map[string]bool
	upload   string // the upload token's one project
	expires  string
	secret   string
	made     api.Token

	revoking bool
	revokeT  api.Token
}

var kinds = []api.TokenKind{api.TokenCLI, api.TokenUpload}
var kindLabels = []string{"CLI token", "上传 token"}

var expiryLabels = []string{"不过期", "30 天", "90 天", "365 天"}
var expiryDays = map[string]int{"30 天": 30, "90 天": 90, "365 天": 365}

func (k *tokensTab) init(s *state) {
	k.s = s
	k.list = kit.Resource[[]api.Token]{
		EmptyText: "还没有 CLI token 或上传 token",
		Empty:     func(v []api.Token) bool { return len(v) == 0 },
		Fetch: func(ctx context.Context, cl *client.Client) ([]api.Token, error) {
			r, err := cl.Tokens(ctx)
			if err != nil {
				return nil, err
			}
			return r.Tokens, nil
		},
	}
}

// KindLabel is a token kind in words.
func KindLabel(k api.TokenKind) string {
	switch k {
	case api.TokenCLI:
		return "CLI"
	case api.TokenUpload:
		return "上传"
	case api.TokenDevice:
		return "设备"
	}
	return string(k)
}

var tokenCols = []string{"名称", "种类", "角色", "项目", "前缀", "最后使用", "过期", ""}
var tokenWidths = []float32{0, 52, 68, 110, 124, 76, 96, 68}

func (k *tokensTab) view(c *ui.Context) {
	s, pc := k.s, k.s.pc
	if !s.admin() {
		kit.ScrollPage(c, func() { adminOnly(c, "Token 管理") })
		return
	}
	k.list.Use(c, pc)
	t := c.Theme()
	kit.ScrollPage(c, func() {
		kit.Card(c, func() {
			header(c, "CLI token 和上传 token", func() {
				if ui.PrimaryButton(c, "新建 token").Clicked() {
					k.creating, k.kind, k.name, k.role, k.scope, k.upload, k.expires, k.secret = true, 0, "", 2, map[string]bool{}, "", expiryLabels[0], ""
				}
			})
			ui.Text(c, "CLI token 给 hachi CLI、lake 和代理用；上传 token 给 sentry-cli 传符号。明文只在创建时显示一次。").FontSize(12).TextColor(t.TextMuted)
			k.list.View(c, func(list []api.Token) {
				headRow(c, tokenCols, tokenWidths)
				now := c.Now()
				for _, tk := range list {
					revoked := tk.RevokedMs > 0
					expired := tk.ExpiresMs > 0 && tk.ExpiresMs <= now.UnixMilli()
					row(c, fmt.Sprint("token-", tk.ID), revoked || expired, func() {
						cell(c, tokenWidths[0], tk.Name, false)
						cell(c, tokenWidths[1], KindLabel(tk.Kind), false)
						role := "—"
						if tk.Kind == api.TokenCLI {
							role = RoleLabel(tk.Role)
						}
						cell(c, tokenWidths[2], role, false)
						cell(c, tokenWidths[3], scope(tk.Projects), true)
						mono(c, tokenWidths[4], tk.Prefix+"…")
						cell(c, tokenWidths[5], ago(tk.LastUsedMs, now), true)
						exp := "不过期"
						if tk.ExpiresMs > 0 {
							exp = time.UnixMilli(tk.ExpiresMs).In(pc.TZ()).Format("2006-01-02")
						}
						cell(c, tokenWidths[6], exp, true)
						ui.Row(c).Width(tokenWidths[7]).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Children(func() {
							switch {
							case revoked:
								ui.Text(c, "已吊销").SingleLine().FontSize(12).TextColor(t.TextMuted)
							case ui.Button(c, "吊销").Label("吊销 " + tk.Name).Disabled(s.busy).Clicked():
								k.revoking, k.revokeT = true, tk
							}
						})
					})
				}
			})
		}).Label("token 列表")
	})
	k.createDialog(c)
	k.revokeDialog(c)
}

func (k *tokensTab) revokeDialog(c *ui.Context) {
	s, pc := k.s, k.s.pc
	tk := k.revokeT
	if ui.AlertDialog(c, &k.revoking, "吊销「"+tk.Name+"」？", "用它的 CLI、CI 会立即失去访问权限，不能撤销。", "取消", "吊销") != 1 {
		return
	}
	id := tk.ID
	s.run(func(ctx context.Context, cl *client.Client) error {
		_, err := cl.RevokeToken(ctx, id)
		return err
	}, func() {
		k.list.Refresh()
		pc.Toast("已吊销 " + tk.Name)
	})
}

func (k *tokensTab) createDialog(c *ui.Context) {
	if kit.Modal(c, &k.creating, func() {
		ui.Column(c).Width(480).Gap(14).Children(func() {
			if k.secret == "" {
				k.form(c)
			} else {
				k.secretView(c)
			}
		})
	}).Dismissed() || !k.creating {
		k.secret = "" // the secret lives only while the dialog shows
	}
}

func (k *tokensTab) form(c *ui.Context) {
	s, pc := k.s, k.s.pc
	projects := pc.Projects()
	ui.Text(c, "新建 token").FontWeight(650).FontSize(16)
	ui.Form(c, func() {
		ui.Field(c, "种类", func() { ui.Segmented(c, &k.kind, kindLabels...) })
		ui.Field(c, "名称", func() { ui.TextInput(c, &k.name).Placeholder("lake / ci-ios").AutoFocus() })
		if kinds[k.kind] == api.TokenCLI {
			ui.Field(c, "角色", func() { ui.Segmented(c, &k.role, roleLabels...) })
			ui.Field(c, "项目范围", func() { projectPicks(c, projects, k.scope) }).Description("不选 = 全部项目")
		} else {
			slugs := make([]string, len(projects))
			for i, p := range projects {
				slugs[i] = p.Slug
			}
			if k.upload == "" && len(slugs) > 0 {
				k.upload = slugs[0]
			}
			ui.Field(c, "项目", func() { ui.Select(c, &k.upload, slugs).Width(200) }).Description("上传 token 只能属于一个项目")
		}
		ui.Field(c, "过期", func() { ui.Select(c, &k.expires, expiryLabels).Width(140) })
	})
	name := strings.TrimSpace(k.name)
	ok := name != "" && (kinds[k.kind] == api.TokenCLI || k.upload != "")
	ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
		if ui.Button(c, "取消").Clicked() {
			k.creating = false
		}
		if ui.PrimaryButton(c, "创建").Disabled(!ok || s.busy).Clicked() {
			req := api.TokenCreate{Kind: kinds[k.kind], Name: name}
			if req.Kind == api.TokenCLI {
				req.Role, req.Projects = roles[k.role], picked(projects, k.scope)
			} else {
				req.Projects = []string{k.upload}
			}
			if days := expiryDays[k.expires]; days > 0 {
				req.ExpiresMs = c.Now().Add(time.Duration(days) * 24 * time.Hour).UnixMilli()
			}
			var got *api.TokenCreated
			s.run(func(ctx context.Context, cl *client.Client) error {
				var err error
				got, err = cl.CreateToken(ctx, req)
				return err
			}, func() {
				k.secret, k.made = got.Secret, got.Token
				k.list.Refresh()
			})
		}
	})
}

func (k *tokensTab) secretView(c *ui.Context) {
	pc := k.s.pc
	t := c.Theme()
	ui.Text(c, "已创建「"+k.made.Name+"」").FontWeight(650).FontSize(16)
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, kit.IconIssues).Size(kit.IconSM, kit.IconSM).TextColor(t.Warning).Shrink(0)
		ui.Text(c, "明文只显示这一次：现在复制并存好。关掉后再也看不到，丢了只能吊销重建。").FontSize(12).TextColor(t.Warning).Grow(1)
	}).Role(ui.RoleAlert)
	ui.Text(c, k.secret).Font("monospace").FontSize(12).Selectable().Padding(10).Radius(6).Background(style.Code(c.Theme())).Label("token 明文")
	ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
		copyButton(c, pc, "复制 token", k.secret, " token")
		if ui.PrimaryButton(c, "我已保存").Clicked() {
			k.creating = false
		}
	})
}
