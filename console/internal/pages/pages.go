// Package pages lists every page of the console. Adding a page is a
// package under pages/ exporting Page, and one line here; the order is
// the sidebar's within each group.
package pages

import (
	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/pages/events"
	"github.com/xcc3641/hachi/console/internal/pages/funnel"
	"github.com/xcc3641/hachi/console/internal/pages/gallery"
	"github.com/xcc3641/hachi/console/internal/pages/home"
	"github.com/xcc3641/hachi/console/internal/pages/issue"
	"github.com/xcc3641/hachi/console/internal/pages/issues"
	"github.com/xcc3641/hachi/console/internal/pages/overview"
	"github.com/xcc3641/hachi/console/internal/pages/pair"
	"github.com/xcc3641/hachi/console/internal/pages/releases"
	"github.com/xcc3641/hachi/console/internal/pages/retention"
	"github.com/xcc3641/hachi/console/internal/pages/settings"
	"github.com/xcc3641/hachi/console/internal/pages/trends"
	"github.com/xcc3641/hachi/console/internal/pages/user"
	"github.com/xcc3641/hachi/console/internal/pages/users"
	"github.com/xcc3641/hachi/console/internal/pages/web"
)

// All is the registry the app runs with.
var All = nav.Registry{
	home.Page,
	issues.AllPage,
	overview.Page,
	trends.Page,
	funnel.Page,
	retention.Page,
	events.Page,
	users.Page,
	user.Page,
	web.Page,
	issues.Page,
	issue.Page,
	releases.Page,
	settings.Page,
	pair.Page,
	gallery.Page,
}

// Home is the page the main window opens on.
const Home = home.Path
