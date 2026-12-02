package main

// `hachi issues …`, `hachi events show`, `hachi releases list`,
// `hachi debug-files list`, `hachi attachments get`: the crash API over HTTP
// (M3-5). docs/cli.md. Short-ID handling and the daily operations follow
// crashlite's CLI (cmd/crashlite/ref.go, issue_target.go, cmd_issues.go @7ce0ebf,
// author Hugo); output goes through pkg/crashfmt.

import (
	"flag"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

func init() {
	register("issues", "crash issues over HTTP: list, show, events, tags, history, resolve, unresolve, ignore", func(args []string) int {
		return verbMain(osEnv(), "issues", issueVerbs, args)
	})
	register("events", "crash events over HTTP: show <event_id|short ID> [--markdown]", func(args []string) int {
		return verbMain(osEnv(), "events", eventVerbs, args)
	})
	register("releases", "releases over HTTP: list (events, issues, symbols complete?)", func(args []string) int {
		return verbMain(osEnv(), "releases", releaseVerbs, args)
	})
	register("debug-files", "uploaded debug files over HTTP: list [--debug-id] [--kind]", func(args []string) int {
		return verbMain(osEnv(), "debug-files", debugFileVerbs, args)
	})
	register("attachments", "crash attachments over HTTP: get <id> -o <file>", func(args []string) int {
		return verbMain(osEnv(), "attachments", attachmentVerbs, args)
	})
}

type verbs = map[string]func(*cliEnv, []string) int

var issueVerbs = verbs{
	"list":      issuesList,
	"show":      issuesShow,
	"events":    issuesEvents,
	"tags":      issuesTags,
	"history":   issuesHistory,
	"resolve":   func(e *cliEnv, a []string) int { return issuesChange(e, "resolve", a) },
	"unresolve": func(e *cliEnv, a []string) int { return issuesChange(e, "unresolve", a) },
	"ignore":    func(e *cliEnv, a []string) int { return issuesChange(e, "ignore", a) },
}

func verbMain(e *cliEnv, cmd string, vs verbs, args []string) int {
	if len(args) > 0 {
		if run, ok := vs[args[0]]; ok {
			return run(e, args[1:])
		}
	}
	names := make([]string, 0, len(vs))
	for n := range vs {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintf(e.stderr, "usage: hachi %s <%s> [flags]   (docs/cli.md)\n", cmd, strings.Join(names, "|"))
	return exitUsage
}

// shortIDRe is a short ID (crashlite's grammar, case-insensitive): prefix, dash, number.
var shortIDRe = regexp.MustCompile(`^([A-Za-z0-9]+(?:-[A-Za-z0-9]+)*)-([1-9][0-9]{0,17})$`)

// normalizeIssueRef checks an issue argument: a numeric id or a short ID,
// upper-cased (clipapp-3 → CLIPAPP-3).
func normalizeIssueRef(ref string) (string, error) {
	s := strings.TrimSpace(ref)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		return s, nil
	}
	if m := shortIDRe.FindStringSubmatch(s); m != nil {
		return strings.ToUpper(m[1]) + "-" + m[2], nil
	}
	return "", usagef("%q is not an issue id or short ID (like CLIPAPP-26)", ref)
}

var eventIDRe = regexp.MustCompile(`^(?i:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

// isEventID reports whether s is a Sentry event id (32 hex or dashed UUID).
func isEventID(s string) bool { return eventIDRe.MatchString(strings.TrimSpace(s)) }

// issueStatusOf validates --status (open = unresolved, as in crashlite).
func issueStatusOf(s string) (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(s)); v {
	case "", "unresolved", "open":
		return string(api.StatusUnresolved), nil
	case "regressed", "resolved", "ignored", api.IssueStatusAll:
		return v, nil
	}
	return "", usagef("--status must be unresolved (open), regressed, resolved, ignored or all")
}

func issueSortOf(s string) (api.IssueSort, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "last_seen", "last-seen", "recent":
		return api.SortLastSeen, nil
	case "first_seen", "first-seen", "new":
		return api.SortFirstSeen, nil
	case "count", "events", "freq":
		return api.SortCount, nil
	case "user_count", "users":
		return api.SortUserCount, nil
	}
	return "", usagef("--sort must be last_seen, first_seen, count or users")
}

func levelOf(s string) (api.Level, error) {
	switch l := api.Level(strings.ToLower(strings.TrimSpace(s))); l {
	case "", api.LevelFatal, api.LevelError, api.LevelWarning, api.LevelInfo, api.LevelDebug:
		return l, nil
	}
	return "", usagef("--level must be fatal, error, warning, info or debug")
}

// issueListFlags are the flags of `issues list`.
type issueListFlags struct {
	status, level, env, release, platform, query, sort, cursor, from, to string
	unhandledOnly                                                        bool
	limit                                                                int
}

// issueListRequest builds the request from flags (pure, tested).
func issueListRequest(now time.Time, loc *time.Location, f issueListFlags) (api.IssueListRequest, error) {
	var req api.IssueListRequest
	var err error
	if req.Status, err = issueStatusOf(f.status); err != nil {
		return req, err
	}
	if req.Sort, err = issueSortOf(f.sort); err != nil {
		return req, err
	}
	if req.Level, err = levelOf(f.level); err != nil {
		return req, err
	}
	if f.limit < 0 || f.limit > 1000 {
		return req, usagef("--limit must be 1..1000")
	}
	if f.from != "" {
		if req.FromMs, err = parseTime(f.from, loc, now, false); err != nil {
			return req, err
		}
	}
	if f.to != "" {
		if req.ToMs, err = parseTime(f.to, loc, now, true); err != nil {
			return req, err
		}
	}
	if req.FromMs > 0 && req.ToMs > 0 && req.ToMs <= req.FromMs {
		return req, usagef("--to must be after --from")
	}
	req.Environment, req.Release, req.Platform, req.UnhandledOnly = f.env, f.release, strings.TrimSpace(f.platform), f.unhandledOnly
	req.Query, req.Cursor, req.Limit = strings.TrimSpace(f.query), f.cursor, f.limit
	return req, nil
}

func cliLoc() *time.Location {
	_, loc, _ := tzOf("")
	return loc
}

// --- issues list ---

func issuesList(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi issues list", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var f issueListFlags
	fl.StringVar(&f.status, "status", "unresolved", "unresolved (open; includes regressed) | regressed | resolved | ignored | all")
	fl.StringVar(&f.level, "level", "", "this level or more severe: fatal | error | warning | info | debug")
	fl.StringVar(&f.env, "env", "", "environment that has events of the issue")
	fl.StringVar(&f.release, "release", "", "release that has events of the issue")
	fl.StringVar(&f.platform, "platform", "", "platform or OS (ios, android, macos, flutter, …)")
	fl.BoolVar(&f.unhandledOnly, "unhandled-only", false, "only issues with unhandled exceptions (mechanism.handled = false)")
	fl.StringVar(&f.query, "query", "", "substring of title, culprit or short ID")
	fl.StringVar(&f.sort, "sort", "last_seen", "last_seen | first_seen | count | users")
	fl.StringVar(&f.from, "from", "", "last seen at or after (30d, 2026-11-01, …)")
	fl.StringVar(&f.to, "to", "", "last seen before")
	fl.IntVar(&f.limit, "limit", 0, "issues per page (default 50, max 1000)")
	fl.StringVar(&f.cursor, "cursor", "", "next_cursor of the previous page")
	allProjects := fl.Bool("all-projects", false, "ignore the default project: every project the token sees")
	if _, ok := parseArgs(e, fl, args); !ok {
		return exitUsage
	}
	req, err := issueListRequest(e.now(), cliLoc(), f)
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if !*allProjects {
		req.Project = c.project
	}
	resp, err := c.c.Issues(e.ctx(), req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	crashfmt.IssueTable(e.stdout, resp.Issues, cliLoc())
	if resp.NextCursor != "" {
		fmt.Fprintf(e.stdout, "\nmore: --cursor %s\n", resp.NextCursor)
	}
	return exitOK
}

// --- issues show / history ---

func oneRef(e *cliEnv, fl *flag.FlagSet, cf *connFlags, args []string) (string, int, bool) {
	pos, ok := parseArgs(e, fl, args)
	if !ok {
		return "", exitUsage, false
	}
	if len(pos) != 1 {
		return "", e.fail(cf.json, usagef("usage: %s <short ID|id>", fl.Name())), false
	}
	ref, err := normalizeIssueRef(pos[0])
	if err != nil {
		return "", e.fail(cf.json, err), false
	}
	return ref, 0, true
}

func issuesShow(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi issues show", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, false)
	frames := fl.Int("frames", 5, "in-app frames of the latest event to print (0 = all)")
	ref, code, ok := oneRef(e, fl, &cf, args)
	if !ok {
		return code
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	is, err := c.c.Issue(e.ctx(), ref)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(is)
	}
	var ev *api.CrashEvent
	if is.LatestEvent != nil {
		if ev, err = c.c.CrashEvent(e.ctx(), is.LatestEvent.EventID, api.CrashEventRequest{Project: is.Project}); err != nil {
			return e.fail(false, err)
		}
	}
	crashfmt.IssueDetail(e.stdout, *is, ev, *frames, crashfmt.FramesInApp, cliLoc())
	return exitOK
}

func issuesHistory(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi issues history", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, false)
	ref, code, ok := oneRef(e, fl, &cf, args)
	if !ok {
		return code
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	is, err := c.c.Issue(e.ctx(), ref)
	if err != nil {
		return e.fail(cf.json, err)
	}
	hs := is.History
	if hs == nil {
		hs = []api.IssueHistoryEntry{}
	}
	if cf.json {
		return e.printJSON(struct {
			History []api.IssueHistoryEntry `json:"history"`
		}{hs})
	}
	crashfmt.HistoryTable(e.stdout, hs, cliLoc())
	return exitOK
}

// --- issues events ---

func issuesEvents(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi issues events", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, false)
	var req api.IssueEventsRequest
	fl.StringVar(&req.Environment, "env", "", "only this environment")
	fl.StringVar(&req.Release, "release", "", "only this release")
	fl.IntVar(&req.Limit, "limit", 0, "events per page (default 50, max 1000)")
	fl.StringVar(&req.Cursor, "cursor", "", "next_cursor of the previous page")
	ref, code, ok := oneRef(e, fl, &cf, args)
	if !ok {
		return code
	}
	if req.Limit < 0 || req.Limit > 1000 {
		return e.fail(cf.json, usagef("--limit must be 1..1000"))
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	resp, err := c.c.IssueEvents(e.ctx(), ref, req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	crashfmt.EventSummaries(e.stdout, resp.Events, cliLoc())
	if resp.NextCursor != "" {
		fmt.Fprintf(e.stdout, "\nmore: --cursor %s\n", resp.NextCursor)
	}
	return exitOK
}

// issuesTags is `issues tags <ref>` (crashlite's `issues tags`): the tag
// distribution over the issue's newest events.
func issuesTags(e *cliEnv, args []string) int {
	fl := flag.NewFlagSet("hachi issues tags", flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, false)
	var req api.IssueTagsRequest
	fl.IntVar(&req.Limit, "limit", 0, "values per key (default 10, max 50)")
	ref, code, ok := oneRef(e, fl, &cf, args)
	if !ok {
		return code
	}
	if req.Limit < 0 || req.Limit > 50 {
		return e.fail(cf.json, usagef("--limit must be 1..50"))
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	resp, err := c.c.IssueTags(e.ctx(), ref, req)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.json {
		return e.printJSON(resp)
	}
	crashfmt.IssueTags(e.stdout, *resp)
	return exitOK
}
