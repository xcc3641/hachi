// Package pair is the pair page (U1) of one server of the list: its
// address and an 8-character pair code from `hachi admin pair` become a
// device token in the keychain. The shell shows it, under the server
// switcher, while the current server has no token, or to pair it again.
package pair

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
)

// ID is the page's; the shell looks for it.
const ID = "pair"

// Page is registered in pages.go. hachi://pair?server=…&code=… fills it.
var Page = nav.Page{
	ID:    ID,
	Title: "连接服务器",
	Group: nav.GroupNone,
	Links: []string{"pair"},
	Build: build,
}

type state struct {
	server, code, name string
	err                string
	working            bool
	cancel             context.CancelFunc
	prefilled          string // the query last applied
}

func build(pc nav.PageContext) nav.View {
	s := &state{name: DeviceName()}
	if srv := pc.Conn().Status().Server; srv != "" {
		s.server = srv
	} else {
		s.server = conn.DefaultServer
	}
	return func(c *ui.Context) { s.view(c, pc) }
}

// DeviceName is this Mac's name as Sharing shows it ("小明的 MacBook
// Pro"), else the host name without .local.
func DeviceName() string {
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("scutil", "--get", "ComputerName").Output(); err == nil {
			if n := strings.TrimSpace(string(out)); n != "" {
				return n
			}
		}
	}
	h, _ := os.Hostname()
	return strings.TrimSuffix(h, ".local")
}

// prefill takes server and code from the page's query, once per query.
func (s *state) prefill(pc nav.PageContext) {
	q := pc.Query()
	enc := q.Encode()
	if enc == s.prefilled || s.working {
		return
	}
	s.prefilled = enc
	if v := q.Get("server"); v != "" {
		s.server = v
	}
	if v := q.Get("code"); v != "" {
		s.code, _ = conn.NormalizeCode(v)
	}
	s.err = ""
}

// check says what is wrong with the form, or "".
func (s *state) check() string {
	if _, err := conn.NormalizeServer(s.server); err != nil {
		return err.Error()
	}
	code, ok := conn.NormalizeCode(s.code)
	if !ok {
		return "配对码只含数字 2–9 和大写字母（没有 0、O、1、I、L）"
	}
	if len(code) != conn.CodeLen {
		return "配对码是 8 位"
	}
	if strings.TrimSpace(s.name) == "" {
		return "填写设备名，管理员在设备列表里认它"
	}
	return ""
}

func (s *state) submit(pc nav.PageContext) {
	if e := s.check(); e != "" {
		s.err = e
		return
	}
	s.err, s.working = "", true
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	server, code, name := s.server, s.code, s.name
	go func() {
		_, err := pc.Conn().Pair(ctx, server, code, name)
		pc.Post(func() {
			cancel()
			s.working, s.cancel = false, nil
			if err != nil {
				s.err = conn.Message(err)
			}
			// On success the shell sees the Conn go Online and leaves.
		})
	}()
}

func (s *state) view(c *ui.Context, pc nav.PageContext) {
	s.prefill(pc)
	t := c.Theme()
	st := pc.Conn().Status()
	ui.Column(c).Grow(1).Center().Children(func() {
		ui.Column(c).Width(440).Gap(14).Padding(28).Radius(16).Background(t.Background).Border(1, style.Hairline(t)).Children(func() {
			srv := pc.Servers().Current()
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				kit.LogoMark(c, 32)
				ui.Text(c, "连接 "+srv.Name).Bold().FontSize(18).SingleLine().MinWidth(0)
				kit.EnvBadge(c, srv.Env)
			})
			ui.Text(c, "在服务器上运行 hachi admin pair --role admin 得到 8 位配对码，10 分钟内有效。").FontSize(12).TextColor(t.TextMuted)
			switch {
			case st.State == conn.Revoked:
				notice(c, t.Warning, "这台设备已被吊销（或凭据已失效），向管理员要一个新的配对码重新配对。")
			case st.Err != nil:
				notice(c, t.Warning, "读钥匙串失败："+st.Err.Error())
			case st.State.Paired():
				notice(c, style.AccentInkOf(c.Theme()), "重新配对：成功后换成新的设备凭据，旧的那台设备记录留在服务端。")
			}
			if next := pc.Query().Get("next"); next != "" {
				ui.Text(c, "配对后打开 "+next).FontSize(12).TextColor(t.TextMuted)
			}
			ui.Field(c, "服务器地址", func() {
				if ui.TextInput(c, &s.server).Placeholder(conn.DefaultServer).Disabled(s.working).Changed() {
					s.err = ""
				}
			}).Description("本机调试可填 http://127.0.0.1:18100")
			ui.Field(c, "配对码", func() {
				in := ui.TextInput(c, &s.code).Placeholder("XXXX-XXXX").MaxLength(12).Font("monospace").FontSize(18).Disabled(s.working)
				if in.Changed() {
					code, ok := conn.NormalizeCode(s.code)
					s.code = code
					s.err = ""
					if !ok {
						s.err = "配对码只含数字 2–9 和大写字母（没有 0、O、1、I、L）"
					}
				}
				if in.Submitted() && !s.working {
					s.submit(pc)
				}
			})
			codeCells(c, s.code)
			ui.Field(c, "设备名", func() {
				ui.TextInput(c, &s.name).Disabled(s.working)
			})
			if s.err != "" {
				ui.Text(c, s.err).FontSize(12).TextColor(t.Danger).Role(ui.RoleAlert)
			}
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				if s.working {
					ui.Spinner(c)
					ui.Text(c, "正在连接…").FontSize(12).TextColor(t.TextMuted)
				}
				ui.Spacer(c)
				if s.working {
					if ui.Button(c, "取消").Clicked() && s.cancel != nil {
						s.cancel()
					}
				} else if pc.Servers().Repairing() {
					if ui.Button(c, "返回").Clicked() {
						pc.Servers().CancelRepair()
					}
				}
				if ui.PrimaryButton(c, "连接").Disabled(s.working).Clicked() {
					s.submit(pc)
				}
			})
		})
	})
}

func notice(c *ui.Context, color ui.Color, text string) {
	t := c.Theme()
	ui.Row(c).Gap(8).Padding(8, 10).Radius(6).AlignItems(ui.Center).Border(1, style.Hairline(t)).Children(func() {
		ui.Icon(c, kit.IconAlert).Size(kit.IconSM, kit.IconSM).TextColor(color).Shrink(0)
		ui.Text(c, text).FontSize(12).TextColor(t.Text).Grow(1).Role(ui.RoleAlert)
	})
}

// codeCells shows the code in 8 cells, split 4–4, as it fills.
func codeCells(c *ui.Context, code string) {
	t := c.Theme()
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		for i := range conn.CodeLen {
			if i == 4 {
				ui.Text(c, "–").TextColor(t.TextMuted).Shrink(0)
			}
			ch := ""
			if i < len(code) {
				ch = code[i : i+1]
			}
			box := ui.Box(c.Key(i)).Height(42).Grow(1).Basis(0).Radius(6).Center().Border(1, t.Border)
			if i == len(code) {
				box.Border(2, c.Theme().Accent).Background(style.AccentSubtleOf(c.Theme()))
			}
			box.Children(func() {
				ui.Text(c, ch).Font("monospace").FontSize(18).Bold()
			})
		}
	})
}
