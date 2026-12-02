package app

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
)

// PaletteKind classifies one row of the ⌘K command palette.
type PaletteKind int

const (
	PaletteIssueDirect PaletteKind = iota // direct jump to a typed short ID (e.g. CLIPAPP-26)
	PaletteIssue                          // issue returned by cross-project search
	PalettePage                           // console page
	PaletteProject                        // switch project
	PaletteTheme                          // switch light / dark / system appearance
)

// SectionTitle is the section heading shown in the palette.
func (k PaletteKind) SectionTitle() string {
	switch k {
	case PaletteIssueDirect, PaletteIssue:
		return "Issue"
	case PalettePage:
		return "页面"
	case PaletteProject:
		return "项目"
	case PaletteTheme:
		return "外观"
	}
	return ""
}

// PaletteItem is one selectable entry in the ⌘K command palette.
type PaletteItem struct {
	Kind     PaletteKind
	Key      string
	Title    string
	Subtitle string
	Shortcut string
	Icon     *ui.SVG

	// Action payload
	Path    string
	Project api.Project
	Active  bool            // current project or current page
	ShortID string          // for PaletteIssueDirect / PaletteIssue
	IssuePr string          // project slug of the issue (to switch project on open)
	Theme   style.ThemeMode // for PaletteTheme
}

var shortIDQueryRe = regexp.MustCompile(`^[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*-[1-9][0-9]{0,17}$`)

// ParseShortIDQuery reports whether q looks like an issue short ID
// (e.g. "clipapp-26" -> "CLIPAPP-26", true).
func ParseShortIDQuery(q string) (string, bool) {
	s := strings.TrimSpace(q)
	if !shortIDQueryRe.MatchString(s) {
		return "", false
	}
	return strings.ToUpper(s), true
}

// ShortcutPages returns up to 9 sidebar pages in ⌘1–9 order: every group
// except GroupNone, GroupAdmin, and (when !dev) GroupDev.
func ShortcutPages(pages nav.Registry, dev bool) []*nav.Page {
	var out []*nav.Page
	for _, g := range nav.Groups {
		if g == nav.GroupNone || g == nav.GroupAdmin || (g == nav.GroupDev && !dev) {
			continue
		}
		for i := range pages {
			if pages[i].Group == g {
				out = append(out, &pages[i])
				if len(out) == 9 {
					return out
				}
			}
		}
	}
	return out
}

// pageShortcuts maps page ID -> human shortcut hint ("⌘1".."⌘9", "⌘,").
func pageShortcuts(pages nav.Registry, dev bool) map[string]string {
	m := map[string]string{"settings": "⌘,"}
	for i, p := range ShortcutPages(pages, dev) {
		m[p.ID] = "⌘" + strconv.Itoa(i+1)
	}
	return m
}

