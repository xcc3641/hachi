package app

import (
	"context"
	"net/url"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/conn"
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/api/client"
)

// instance is one built page (one per path and server) and its
// PageContext: everything it reads is its server's.
type instance struct {
	s      *session
	page   *nav.Page // nil for the shell's own context
	path   string
	params map[string]string
	query  url.Values
	view   nav.View

	visit    context.Context
	endVisit context.CancelFunc
	seen     int // the frame it last showed in
}

var _ nav.PageContext = (*instance)(nil)

// show marks the instance shown this frame, starting a visit, and
// builds it the first time.
func (in *instance) show(c *ui.Context) {
	in.seen = in.s.a.frame
	if in.visit == nil {
		in.visit, in.endVisit = context.WithCancel(in.s.conn.Session())
	}
	if in.view == nil && in.page != nil {
		in.view = in.page.Build(in)
	}
	if in.view != nil {
		in.view(c)
	}
}

// stop ends the visit: its requests are canceled.
func (in *instance) stop() {
	if in.endVisit != nil {
		in.endVisit()
	}
	in.visit, in.endVisit = nil, nil
}

func (in *instance) API() *client.Client { return in.s.conn.API() }

func (in *instance) Context() context.Context {
	if in.visit == nil {
		return in.s.conn.Session()
	}
	return in.visit
}

func (in *instance) Post(fn func())                  { in.s.a.Post(fn) }
func (in *instance) Conn() *conn.Conn                { return in.s.conn }
func (in *instance) Servers() nav.Servers            { return serversAPI{in.s.a} }
func (in *instance) Me() *api.Me                     { return in.s.conn.Status().Me }
func (in *instance) Server() *api.ServerInfo         { return in.s.serverInfo() }
func (in *instance) Projects() []api.Project         { return in.s.projectList() }
func (in *instance) Starred() []string               { return in.s.starred() }
func (in *instance) SetStarred(slug string, on bool) { in.s.setStarred(slug, on) }
func (in *instance) ProjectIcon(slug string) ui.ImageSource {
	return in.s.icons.Get(slug)
}
func (in *instance) Range() nav.TimeRange { return in.s.rng }
func (in *instance) Source() api.Source   { return in.s.sourceOf(in.page) }
func (in *instance) Variant() string      { return in.s.variantOf(in.page) }
func (in *instance) TZ() *time.Location   { return in.s.tz }
func (in *instance) RefreshGen() int      { return in.s.a.refreshGen }
func (in *instance) Appearance() *int     { return &in.s.a.cfg.Appearance }
func (in *instance) Param(name string) string {
	return in.params[name]
}

func (in *instance) Query() url.Values {
	if in.query == nil {
		return url.Values{}
	}
	return in.query
}

func (in *instance) Project() *api.Project {
	for _, p := range in.s.projectList() {
		if p.Slug == in.s.project {
			return &p
		}
	}
	return nil
}

func (in *instance) Go(path string)         { in.s.Go(path) }
func (in *instance) OpenIssue(ref string)   { in.s.Go("/issues/" + url.PathEscape(ref)) }
func (in *instance) SetProject(slug string) { in.s.SetProject(slug) }
func (in *instance) ShowError(err error)    { in.s.errBar = err }
func (in *instance) Copy(text string)       { in.s.a.clips = append(in.s.a.clips, text) }

// Toast says which server it is about while the list has more than one:
// a change made on 线上 is never read as one on 本地.
func (in *instance) Toast(msg string) {
	if name := in.s.a.serverOf(in.s); name != "" {
		msg += " · " + name
	}
	in.s.a.toast(msg)
}
