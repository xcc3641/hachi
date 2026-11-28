package main

import (
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
	"github.com/xcc3641/hachi/pkg/crashfmt"
)

// changeFlags are the flags of resolve / unresolve / ignore.
type changeFlags struct {
	inRelease     string
	inNextRelease bool
	until         string
	count         int64
}

// issuePatchFor builds the PATCH body of a verb (pure, tested). It mirrors
// crashlite's buildResolvePayload / buildIgnorePayload.
func issuePatchFor(verb string, f changeFlags, now time.Time, loc *time.Location) (api.IssuePatch, error) {
	var p api.IssuePatch
	inRelease := strings.TrimSpace(f.inRelease)
	if verb != "resolve" && (inRelease != "" || f.inNextRelease) {
		return p, usagef("--in-release / --in-next-release go with resolve")
	}
	if verb != "ignore" && (f.until != "" || f.count != 0) {
		return p, usagef("--until / --count go with ignore")
	}
	switch verb {
	case "resolve":
		if inRelease != "" && f.inNextRelease {
			return p, usagef("cannot specify both --in-release and --in-next-release")
		}
		p = api.IssuePatch{Status: api.StatusResolved, ResolvedInRelease: inRelease, InNextRelease: f.inNextRelease}
	case "unresolve":
		p = api.IssuePatch{Status: api.StatusUnresolved}
	case "ignore":
		p = api.IssuePatch{Status: api.StatusIgnored}
		if f.count < 0 {
			return p, usagef("--count must be positive")
		}
		p.IgnoreCount = f.count
		f = untilFuture(f, now)
		if f.until != "" {
			ms, err := parseTime(f.until, loc, now, false)
			if err != nil {
				return p, err
			}
			if ms <= now.UnixMilli() {
				return p, usagef("--until must be in the future")
			}
			p.IgnoreUntilMs = ms
		}
	default:
		return p, usagef("unknown verb %q", verb)
	}
	if _, err := p.Normalize(); err != nil {
		return p, usagef("%s", err.Message)
	}
	return p, nil
}

// issuesChange is `issues resolve|unresolve|ignore <ref…>`: one PATCH per
// issue, in order; stops at the first error. --project, when given, must be
// the project of every issue (checked before writing), as in crashlite.
func issuesChange(e *cliEnv, verb string, args []string) int {
	fl := flag.NewFlagSet("hachi issues "+verb, flag.ContinueOnError)
	var cf connFlags
	cf.register(fl, true)
	var f changeFlags
	if verb == "resolve" {
		fl.StringVar(&f.inRelease, "in-release", "", "resolve in this release: older releases keep reporting without regressing")
		fl.BoolVar(&f.inNextRelease, "in-next-release", false, "resolve in the release after the latest one seen now")
	}
	if verb == "ignore" {
		fl.StringVar(&f.until, "until", "", "ignore until this time (24h, 2026-12-01, RFC 3339)")
		fl.Int64Var(&f.count, "count", 0, "ignore until N more events")
	}
	pos, ok := parseArgs(e, fl, args)
	if !ok {
		return exitUsage
	}
	if len(pos) == 0 {
		return e.fail(cf.json, usagef("usage: hachi issues %s <short ID|id>…", verb))
	}
	refs := make([]string, len(pos))
	for i, p := range pos {
		r, err := normalizeIssueRef(p)
		if err != nil {
			return e.fail(cf.json, err)
		}
		refs[i] = r
	}
	patch, err := issuePatchFor(verb, f, e.now(), cliLoc())
	if err != nil {
		return e.fail(cf.json, err)
	}
	c, err := e.connect(cf, false)
	if err != nil {
		return e.fail(cf.json, err)
	}
	if cf.project != "" {
		for _, r := range refs {
			is, err := c.c.Issue(e.ctx(), r)
			if err != nil {
				return e.fail(cf.json, err)
			}
			if is.Project != cf.project && fmt.Sprint(is.ID) != cf.project {
				return e.fail(cf.json, usagef("issue %s is in project %q, not %q; nothing changed", is.ShortID, is.Project, cf.project))
			}
		}
	}
	out := api.IssueListResponse{Issues: []api.Issue{}}
	for _, r := range refs {
		is, err := c.c.UpdateIssue(e.ctx(), r, patch)
		if err != nil {
			if !cf.json && len(out.Issues) > 0 {
				fmt.Fprintf(e.stderr, "hachi: changed before the error: %s\n", shortIDs(out.Issues))
			}
			return e.fail(cf.json, err)
		}
		out.Issues = append(out.Issues, *is)
	}
	if cf.json {
		return e.printJSON(out)
	}
	for _, is := range out.Issues {
		fmt.Fprintf(e.stdout, "%s  %s\n", is.ShortID, crashfmt.StatusLabel(is))
	}
	return exitOK
}

// untilFuture reads a relative --until ("24h", "7d", "2w") as now + that,
// unlike --from where "7d" counts back.
func untilFuture(f changeFlags, now time.Time) changeFlags {
	u := strings.TrimSpace(f.until)
	if len(u) < 2 {
		return f
	}
	n := 0
	if _, err := fmt.Sscanf(u[:len(u)-1], "%d", &n); err != nil || fmt.Sprint(n) != u[:len(u)-1] || n <= 0 {
		return f
	}
	var d time.Duration
	switch u[len(u)-1] {
	case 'h':
		d = time.Duration(n) * time.Hour
	case 'd':
		d = time.Duration(n) * 24 * time.Hour
	case 'w':
		d = time.Duration(n) * 7 * 24 * time.Hour
	default:
		return f
	}
	f.until = now.Add(d).UTC().Format(time.RFC3339)
	return f
}

func shortIDs(is []api.Issue) string {
	s := make([]string, len(is))
	for i, x := range is {
		s[i] = x.ShortID
	}
	return strings.Join(s, " ")
}
