package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// `hachi query …`: the analytics read API over HTTP (M1-6). docs/cli.md.

func init() {
	register("query", "analytics queries over HTTP: trends, funnel, retention, events, persons, crash-free, sql, event-names, property-keys", func(args []string) int {
		return queryMain(osEnv(), args)
	})
}

var queryVerbs = map[string]func(*cliEnv, []string) int{
	"trends":        queryTrends,
	"events":        queryEvents,
	"sql":           querySQL,
	"event-names":   queryEventNames,
	"property-keys": queryPropertyKeys,
}

func queryMain(e *cliEnv, args []string) int {
	if len(args) > 0 {
		if run, ok := queryVerbs[args[0]]; ok {
			return run(e, args[1:])
		}
	}
	names := make([]string, 0, len(queryVerbs))
	for n := range queryVerbs {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintf(e.stderr, "usage: hachi query <%s> [flags]   (docs/cli.md)\n", strings.Join(names, "|"))
	return exitUsage
}

// tzOf resolves --tz (default Asia/Tokyo).
func tzOf(name string) (string, *time.Location, error) {
	if name == "" {
		name = api.DefaultTZ
	}
	loc, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		return "", nil, usagef("unknown --tz %q", name)
	}
	return name, loc, nil
}

func parseWheres(ws []string) ([]api.Condition, error) {
	var out []api.Condition
	for _, w := range ws {
		c, err := parseWhere(w)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func measureOf(s string) (api.Measure, error) {
	switch s {
	case "count", "":
		return api.MeasureCount, nil
	case "users", "unique_users":
		return api.MeasureUniqueUsers, nil
	case "per_user":
		return api.MeasurePerUser, nil
	}
	return "", usagef("--measure must be count, users or per_user")
}

// --- trends ---

func queryTrends(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query trends", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var events, wheres multiFlag
	fl.Var(&events, "event", "event name; repeat for several series (none = all events)")
	fl.Var(&wheres, "where", "filter `prop op value`; repeatable, ANDed")
	measure := fl.String("measure", "count", "count | users | per_user")
	from := fl.String("from", "30d", "range start (30d, 2026-11-01, …)")
	to := fl.String("to", "", "range end, exclusive (default: end of the current interval)")
	interval := fl.String("interval", "day", "hour | day | week | month")
	tz := fl.String("tz", "", "IANA time zone for bucket borders (default Asia/Tokyo)")
	by := fl.String("by", "", "break down by a property (platform, plan, person:x)")
	limit := fl.Int("limit", 0, "breakdown values to keep (default 10, max 50)")
	env := fl.String("env", "", "environment: production | staging | debug")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	req, err := trendsRequest(e.now(), *measure, *from, *to, *interval, *tz, *by, *env, *limit, events, wheres)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	req.Filter.Project = c.project
	resp, err := c.c.Trends(e.ctx(), req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	_, loc, _ := tzOf(req.Filter.TZ)
	printTrends(e.stdout, resp, loc)
	return exitOK
}

// trendsRequest builds the request from flags (pure, tested).
func trendsRequest(now time.Time, measure, from, to, interval, tz, by, env string, limit int, events, wheres []string) (api.TrendsRequest, error) {
	var req api.TrendsRequest
	m, err := measureOf(measure)
	if err != nil {
		return req, err
	}
	iv := api.Interval(interval)
	switch iv {
	case api.IntervalHour, api.IntervalDay, api.IntervalWeek, api.IntervalMonth:
	default:
		return req, usagef("--interval must be hour, day, week or month")
	}
	tzName, loc, err := tzOf(tz)
	if err != nil {
		return req, err
	}
	f, err := filterOf(now, loc, tzName, from, to, env, wheres, func() int64 { return nextBoundary(now, iv, loc) })
	if err != nil {
		return req, err
	}
	req = api.TrendsRequest{Filter: f, Measure: m, Interval: iv, Limit: limit}
	for _, ev := range events {
		req.Series = append(req.Series, api.TrendSeriesSpec{Event: ev})
	}
	if len(req.Series) == 0 {
		req.Series = []api.TrendSeriesSpec{{}}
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

func filterOf(now time.Time, loc *time.Location, tz, from, to, env string, wheres []string, defTo func() int64) (api.Filter, error) {
	f := api.Filter{TZ: tz, Environment: env}
	var err error
	if f.FromMs, err = parseTime(from, loc, now, false); err != nil {
		return f, err
	}
	if to == "" {
		f.ToMs = defTo()
	} else if f.ToMs, err = parseTime(to, loc, now, true); err != nil {
		return f, err
	}
	if f.ToMs <= f.FromMs {
		return f, usagef("--to must be after --from")
	}
	if f.Where, err = parseWheres(wheres); err != nil {
		return f, err
	}
	return f, nil
}

func fmtNum(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', 3, 64)
}

func bucketLabel(ms int64, iv api.Interval, loc *time.Location) string {
	t := time.UnixMilli(ms).In(loc)
	switch iv {
	case api.IntervalHour:
		return t.Format("2006-01-02 15:04")
	case api.IntervalMonth:
		return t.Format("2006-01")
	}
	return t.Format("2006-01-02")
}

func printTrends(w io.Writer, r *api.TrendsResponse, loc *time.Location) {
	header := []string{"bucket"}
	for _, s := range r.Series {
		name := s.Event
		if name == "" {
			name = "(all events)"
		}
		if s.Breakdown != "" {
			name += " / " + s.Breakdown
		}
		header = append(header, name)
	}
	rows := make([][]string, 0, len(r.BucketsMs)+1)
	for i, b := range r.BucketsMs {
		row := []string{bucketLabel(b, r.Interval, loc)}
		for _, s := range r.Series {
			row = append(row, fmtNum(s.Values[i]))
		}
		rows = append(rows, row)
	}
	total := []string{"total"}
	for _, s := range r.Series {
		total = append(total, fmtNum(s.Total))
	}
	rows = append(rows, total)
	(&cliEnv{stdout: w}).table(header, rows)
}

// --- events ---

func queryEvents(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query events", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var events, wheres multiFlag
	fl.Var(&events, "event", "event name; repeatable (none = all)")
	fl.Var(&wheres, "where", "filter `prop op value`; repeatable")
	user := fl.String("user", "", "one person's distinct_id (merged anonymous ids included)")
	limit := fl.Int("limit", api.DefaultLimit, "events per page (max 1000)")
	cursor := fl.String("cursor", "", "next_cursor of the previous page")
	from := fl.String("from", "30d", "range start")
	to := fl.String("to", "", "range end, exclusive (default: now + 10 minutes)")
	tz := fl.String("tz", "", "IANA time zone for dates in --from / --to and the text output")
	env := fl.String("env", "", "environment")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	tzName, loc, err := tzOf(*tz)
	if err != nil {
		return e.fail(cf.json, err)
	}
	now := e.now()
	// Default end: a little past now (devices up to 10 min ahead are not
	// clock-corrected, D3). Not now + 1 day: the server scans backwards from
	// the end, and an empty first day would cost a segment.
	f, err := filterOf(now, loc, tzName, *from, *to, *env, wheres, func() int64 { return now.Add(10 * time.Minute).UnixMilli() })
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	f.Project = c.project
	resp, err := c.c.Events(e.ctx(), api.EventsRequest{Filter: f, Events: events, DistinctID: *user, Cursor: *cursor, Limit: *limit})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	rows := make([][]string, 0, len(resp.Events))
	for _, ev := range resp.Events {
		props, _ := json.Marshal(ev.Props)
		p := string(props)
		if p == "null" {
			p = "{}"
		}
		if len(p) > 80 {
			p = p[:77] + "..."
		}
		rows = append(rows, []string{time.UnixMilli(ev.TS).In(loc).Format("2006-01-02 15:04:05.000"), ev.Name, ev.DistinctID,
			orDash(ev.Platform), orDash(ev.AppVersion), p})
	}
	e.table([]string{"time", "event", "distinct_id", "platform", "app_version", "props"}, rows)
	if resp.NextCursor != "" {
		fmt.Fprintf(e.stdout, "\nnext page: --cursor %s\n", resp.NextCursor)
	}
	return exitOK
}

// --- sql ---

func querySQL(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query sql", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, false)
	maxRows := fl.Int("max-rows", 0, "row cap (default 10000, max 100000)")
	pos, ok := parseArgs(e, fl, args)
	if !ok {
		return exitUsage
	}
	var sql string
	switch {
	case len(pos) == 1 && pos[0] != "-":
		sql = pos[0]
	case len(pos) == 0 || len(pos) == 1:
		b, err := io.ReadAll(io.LimitReader(e.stdin, 1<<20))
		if err != nil {
			return e.fail(cf.json, err)
		}
		sql = string(b)
	default:
		return e.fail(cf.json, usagef("usage: hachi query sql '<SQL>' (or the SQL on stdin)"))
	}
	if strings.TrimSpace(sql) == "" {
		return e.fail(cf.json, usagef("no SQL given"))
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	resp, err := c.c.SQL(e.ctx(), api.SQLRequest{SQL: sql, MaxRows: *maxRows})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	header := make([]string, len(resp.Columns))
	for i, col := range resp.Columns {
		header[i] = col.Name
	}
	rows := make([][]string, len(resp.Rows))
	for i, r := range resp.Rows {
		rows[i] = make([]string, len(r))
		for k, v := range r {
			var s string
			if json.Unmarshal(v, &s) != nil {
				s = string(v)
			}
			rows[i][k] = s
		}
	}
	e.table(header, rows)
	note := fmt.Sprintf("\n%d rows, %d ms, read %d rows", len(resp.Rows), resp.ElapsedMs, resp.RowsRead)
	if resp.Truncated {
		note += " (truncated)"
	}
	fmt.Fprintln(e.stdout, note)
	return exitOK
}

// --- meta ---

func queryEventNames(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query event-names", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	search := fl.String("search", "", "substring, case-insensitive")
	limit := fl.Int("limit", 0, "max names (default 50)")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	resp, err := c.c.EventNames(e.ctx(), api.EventNamesRequest{Project: c.project, Search: *search, Limit: *limit})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	rows := make([][]string, len(resp.Names))
	for i, n := range resp.Names {
		rows[i] = []string{n.Name, strconv.FormatInt(n.Count30d, 10), fmtMs(n.LastSeenMs)}
	}
	e.table([]string{"event", "count_30d", "last_seen"}, rows)
	return exitOK
}

func queryPropertyKeys(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi query property-keys", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	event := fl.String("event", "", "only keys seen on this event")
	kind := fl.String("kind", "", "event | person (default both)")
	search := fl.String("search", "", "substring, case-insensitive")
	limit := fl.Int("limit", 0, "max keys (default 50)")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	c, err := e.connect(cf, true)
	if err != nil {
		return e.fail(cf.json, err)
	}
	resp, err := c.c.PropertyKeys(e.ctx(), api.PropertyKeysRequest{Project: c.project, Kind: api.PropKind(*kind), Event: *event, Search: *search, Limit: *limit})
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	rows := make([][]string, len(resp.Keys))
	for i, k := range resp.Keys {
		ts := make([]string, len(k.Types))
		for j, t := range k.Types {
			ts[j] = string(t)
		}
		rows[i] = []string{string(k.Kind), k.Name, strings.Join(ts, ",")}
	}
	e.table([]string{"kind", "key", "types"}, rows)
	return exitOK
}
