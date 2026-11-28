package kit

import (
	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/servers"
)

// Brand is hachi's orange; 线上 is marked in it.
var Brand = ui.Hex("#E8692E")

// EnvBadge marks a server's environment: 线上 as orange text (no band, no
// pill, D33), 本地 neutral.
func EnvBadge(c *ui.Context, e servers.Env) ui.Element {
	t := c.Theme()
	return envBadge(c, t, e)
}

// EnvBadgeFor is EnvBadge after a server's name, left out where a local
// server's name already says it (本地 本地); 线上 always shows (D33).
func EnvBadgeFor(c *ui.Context, name string, e servers.Env) {
	if e == servers.Production || name != e.Label() {
		EnvBadge(c, e)
	}
}

func envBadge(c *ui.Context, t *ui.Theme, e servers.Env) ui.Element {
	if e == servers.Production {
		return ui.Text(c, e.Label()).FontSize(11).Bold().TextColor(Brand).SingleLine()
	}
	return ui.Text(c, e.Label()).FontSize(11).Padding(1, 6).Radius(4).TextColor(t.TextMuted).Background(t.Text.Alpha(0.08)).SingleLine()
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
