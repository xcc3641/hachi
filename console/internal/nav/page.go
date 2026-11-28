// Package nav is how pages plug into the console: the Page a page
// package exports, the PageContext the shell gives it, the path and
// deep-link matching (pure, tested), and the global time range.
//
// Adding a page = a package console/internal/pages/<name> exporting
// Page, plus one line in console/internal/pages/pages.go.
package nav

import (
	"context"
	"net/url"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/servers"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// Group is the sidebar section a page is listed in.
type Group int

const (
	GroupNone      Group = iota // not in the sidebar (issue detail, pair)
	GroupAnalytics              // 分析
	GroupCrash                  // 崩溃
	GroupAdmin                  // 管理
	GroupDev                    // 开发, shown with HACHI_CONSOLE_DEV=1
	GroupHome                   // above the sections, no title (总览)
)

// Groups in sidebar order.
var Groups = []Group{GroupHome, GroupAnalytics, GroupCrash, GroupAdmin, GroupDev}

func (g Group) Title() string {
	switch g {
	case GroupAnalytics:
		return "分析"
	case GroupCrash:
		return "崩溃"
	case GroupAdmin:
		return "管理"
	case GroupDev:
		return "开发"
	}
	return ""
}

// AppearanceLabels are the theme choices: follow the system, light, dark.
var AppearanceLabels = []string{"跟随系统", "浅色", "深色"}

// View builds a page, every frame. A page's state lives in the closure
// Build returned.
type View func(c *ui.Context)

// Page is what a page package exports.
type Page struct {
	ID    string  // "issues"; also the default path "/issues"
	Title string  // sidebar and top bar
	Icon  *ui.SVG // sidebar; nil for none
	Group Group
	// Path is the router pattern when it is not "/"+ID: {name} takes one
	// part of the path, read with PageContext.Param.
	Path string
	// Parent is the ID of the sidebar item lit while this page shows, for
	// pages outside the sidebar (the issue detail lights "issues").
	Parent string
	// Links are the deep-link patterns the page answers, without
	// "hachi://": "issue/{ref}" for hachi://issue/CLIPAPP-26. Their
	// params fill the page's Path; a param named "project" switches the
	// current project instead.
	Links []string
	// Sources is what the top bar's source switcher offers on this page
	// (D33); zero = no switcher. Read the current one with
	// PageContext.Source.
	Sources Sources
	// Global marks a page that is not about the current project (总览,
	// 设置): the top bar shows no star and no time range for it.
	Global bool
	// Build makes one instance of the page, once per path (an issue page
	// per ref), the first time it shows.
	Build func(pc PageContext) View
}

// Pattern is the page's router pattern.
func (p *Page) Pattern() string {
	if p.Path != "" {
		return p.Path
	}
	return "/" + p.ID
}

// PageContext is what the shell gives a page. Methods are for the main
// thread (the view, click handlers, and functions passed to Post).
type PageContext interface {
	// API is the session's client, nil when not paired. A 401 from any
	// of its requests sends the window back to the pair page by itself.
	API() *client.Client
	// Context is canceled when the page stops showing (another page, a
	// disconnect): requests made under it end with it.
	Context() context.Context
	// Post runs fn on the main thread and redraws, from any goroutine.
	Post(fn func())

	// Conn is the connection of the server the page shows (the current
	// one); Servers is the whole list.
	Conn() *conn.Conn
	Servers() Servers
	Me() *api.Me             // nil when unknown
	Server() *api.ServerInfo // nil until /v1/server answered
	Project() *api.Project   // current project; nil when there is none
	Projects() []api.Project // the ones the token may see
	// Starred is the server's starred projects (特别关注), in the order
	// they were starred; SetStarred adds or removes one. Kept in this
	// Mac's config, per server.
	Starred() []string
	SetStarred(slug string, on bool)
	// ProjectIcon is the icon of a project, nil while it loads or when
	// the project has none (kit.ProjectAvatar draws its initial then).
	ProjectIcon(slug string) ui.ImageSource
	Range() TimeRange // the top bar's time range
	// Source is the page's source in the top bar's switcher: SourceAll
	// (全部), api.SourceApp or api.SourceWeb. Put it in Filter.Source and
	// in the loader keys; under 全部 count people per source.
	Source() api.Source
	// Variant is the App variant chosen under App (D34): a key of
	// Project().Variants, or "" for all of them. Put it in Filter.Variant.
	Variant() string
	TZ() *time.Location       // the server's default query tz
	RefreshGen() int          // bumped by the refresh button / ⌘R
	Param(name string) string // a {name} of the page's Path
	Query() url.Values        // the page's query (pair: ?server=&code=)
	// Appearance is the theme choice, an index of AppearanceLabels; the
	// shell applies it each frame, so pages read colors from c.Theme()
	// and widgets.PaletteFor(c.Theme()).
	Appearance() *int

	Go(path string)         // push a page: "/trends", "/issues/CLIPAPP-26"
	OpenIssue(ref string)   // Go("/issues/<ref>")
	SetProject(slug string) // switch the current project
	Toast(msg string)       // a short note near the bottom
	ShowError(err error)    // the error bar above the page (nil hides it)
	Copy(text string)       // to the clipboard
}

// ServerView is one server of the list as the shell sees it.
type ServerView struct {
	servers.Server
	State   conn.State
	Me      *api.Me // nil until known
	Current bool
}

// Servers is the list of servers, for the switcher, the pair page and
// settings. Methods are for the main thread.
type Servers interface {
	List() []ServerView
	Current() ServerView
	// Switch shows another server: its projects, time range and page as it
	// left them. The others stay connected.
	Switch(id string)
	// Add adds a server (or finds the one at addr) and switches to it; an
	// unpaired one shows its pair page.
	Add(addr, name string) error
	Rename(id, name string) error
	SetEnv(id string, e servers.Env)
	SetNotify(id string, on bool)
	// Remove forgets a server and its token (an admin device revokes
	// itself on it first); not the last one.
	Remove(id string) error
	// Repair switches to a server and shows its pair page even while
	// paired; a pairing there replaces its token. CancelRepair goes back.
	Repair(id string)
	CancelRepair()
	Repairing() bool
}
