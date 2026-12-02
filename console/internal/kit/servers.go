package kit

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/servers"
	"github.com/xcc3641/hachi/console/internal/style"
)

// EnvBadge marks a server's environment: 线上 as AccentInk text (AA on light),
// 本地 muted text (no pill, no band).
func EnvBadge(c *ui.Context, e servers.Env) ui.Element {
	t := c.Theme()
	return envBadge(c, t, e)
}

// EnvBadgeFor is EnvBadge after a server's name, omitted whenever the
// name already includes the environment word (e.g. 线上, 线上主站, 本地开发).
func EnvBadgeFor(c *ui.Context, name string, e servers.Env) {
	if strings.Contains(name, e.Label()) {
		return
	}
	EnvBadge(c, e)
}

func envBadge(c *ui.Context, t *ui.Theme, e servers.Env) ui.Element {
	if e == servers.Production {
		return ui.Text(c, e.Label()).FontSize(11).FontWeight(600).TextColor(style.AccentInkOf(c.Theme())).SingleLine()
	}
	return ui.Text(c, e.Label()).FontSize(11).TextColor(t.TextMuted).SingleLine()
}

// StateLabel is a connection state in words and its dot's color.
func StateLabel(t *ui.Theme, s conn.State) (string, ui.Color) {
	switch s {
	case conn.Online:
		return "在线", t.Success
	case conn.Checking:
		return "连接中", t.Warning
	case conn.Offline:
		return "离线", t.Danger
	case conn.Revoked:
		return "已吊销", t.Danger
	}
	return "未配对", t.TextMuted
}
