package kit

import (
	"sync"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
)

// ProjectAvatar is a project's icon in a rounded square of size DIPs, or,
// without one, its initial on a tile whose color comes from its slug.
func ProjectAvatar(c *ui.Context, p api.Project, icon ui.ImageSource, size float32) ui.Element {
	radius := size * 0.26
	if icon != nil {
		return ui.Image(c, icon).Size(size, size).Fit(ui.Cover).Radius(radius).Shrink(0)
	}
	letter := style.Initial(p.Name, p.Slug)
	fs := size * 0.5
	if style.IsWide(letter) {
		fs = size * 0.44
	}
	return ui.Box(c).Size(size, size).Radius(radius).Background(style.AvatarColor(p.Slug)).Center().Shrink(0).Children(func() {
		ui.Text(c, letter).FontSize(fs).FontWeight(650).TextColor(style.AccentText).SingleLine()
	})
}

// StarButton is 特别关注 for a project: an outline star, filled in the
// Coral accent once on. It reports a click.
func StarButton(c *ui.Context, on bool, slug string) bool {
	t := c.Theme()
	label, tip, ic, col := "特别关注 "+slug, "特别关注：放进「总览」", IconStar, t.TextMuted
	if on {
		label, tip, ic, col = "取消特别关注 "+slug, "取消特别关注", IconStarOn, style.Accent
	}
	b := ui.ButtonBase(c).Label(label).Tooltip(tip).Size(30, 30).Radius(style.RadiusChip).Center().Shrink(0)
	bg := ui.Transparent
	if b.Pressed() {
		bg = t.SurfacePressed
	} else if b.Hovered() {
		bg = t.SurfaceHover
	}
	b.Background(b.AnimateColor("star-bg", bg, style.AnimMicro()))
	pose := ui.Pose{}
	if b.Pressed() {
		pose.Scale = 0.9
	}
	b.AnimatePose(pose, ui.Snappy)
	b.Children(func() { ui.Icon(c, ic).Size(16, 16).TextColor(col) })
	return b.Clicked()
}

// ProjectIcons loads and keeps the icons of one server's projects, by
// slug, refetching one whose version (api.Project.Icon) changed.
type ProjectIcons struct {
	mu sync.Mutex
	m  map[string]*projectIcon
}

type projectIcon struct {
	ver  string
	img  ui.ImageSource
	busy bool
}

// Get is the icon of slug, nil until it came or when there is none.
func (pi *ProjectIcons) Get(slug string) ui.ImageSource {
	pi.mu.Lock()
	defer pi.mu.Unlock()
	if e := pi.m[slug]; e != nil {
		return e.img
	}
	return nil
}

// Sync asks for the icons of projects it does not have at their version
// yet; the answers come back through pc.Post. A failed load is not asked
// again until the version changes or Reset.
func (pi *ProjectIcons) Sync(pc nav.PageContext, projects []api.Project) {
	cl := pc.API()
	if cl == nil {
		return
	}
	pi.mu.Lock()
	defer pi.mu.Unlock()
	if pi.m == nil {
		pi.m = map[string]*projectIcon{}
	}
	for _, p := range projects {
		e := pi.m[p.Slug]
		if p.Icon == "" {
			delete(pi.m, p.Slug)
			continue
		}
		if e != nil && (e.ver == p.Icon || e.busy) {
			continue
		}
		e = &projectIcon{ver: p.Icon, busy: true}
		pi.m[p.Slug] = e
		slug, ver := p.Slug, p.Icon
		ctx := pc.Context()
		go func() {
			var img ui.ImageSource
			if a, err := cl.ProjectIcon(ctx, slug, ver); err == nil {
				img, _ = ui.DecodeImage(a.Data)
			}
			pc.Post(func() {
				pi.mu.Lock()
				defer pi.mu.Unlock()
				if cur := pi.m[slug]; cur == e {
					e.img, e.busy = img, false
					if img == nil && ctx.Err() != nil {
						delete(pi.m, slug) // canceled: ask again next time
					}
				}
			})
		}()
	}
}

// Reset forgets every icon, as at a new session.
func (pi *ProjectIcons) Reset() {
	pi.mu.Lock()
	pi.m = nil
	pi.mu.Unlock()
}