// BuildPaletteItems returns the filtered, ordered items for the ⌘K palette:
// direct short-ID jump (when matched), searched issues, matching pages, and
// matching projects.
func BuildPaletteItems(
	query string,
	pages nav.Registry,
	dev bool,
	curPath string,
	projects []api.Project,
	curProject string,
	issues []api.Issue,
) []PaletteItem {
	q := strings.TrimSpace(query)
	ql := strings.ToLower(q)
	match := func(fields ...string) bool {
		if ql == "" {
			return true
		}
		for _, f := range fields {
			if strings.Contains(strings.ToLower(f), ql) {
				return true
			}
		}
		return false
	}

	var out []PaletteItem

	// 1. Direct short ID jump + searched issues.
	seenShort := map[string]bool{}
	if shortID, ok := ParseShortIDQuery(q); ok {
		seenShort[shortID] = true
		// If the search results already returned this exact issue, show the rich row first.
		var found *api.Issue
		for i := range issues {
			if strings.EqualFold(issues[i].ShortID, shortID) {
				found = &issues[i]
				break
			}
		}
		if found != nil {
			out = append(out, PaletteItem{
				Kind:     PaletteIssue,
				Key:      "issue:" + found.ShortID,
				Title:    found.ShortID + " · " + found.Title,
				Subtitle: found.Project,
				Icon:     kit.IconIssues,
				ShortID:  found.ShortID,
				IssuePr:  found.Project,
			})
		} else {
			out = append(out, PaletteItem{
				Kind:     PaletteIssueDirect,
				Key:      "direct:" + shortID,
				Title:    "打开 Issue " + shortID,
				Subtitle: "按短 ID 直接跳转",
				Icon:     kit.IconIssues,
				ShortID:  shortID,
			})
		}
	}
	for _, is := range issues {
		up := strings.ToUpper(is.ShortID)
		if seenShort[up] {
			continue
		}
		seenShort[up] = true
		out = append(out, PaletteItem{
			Kind:     PaletteIssue,
			Key:      "issue:" + is.ShortID,
			Title:    is.ShortID + " · " + is.Title,
			Subtitle: is.Project,
			Icon:     kit.IconIssues,
			ShortID:  is.ShortID,
			IssuePr:  is.Project,
		})
	}

	// 2. Pages (in sidebar order).
	sc := pageShortcuts(pages, dev)
	for _, g := range nav.Groups {
		if g == nav.GroupNone || (g == nav.GroupDev && !dev) {
			continue
		}
		for i := range pages {
			p := &pages[i]
			if p.Group != g {
				continue
			}
			if !match(p.Title, p.ID, g.Title(), p.Pattern()) {
				continue
			}
			sub := g.Title()
			if sub == "" {
				sub = "全局"
			}
			out = append(out, PaletteItem{
				Kind:     PalettePage,
				Key:      "page:" + p.ID,
				Title:    p.Title,
				Subtitle: sub,
				Shortcut: sc[p.ID],
				Icon:     p.Icon,
				Path:     p.Pattern(),
				Active:   curPath == p.Pattern(),
			})
		}
	}

	// 3. Switchable projects.
	for _, p := range projects {
		if p.Disabled {
			continue
		}
		name := p.Name
		if name == "" {
			name = p.Slug
		}
		if !match(name, p.Slug, p.ShortPrefix) {
			continue
		}
		sub := p.Slug
		if p.ShortPrefix != "" {
			sub = fmt.Sprintf("%s · %s", p.Slug, p.ShortPrefix)
		}
		out = append(out, PaletteItem{
			Kind:     PaletteProject,
			Key:      "proj:" + p.Slug,
			Title:    name,
			Subtitle: sub,
			Project:  p,
			Active:   p.Slug == curProject,
		})
	}

	// 4. Appearance commands (shown when query matches appearance terms).
	if ql != "" {
		themeOpts := []struct {
			mode  style.ThemeMode
			title string
			icon  *ui.SVG
			keys  []string
		}{
			{style.ThemeLight, "外观：浅色模式（暖瓷）", kit.IconSun, []string{"浅色", "亮色", "light", "theme", "外观", "主题"}},
			{style.ThemeDark, "外观：深色模式（石墨）", kit.IconMoon, []string{"深色", "暗色", "夜间", "dark", "theme", "外观", "主题"}},
			{style.ThemeSystem, "外观：跟随系统", kit.IconMonitor, []string{"跟随系统", "自动", "system", "auto", "theme", "外观", "主题"}},
		}
		for _, to := range themeOpts {
			if match(to.keys...) {
				out = append(out, PaletteItem{
					Kind:     PaletteTheme,
					Key:      "theme:" + string(to.mode),
					Title:    to.title,
					Subtitle: "外观",
					Shortcut: "⌘⇧D",
					Icon:     to.icon,
					Theme:    to.mode,
				})
			}
		}
	}

	return out
}

// ClampCursor keeps cursor in [0, n-1], or -1 when n == 0.
func ClampCursor(cur, n int) int {
	if n <= 0 {
		return -1
	}
	if cur < 0 {
		return 0
	}
	if cur >= n {
		return n - 1
	}
	return cur
}

// MoveCursor moves the palette selection by delta, wrapping around [0, n-1].
func MoveCursor(cur, delta, n int) int {
	if n <= 0 {
		return -1
	}
	cur = ClampCursor(cur, n)
	return (cur + delta%n + n) % n
}
