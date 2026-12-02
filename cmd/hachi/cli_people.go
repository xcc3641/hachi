package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// M4-1 client commands: hachi query funnel / retention / persons / crash-free
// and hachi persons show / timeline. docs/cli.md.

func init() {
	queryVerbs["funnel"] = queryFunnel
	queryVerbs["retention"] = queryRetention
	queryVerbs["persons"] = queryPersons
	queryVerbs["crash-free"] = queryCrashFree
	queryVerbs["home"] = queryHome
	register("persons", "one person over HTTP: show <id>, timeline <id>", func(args []string) int {
		return personsMain(osEnv(), args)
	})
}

var personsVerbs = map[string]func(*cliEnv, []string) int{
	"show":     personsShow,
	"timeline": personsTimeline,
}

func personsMain(e *cliEnv, args []string) int {
	if len(args) > 0 {
		if run, ok := personsVerbs[args[0]]; ok {
			return run(e, args[1:])
		}
	}
	fmt.Fprintln(e.stderr, "usage: hachi persons <show|timeline> <distinct_id> [flags]   (docs/cli.md)")
	return exitUsage
}

var durArg = regexp.MustCompile(`^([1-9][0-9]{0,9})(ms|s|m|h|d|w)$`)

// parseWindow reads 7d, 24h, 30m, 90s, 500ms, 2w or plain milliseconds.
func parseWindow(s string) (int64, error) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		return n, nil
	}
	m := durArg.FindStringSubmatch(s)
	if m == nil {
		return 0, usagef("bad --window %q: want 7d, 24h, 30m, 90s, 500ms, 2w or milliseconds", s)
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	unit := map[string]int64{"ms": 1, "s": 1000, "m": 60_000, "h": 3_600_000, "d": 86_400_000, "w": 604_800_000}[m[2]]
	return n * unit, nil
}

// commonFilter is the filter flags of the M4-1 query commands.
type commonFilter struct {
	wheres          multiFlag
	from, to, tz    *string
	env             *string
	includeInternal *bool
}

func (c *commonFilter) register(fl *flag.FlagSet, defFrom string) {
	fl.Var(&c.wheres, "where", "filter `prop op value`; repeatable, ANDed (person:plan = pro for a user property)")
	c.from = fl.String("from", defFrom, "range start (30d, 2026-11-01, …)")
	c.to = fl.String("to", "", "range end, exclusive (default: end of today)")
	c.tz = fl.String("tz", "", "IANA time zone (default Asia/Tokyo)")
	c.env = fl.String("env", "", "environment: production | staging | debug")
	c.includeInternal = fl.Bool("include-internal", false, "include internal users (person property $internal = true)")
}

func (c *commonFilter) filter(now time.Time, iv api.Interval) (api.Filter, *time.Location, error) {
	tzName, loc, err := tzOf(*c.tz)
	if err != nil {
		return api.Filter{}, nil, err
	}
	f, err := filterOf(now, loc, tzName, *c.from, *c.to, *c.env, c.wheres, func() int64 { return nextBoundary(now, iv, loc) })
	f.IncludeInternal = *c.includeInternal
	return f, loc, err
}

func pct(n, of int64) string {
	if of == 0 {
		return "-"
	}
	return strconv.FormatFloat(100*float64(n)/float64(of), 'f', 1, 64) + "%"
}

// --- funnel ---

