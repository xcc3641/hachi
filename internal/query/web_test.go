package query

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/pkg/api"
)

func TestWebGolden(t *testing.T) {
	var out section
	pl, err := planWeb(api.WebRequest{Filter: flt()}, 7)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := pl.summaryStmt()
	out.add("summary", st)
	st, _ = pl.seriesStmt()
	out.add("series (day)", st)
	for _, k := range []api.WebRanking{api.WebPages, api.WebReferrers, api.WebUTMSource, api.WebCountries, api.WebEvents} {
		st, _ = pl.rankingStmt(api.WebTop{Kind: k, Limit: 5})
		out.add("ranking "+string(k), st)
	}
	f := flt(cond(api.PropEvent, "path", api.OpEq, injection), cond(api.PropColumn, "country", api.OpIn, []string{"JP", "US"}))
	f.Environment = "production"
	pl, err = planWeb(api.WebRequest{Filter: f, Interval: api.IntervalHour, Top: []api.WebTop{{Kind: api.WebDevices}}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	st, _ = pl.seriesStmt()
	out.add("series (hour, filters, injection)", st)
	st, _ = pl.rankingStmt(pl.top[0])
	out.add("ranking devices (filters)", st)
	golden(t, "web", out.b.String())

	bad := map[string]api.WebRequest{
		"week":      {Filter: flt(), Interval: api.IntervalWeek},
		"ranking":   {Filter: flt(), Top: []api.WebTop{{Kind: "nope"}}},
		"twice":     {Filter: flt(), Top: []api.WebTop{{Kind: api.WebPages}, {Kind: api.WebPages}}},
		"limit":     {Filter: flt(), Top: []api.WebTop{{Kind: api.WebPages, Limit: 101}}},
		"bad where": {Filter: flt(cond(api.PropEvent, "a`b", api.OpEq, 1))},
		"no range":  {Filter: api.Filter{Project: "p"}},
	}
	for name, req := range bad {
		if _, err := planWeb(req, 7); err == nil || err.Code != api.CodeInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type webEv struct {
	id                         int
	ts, name, user, visit      string
	country, source            string
	path, ref, utm, br, os, dv string
}

// TestWebIntegration: a hand-counted data set (Tokyo days 11-20 and 11-21,
// previous period 11-18 … 11-19), one row re-delivered, one non-web event,
// one imported Umami row.
func TestWebIntegration(t *testing.T) {
	conn := migrated(t)
	ctx := context.Background()
	const p = 5
	evs := []webEv{
		{1, "2026-11-20T01:00:00Z", "$pageview", "w_a", "v1", "JP", "", "/", "google.com", "x", "Chrome", "iOS", "mobile"},
		{2, "2026-11-20T01:00:30Z", "signup", "w_a", "v1", "JP", "", "/", "google.com", "x", "Chrome", "iOS", "mobile"},
		{3, "2026-11-20T01:02:00Z", "$pageview", "w_a", "v1", "JP", "", "/pricing", "", "", "Chrome", "iOS", "mobile"},
		{4, "2026-11-21T03:00:00Z", "$pageview", "w_a", "v2", "JP", "", "/", "", "", "Chrome", "iOS", "mobile"},
		{5, "2026-11-20T16:00:00Z", "$pageview", "w_b", "v3", "US", "", "/pricing", "reddit.com", "reddit", "Safari", "macOS", "laptop"},
		{6, "2026-11-20T16:00:10Z", "$pageview", "w_b", "v3", "US", "", "/pricing", "", "", "Safari", "macOS", "laptop"},
		{7, "2026-11-21T10:00:00Z", "$pageview", "u_c", "v4", "DE", "umami", "/blog", "", "", "Firefox", "Windows", "desktop"},
		{8, "2026-11-19T05:00:00Z", "$pageview", "w_a", "v0", "JP", "", "/", "", "", "Chrome", "iOS", "mobile"},                          // previous period
		{9, "2026-11-21T15:00:00Z", "$pageview", "w_a", "v5", "JP", "", "/", "", "", "Chrome", "iOS", "mobile"},                          // = 11-22 00:00 JST, out
		{5, "2026-11-20T16:00:00Z", "$pageview", "w_b", "v3", "US", "", "/pricing", "reddit.com", "reddit", "Safari", "macOS", "laptop"}, // re-delivered
	}
	var rows []ch.EventRow
	for _, e := range evs {
		ts := at(e.ts)
		props := map[string]any{"path": e.path, "referrer_domain": e.ref, "browser": e.br, "os": e.os, "device": e.dv}
		if e.utm != "" {
			props["utm_source"] = e.utm
		}
		b, _ := json.Marshal(props)
		rows = append(rows, ch.EventRow{ProjectID: p, EventID: evID(p, e.id), TS: ts, ClientTS: ts, ReceivedAt: ts,
			Name: e.name, DistinctID: e.user, SessionID: e.visit, Platform: "web", OS: e.os, Environment: "production",
			Country: e.country, Props: string(b), ImportSource: e.source})
	}
	app := at("2026-11-20T05:00:00Z")
	rows = append(rows, ch.EventRow{ProjectID: p, EventID: evID(p, 99), TS: app, ClientTS: app, ReceivedAt: app,
		Name: "$pageview", DistinctID: "w_a", SessionID: "v1", Platform: "ios", Props: `{"path":"/"}`})
	if err := ch.InsertEvents(ctx, conn, rows); err != nil {
		t.Fatal(err)
	}
	h := New(Options{CH: conn, User: "hachi"})
	from := at("2026-11-20T00:00:00+09:00").UnixMilli()
	to := at("2026-11-22T00:00:00+09:00").UnixMilli()
	run := func(f api.Filter, top ...api.WebTop) *api.WebResponse {
		t.Helper()
		f.Project, f.FromMs, f.ToMs = "p", from, to
		r, err := h.Web(ctx, p, api.WebRequest{Filter: f, Top: top})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }

	r := run(api.Filter{})
	if got := js(r.Summary); got != `{"pageviews":6,"events":1,"visitors":3,"visits":4,"bounces":2,"bounce_rate":0.5,"avg_visit_ms":32500}` {
		t.Errorf("summary %s", got)
	}
	if got := js(r.Previous); got != `{"pageviews":1,"events":0,"visitors":1,"visits":1,"bounces":1,"bounce_rate":1,"avg_visit_ms":0}` || r.PreviousFromMs != from-(to-from) {
		t.Errorf("previous %s", got)
	}
	if js(r.Pageviews) != "[2,4]" || js(r.Visitors) != "[1,3]" {
		t.Errorf("tokyo series %v %v", r.Pageviews, r.Visitors)
	}
	if js(r.Visits) != "[1,3]" || js(r.AvgVisitMs) != "[120000,3333]" || len(r.BounceRate) != 2 || r.BounceRate[0] != 0 || r.BounceRate[1] < 0.66 || r.BounceRate[1] > 0.67 {
		t.Errorf("tokyo visit series visits=%v bounce=%v avg=%v", r.Visits, r.BounceRate, r.AvgVisitMs)
	}
	want := map[api.WebRanking]string{
		api.WebPages:     `[{"value":"/pricing","pageviews":3,"visitors":2},{"value":"/","pageviews":2,"visitors":1},{"value":"/blog","pageviews":1,"visitors":1}]`,
		api.WebReferrers: `[{"value":"","pageviews":2,"visitors":2},{"value":"google.com","pageviews":2,"visitors":1},{"value":"reddit.com","pageviews":2,"visitors":1}]`,
		api.WebUTMSource: `[{"value":"reddit","pageviews":2,"visitors":1},{"value":"x","pageviews":2,"visitors":1}]`,
		api.WebCountries: `[{"value":"JP","pageviews":3,"visitors":1},{"value":"US","pageviews":2,"visitors":1},{"value":"DE","pageviews":1,"visitors":1}]`,
		api.WebBrowsers:  `[{"value":"Chrome","pageviews":3,"visitors":1},{"value":"Safari","pageviews":2,"visitors":1},{"value":"Firefox","pageviews":1,"visitors":1}]`,
		api.WebDevices:   `[{"value":"mobile","pageviews":3,"visitors":1},{"value":"laptop","pageviews":2,"visitors":1},{"value":"desktop","pageviews":1,"visitors":1}]`,
		api.WebEvents:    `[{"value":"signup","pageviews":0,"visitors":1,"events":1}]`,
		api.WebUTMMedium: `[]`,
	}
	if len(r.Rankings) != len(api.WebRankings) {
		t.Fatalf("%d rankings", len(r.Rankings))
	}
	for _, rk := range r.Rankings {
		if w, ok := want[rk.Kind]; ok && js(rk.Rows) != w {
			t.Errorf("%s\n got %s\nwant %s", rk.Kind, js(rk.Rows), w)
		}
	}
	// Limits apply per ranking.
	if r := run(api.Filter{}, api.WebTop{Kind: api.WebPages, Limit: 1}); len(r.Rankings) != 1 || len(r.Rankings[0].Rows) != 1 {
		t.Errorf("limit: %+v", r.Rankings)
	}

	// UTC cut: 11-19 (from 15:00), 11-20, 11-21.
	utc := run(api.Filter{TZ: "UTC"})
	if js(utc.Pageviews) != "[0,4,2]" || js(utc.Visitors) != "[0,2,2]" || js(utc.Visits) != "[0,2,2]" || js(utc.BounceRate) != "[0,0,1]" || js(utc.AvgVisitMs) != "[0,65000,0]" {
		t.Errorf("utc series pv=%v vis=%v visits=%v bounce=%v avg=%v", utc.Pageviews, utc.Visitors, utc.Visits, utc.BounceRate, utc.AvgVisitMs)
	}
	// Filters: an event property and a column.
	mob := run(api.Filter{Where: []api.Condition{cond(api.PropEvent, "device", api.OpEq, "mobile")}})
	if got := js(mob.Summary); got != `{"pageviews":3,"events":1,"visitors":1,"visits":2,"bounces":1,"bounce_rate":0.5,"avg_visit_ms":60000}` {
		t.Errorf("device = mobile: %s", got)
	}
	us := run(api.Filter{Where: []api.Condition{cond(api.PropColumn, "country", api.OpEq, "US")}})
	if us.Summary.Pageviews != 2 || us.Summary.Visitors != 1 || us.Summary.Visits != 1 || us.Summary.Bounces != 0 {
		t.Errorf("country = US: %+v", us.Summary)
	}
}
