package main

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// `hachi query web`: the web overview (POST /v1/query/web, M7-2).

func init() { queryVerbs["web"] = queryWeb }

func queryWeb(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query web", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var wheres multiFlag
	fl.Var(&wheres, "where", "filter `prop op value` (path, referrer_domain, device, country …); repeatable, ANDed")
	from := fl.String("from", "7d", "range start (7d, 2026-11-01, …)")
	to := fl.String("to", "", "range end, exclusive (default: end of the current interval)")
	interval := fl.String("interval", "day", "series buckets: hour | day")
	tz := fl.String("tz", "", "IANA time zone (default Asia/Tokyo)")
	top := fl.String("top", "", "rankings, comma-separated (default all): "+joinRankings())
	limit := fl.Int("limit", 0, "rows per ranking (default 10, max 100)")
	env := fl.String("env", "", "environment filter")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	req, err := webRequest(e.now(), *from, *to, *interval, *tz, *env, *top, *limit, wheres)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	req.Filter.Project = c.project
	resp, err := c.c.Web(e.ctx(), req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	printWeb(e.stdout, resp)
	return exitOK
}

func joinRankings() string {
	s := make([]string, len(api.WebRankings))
	for i, r := range api.WebRankings {
		s[i] = string(r)
	}
	return strings.Join(s, ",")
}

// webRequest builds the request from flags (pure, tested).
func webRequest(now time.Time, from, to, interval, tz, env, top string, limit int, wheres []string) (api.WebRequest, error) {
	var req api.WebRequest
	iv := api.Interval(interval)
	if iv != api.IntervalHour && iv != api.IntervalDay {
		return req, usagef("--interval must be hour or day")
	}
	tzName, loc, err := tzOf(tz)
	if err != nil {
		return req, err
	}
	f, err := filterOf(now, loc, tzName, from, to, env, wheres, func() int64 { return nextBoundary(now, iv, loc) })
	if err != nil {
		return req, err
	}
	req = api.WebRequest{Filter: f, Interval: iv}
	if limit < 0 || limit > api.WebMaxLimit {
		return req, usagef("--limit must be 1–%d", api.WebMaxLimit)
	}
	names := api.WebRankings
	if top != "" {
		names = nil
		for _, n := range strings.Split(top, ",") {
			k := api.WebRanking(strings.TrimSpace(n))
			if !k.Valid() {
				return req, usagef("--top: unknown ranking %q (%s)", n, joinRankings())
			}
			names = append(names, k)
		}
	}
	for _, k := range names {
		req.Top = append(req.Top, api.WebTop{Kind: k, Limit: limit})
	}
	return req, nil
}

func ratePct(v float64) string { return strconv.FormatFloat(v*100, 'f', 1, 64) + "%" }

// change is the relative change vs the previous period ("" without one).
func change(cur, prev int64) string {
	if prev == 0 {
		return ""
	}
	d := float64(cur-prev) / float64(prev) * 100
	return fmt.Sprintf(" (%+.1f%%)", d)
}

func printWeb(w io.Writer, r *api.WebResponse) {
	s, p := r.Summary, r.Previous
	fmt.Fprintf(w, "pageviews %d%s  visitors %d%s  visits %d%s  bounce %s  avg visit %s  events %d\n",
		s.Pageviews, change(s.Pageviews, p.Pageviews), s.Visitors, change(s.Visitors, p.Visitors),
		s.Visits, change(s.Visits, p.Visits), ratePct(s.BounceRate), (time.Duration(s.AvgVisitMs) * time.Millisecond).Round(time.Second), s.Events)
	for _, rk := range r.Rankings {
		fmt.Fprintf(w, "\n%s\n", rk.Kind)
		header := []string{"VALUE", "PAGEVIEWS", "VISITORS"}
		if rk.Kind == api.WebEvents {
			header = []string{"EVENT", "EVENTS", "VISITORS"}
		}
		rows := make([][]string, 0, len(rk.Rows))
		for _, x := range rk.Rows {
			v := x.Value
			if v == "" {
				v = "(none)"
			}
			n := x.Pageviews
			if rk.Kind == api.WebEvents {
				n = x.Events
			}
			rows = append(rows, []string{v, strconv.FormatInt(n, 10), strconv.FormatInt(x.Visitors, 10)})
		}
		(&cliEnv{stdout: w}).table(header, rows)
	}
}