func queryFunnel(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query funnel", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var steps multiFlag
	fl.Var(&steps, "step", "event of the next step; repeat 2–10 times, in order")
	var cflt commonFilter
	cflt.register(fl, "30d")
	window := fl.String("window", "7d", "conversion window from step 1 (7d, 24h, 30m, ms)")
	by := fl.String("by", "", "break down by a property of the step-1 event (platform, plan, person:x)")
	limit := fl.Int("limit", 0, "breakdown values to keep (default 10, max 50)")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	req, err := funnelRequest(e.now(), &cflt, steps, *window, *by, *limit)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	req.Filter.Project = c.project
	resp, err := c.c.Funnel(e.ctx(), req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	printFunnel(e, resp)
	return exitOK
}

func funnelRequest(now time.Time, cflt *commonFilter, steps []string, window, by string, limit int) (api.FunnelRequest, error) {
	var req api.FunnelRequest
	if len(steps) < 2 {
		return req, usagef("give at least two --step")
	}
	w, err := parseWindow(window)
	if err != nil {
		return req, err
	}
	f, _, err := cflt.filter(now, api.IntervalDay)
	if err != nil {
		return req, err
	}
	req = api.FunnelRequest{Filter: f, WindowMs: w, Limit: limit}
	for _, s := range steps {
		req.Steps = append(req.Steps, api.FunnelStep{Event: s})
	}
	if by != "" {
		p, err := parseProp(by)
		if err != nil {
			return req, err
		}
		req.Breakdown = &p
	}
	return req, nil
}

func printFunnel(e *cliEnv, r *api.FunnelResponse) {
	groups := append([]api.FunnelGroup{r.Overall}, r.Breakdowns...)
	var rows [][]string
	for gi, g := range groups {
		label := "(all)"
		if gi > 0 {
			label = g.Breakdown
		}
		for k, s := range g.Steps {
			prev, first, med := "-", "-", "-"
			if k > 0 {
				prev, first = pct(s.Users, g.Steps[k-1].Users), pct(s.Users, g.Steps[0].Users)
				if s.MedianMsFromPrev > 0 {
					med = (time.Duration(s.MedianMsFromPrev) * time.Millisecond).String()
				}
			}
			rows = append(rows, []string{label, strconv.Itoa(k + 1), s.Event, strconv.FormatInt(s.Users, 10), prev, first, med})
		}
	}
	e.table([]string{"group", "step", "event", "users", "from_prev", "from_first", "median_from_prev"}, rows)
}

// --- retention ---

func queryRetention(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query retention", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	start := fl.String("start", "", "start (cohort) event, required")
	ret := fl.String("return", "", "return event (default: any event)")
	interval := fl.String("interval", "day", "day | week")
	periods := fl.Int("periods", 0, "periods after the cohort (default 7 days / 8 weeks, max 60)")
	by := fl.String("by", "", "break down by a property (currently: platform)")
	limit := fl.Int("limit", 0, "breakdown values to keep (default 10, max 50)")
	var cflt commonFilter
	cflt.register(fl, "14d")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	iv := api.Interval(*interval)
	if iv != api.IntervalDay && iv != api.IntervalWeek {
		return e.fail(cf.json, usagef("--interval must be day or week"))
	}
	if *start == "" {
		return e.fail(cf.json, usagef("--start is required"))
	}
	var bd *api.PropRef
	if *by != "" {
		p, err := parseProp(*by)
		if err != nil {
			return e.fail(cf.json, err)
		}
		bd = &p
	}
	f, loc, err := cflt.filter(e.now(), iv)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	f.Project = c.project
	resp, err := c.c.Retention(e.ctx(), api.RetentionRequest{Filter: f, StartEvent: *start, ReturnEvent: *ret, Interval: iv, Periods: *periods, Breakdown: bd, Limit: *limit})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	printRetention(e, resp, loc)
	return exitOK
}

func printRetention(e *cliEnv, r *api.RetentionResponse, loc *time.Location) {
	printTable := func(cohorts []api.RetentionCohort) {
		n := 0
		for _, c := range cohorts {
			n = max(n, len(c.Retained))
		}
		header := []string{"cohort", "users"}
		unit := "d"
		if r.Interval == api.IntervalWeek {
			unit = "w"
		}
		for k := 0; k < n; k++ {
			header = append(header, unit+strconv.Itoa(k))
		}
		rows := make([][]string, len(cohorts))
		for i, c := range cohorts {
			row := []string{bucketLabel(c.StartMs, api.IntervalDay, loc), strconv.FormatInt(c.Users, 10)}
			for k := 0; k < n; k++ {
				cell := ""
				if k < len(c.Retained) {
					cell = strconv.FormatInt(c.Retained[k], 10) + " (" + pct(c.Retained[k], c.Users) + ")"
				}
				row = append(row, cell)
			}
			rows[i] = row
		}
		e.table(header, rows)
	}
	if len(r.Breakdowns) == 0 {
		printTable(r.Cohorts)
		return
	}
	fmt.Fprintln(e.stdout, "(all)")
	printTable(r.Cohorts)
	for _, g := range r.Breakdowns {
		fmt.Fprintf(e.stdout, "\n%s\n", g.Breakdown)
		printTable(g.Cohorts)
	}
}

// --- persons ---

func queryPersons(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query persons", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var cflt commonFilter
	cflt.register(fl, "30d")
	search := fl.String("search", "", "distinct_id or alias prefix")
	event := fl.String("event", "", "only people who did this event in the range")
	limit := fl.Int("limit", api.DefaultLimit, "people per page (max 1000)")
	cursor := fl.String("cursor", "", "next_cursor of the previous page")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	f, loc, err := cflt.filter(e.now(), api.IntervalDay)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	f.Project = c.project
	resp, err := c.c.Persons(e.ctx(), api.PersonsRequest{Filter: f, Search: *search, Event: *event, Cursor: *cursor, Limit: *limit})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	rows := make([][]string, len(resp.Persons))
	for i, p := range resp.Persons {
		rows[i] = []string{p.DistinctID, yesNo(p.Identified), localMs(p.FirstSeenMs, loc), localMs(p.LastSeenMs, loc),
			strconv.FormatInt(p.EventCount, 10), orDash(strings.Join(p.Aliases, ","))}
	}
	e.table([]string{"distinct_id", "identified", "first_seen", "last_seen", "events", "aliases"}, rows)
	if resp.NextCursor != "" {
		fmt.Fprintf(e.stdout, "\nnext page: --cursor %s\n", resp.NextCursor)
	}
	return exitOK
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func localMs(ms int64, loc *time.Location) string {
	if ms == 0 {
		return "-"
	}
	return time.UnixMilli(ms).In(loc).Format("2006-01-02 15:04:05")
}

// --- crash-free ---

func queryCrashFree(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query crash-free", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var cflt commonFilter
	cflt.register(fl, "30d")
	limit := fl.Int("limit", 0, "versions to keep, by users (default 10)")
	unhandled := fl.Bool("unhandled", false, "count only unhandled crashes (handled = false)")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	f, _, err := cflt.filter(e.now(), api.IntervalDay)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	f.Project = c.project
	resp, err := c.c.CrashFree(e.ctx(), api.CrashFreeRequest{Filter: f, Limit: *limit, UnhandledOnly: *unhandled})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	rows := make([][]string, len(resp.Rows))
	for i, r := range resp.Rows {
		rate := "-"
		if r.CrashFreeRate != nil {
			rate = strconv.FormatFloat(100**r.CrashFreeRate, 'f', 2, 64) + "%"
		}
		rows[i] = []string{r.AppVersion, orDash(r.Build), orDash(r.Release), strconv.FormatInt(r.Users, 10),
			strconv.FormatInt(r.CrashedUsers, 10), rate, strconv.FormatInt(r.CrashEvents, 10)}
	}
	e.table([]string{"app_version", "build", "release", "users", "crashed_users", "crash_free", "crash_events"}, rows)
	return exitOK
}

// --- persons show / timeline ---

func onePersonArgs(e *cliEnv, fl *flag.FlagSet, args []string) (string, bool) {
	pos, ok := parseArgs(e, fl, args)
	if !ok {
		return "", false
	}
	if len(pos) != 1 || pos[0] == "" {
		fmt.Fprintf(e.stderr, "usage: %s <distinct_id> [flags]\n", fl.Name())
		return "", false
	}
	return pos[0], true
}

func personsShow(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi persons show", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	tz := fl.String("tz", "", "IANA time zone of the text output")
	id, ok := onePersonArgs(e, fl, args)
	if !ok {
		return exitUsage
	}
	_, loc, err := tzOf(*tz)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	p, err := c.c.Person(e.ctx(), id, api.PersonRequest{Project: c.project})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(p)
	}
	printPerson(e.stdout, p, loc)
	return exitOK
}

func printPerson(w io.Writer, p *api.Person, loc *time.Location) {
	tw := &cliEnv{stdout: w}
	tw.table([]string{"field", "value"}, [][]string{
		{"distinct_id", p.DistinctID},
		{"identified", yesNo(p.Identified)},
		{"aliases", orDash(strings.Join(p.Aliases, ","))},
		{"first_seen", localMs(p.FirstSeenMs, loc)},
		{"last_seen", localMs(p.LastSeenMs, loc)},
		{"events", strconv.FormatInt(p.EventCount, 10)},
		{"crashes", strconv.FormatInt(p.CrashCount, 10)},
	})
	fmt.Fprintln(w, "\nprops:", propsText(p.Props))
	anon := make([]string, 0, len(p.AliasProps))
	for a := range p.AliasProps {
		anon = append(anon, a)
	}
	sort.Strings(anon)
	for _, a := range anon {
		fmt.Fprintf(w, "props on %s: %s\n", a, propsText(p.AliasProps[a]))
	}
}

func propsText(m map[string]json.RawMessage) string {
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func personsTimeline(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi persons timeline", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	limit := fl.Int("limit", api.DefaultLimit, "items per page (max 1000)")
	cursor := fl.String("cursor", "", "next_cursor of the previous page")
	from := fl.String("from", "", "range start (default: 7 days before --to)")
	to := fl.String("to", "", "range end, exclusive (default: now + 10 minutes)")
	tz := fl.String("tz", "", "IANA time zone for dates and the text output")
	id, ok := onePersonArgs(e, fl, args)
	if !ok {
		return exitUsage
	}
	_, loc, err := tzOf(*tz)
	if err != nil {
		return e.fail(cf.json, err)
	}
	req := api.TimelineRequest{Cursor: *cursor, Limit: *limit}
	now := e.now()
	if *from != "" {
		if req.FromMs, err = parseTime(*from, loc, now, false); err != nil {
			return e.fail(cf.json, err)
		}
	}
	if *to != "" {
		if req.ToMs, err = parseTime(*to, loc, now, true); err != nil {
			return e.fail(cf.json, err)
		}
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	req.Project = c.project
	resp, err := c.c.PersonTimeline(e.ctx(), id, req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	printTimeline(e, resp, loc)
	return exitOK
}

func printTimeline(e *cliEnv, r *api.TimelineResponse, loc *time.Location) {
	rows := make([][]string, 0, len(r.Items))
	for _, it := range r.Items {
		t := time.UnixMilli(it.TS).In(loc).Format("2006-01-02 15:04:05.000")
		switch {
		case it.Crash != nil:
			c := it.Crash
			rows = append(rows, []string{t, "crash", orDash(c.ShortID) + " " + orDash(c.Title), orDash(string(c.Level)) + " " + orDash(c.Release)})
		case it.Event != nil:
			props, _ := json.Marshal(it.Event.Props)
			p := string(props)
			if p == "null" {
				p = "{}"
			}
			if len(p) > 60 {
				p = p[:57] + "..."
			}
			rows = append(rows, []string{t, "event", it.Event.Name, p})
		default:
			rows = append(rows, []string{t, string(it.Kind), "", ""})
		}
	}
	fmt.Fprintf(e.stdout, "person %s", r.Person.DistinctID)
	if len(r.Person.Aliases) > 0 {
		fmt.Fprintf(e.stdout, " (aliases %s)", strings.Join(r.Person.Aliases, ","))
	}
	if r.Partial {
		fmt.Fprint(e.stdout, " — partial: crashes only, ClickHouse unavailable")
	}
	fmt.Fprintln(e.stdout)
	e.table([]string{"time", "kind", "what", "detail"}, rows)
	if r.NextCursor != "" {
		fmt.Fprintf(e.stdout, "\nnext page: --cursor %s\n", r.NextCursor)
	}
}

// --- home summary ---

func queryHome(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query home", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, false)
	projects := fl.String("projects", "", "comma-separated project slugs (empty = all visible enabled projects)")
	tz := fl.String("tz", "", "IANA time zone (default Asia/Tokyo)")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	tzName, _, err := tzOf(*tz)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	resp, err := c.c.HomeSummary(e.ctx(), api.HomeSummaryRequest{Projects: strings.TrimSpace(*projects), TZ: tzName})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	printHomeSummary(e, resp)
	return exitOK
}

func printHomeSummary(e *cliEnv, r *api.HomeSummaryResponse) {
	var rows [][]string
	for _, p := range r.Projects {
		crashCol := "-"
		if p.Crash != nil {
			cf := "-"
			if p.Crash.CrashFreeRate != nil {
				cf = strconv.FormatFloat(100*(*p.Crash.CrashFreeRate), 'f', 2, 64) + "%"
			}
			crashCol = fmt.Sprintf("new:%d reg:%d cf:%s", p.Crash.New7, p.Crash.Regressed7, cf)
			if p.Crash.LatestVersion != "" {
				crashCol += " (" + p.Crash.LatestVersion + ")"
			}
		}
		for i, s := range p.Sources {
			var plats []string
			for _, pl := range s.Platforms {
				plats = append(plats, fmt.Sprintf("%s:%d/%d/%d", pl.Platform, pl.DAU, pl.WAU, pl.MAU))
			}
			cStr := ""
			if i == 0 {
				cStr = crashCol
			}
			rows = append(rows, []string{
				p.Project, string(s.Source),
				strconv.FormatInt(s.DAU, 10), strconv.FormatInt(s.WAU, 10), strconv.FormatInt(s.MAU, 10),
				orDash(strings.Join(plats, ", ")), cStr,
			})
		}
	}
	e.table([]string{"project", "source", "dau", "wau", "mau", "platforms (d/w/m)", "crash_7d"}, rows)
}
