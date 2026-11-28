package app

import (
	"net/http"

	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/legacylinks"
)

// fallback is the one catch-all "/" route (M4-7): a GET or HEAD of an old
// crashlite issue web link (/issues/<uuid>, /issues/<short ID> …) gets a
// page without data that opens hachi://issue/<short ID>; everything else
// gets the JSON 404. It must stay without a method: "GET /" would conflict
// with method-less patterns such as sentrycli's /api/0/… catch-alls.
func fallback(d *Deps) http.Handler {
	return &legacylinks.Handler{
		Lookup:   legacylinks.PGLookup(d.PG),
		Fallback: http.HandlerFunc(httpd.NotFound),
		Log:      d.Log,
	}
}
