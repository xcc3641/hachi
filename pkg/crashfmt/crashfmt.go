// Package crashfmt renders crash API responses (pkg/api) as text tables and
// Markdown. The CLI prints with it; the console can import it for "copy as
// Markdown" so both produce the same text. Standard library only.
//
// Short-ID handling and the table layout follow crashlite's CLI
// (cmd/crashlite/format.go, cmd_issues.go, cmd_events.go @7ce0ebf, author
// Hugo), rewritten for pkg/api types.
package crashfmt

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// FrameMode selects the frames printed for a stack.
type FrameMode string

const (
	FramesInApp FrameMode = "in-app" // in-app frames only (all frames when none is in-app)
	FramesAll   FrameMode = "all"
)

// ParseFrameMode accepts "in-app" / "inapp" / "app" and "all".
func ParseFrameMode(s string) (FrameMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "in-app", "inapp", "app":
		return FramesInApp, true
	case "all":
		return FramesAll, true
	}
	return "", false
}

// Time formats Unix ms as "2006-01-02 15:04" in loc; "-" for 0.
func Time(ms int64, loc *time.Location) string {
	if ms == 0 {
		return "-"
	}
	if loc == nil {
		loc = time.UTC
	}
	return time.UnixMilli(ms).In(loc).Format("2006-01-02 15:04")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Truncate collapses whitespace and cuts s to n runes with "…".
func Truncate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}

// Bytes is a human size.
func Bytes(b int64) string {
	switch {
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(b)/(1<<10))
	}
	return fmt.Sprintf("%d B", b)
}

// StatusLabel is the status with its resolve mode:
// resolved(next after X), resolved(X), ignored(until …).
func StatusLabel(is api.Issue) string {
	switch {
	case is.Status == api.StatusResolved && is.ResolvedInNextRelease:
		if is.ResolvedInRelease != "" {
			return "resolved(next after " + is.ResolvedInRelease + ")"
		}
		return "resolved(next)"
	case is.Status == api.StatusResolved && is.ResolvedInRelease != "":
		return "resolved(" + is.ResolvedInRelease + ")"
	}
	return string(is.Status)
}

func newTab(w io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(w, 0, 4, 2, ' ', 0) }

// IssueTable prints one line per issue.
func IssueTable(w io.Writer, issues []api.Issue, loc *time.Location) {
	if len(issues) == 0 {
		fmt.Fprintln(w, "No issues.")
		return
	}
	tw := newTab(w)
	fmt.Fprintln(tw, "ID\tSTATUS\tLEVEL\tEVENTS\tUSERS\tLAST_SEEN\tRELEASE\tTITLE")
	for _, is := range issues {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\t%s\t%s\n", is.ShortID, Truncate(StatusLabel(is), 40), is.Level,
			is.Count, is.UserCount, Time(is.LastSeenMs, loc), Truncate(orDash(is.LastRelease), 28), Truncate(is.Title, 64))
	}
	_ = tw.Flush()
}

// IssueDetail prints an issue (GET /v1/issues/{ref}) and, when ev is set,
// its latest event's exception with the first n frames (mode).
func IssueDetail(w io.Writer, is api.Issue, ev *api.CrashEvent, n int, mode FrameMode, loc *time.Location) {
	fmt.Fprintf(w, "%s  %s\n\n", is.ShortID, is.Title)
	tw := newTab(w)
	fmt.Fprintf(tw, "Status:\t%s\n", StatusLabel(is))
	if is.RegressedAtMs > 0 {
		fmt.Fprintf(tw, "Regressed:\t%s in %s\n", Time(is.RegressedAtMs, loc), orDash(is.RegressedRelease))
	}
	if is.Status == api.StatusIgnored && (is.IgnoreUntilMs > 0 || is.IgnoreCountLimit > 0) {
		var parts []string
		if is.IgnoreUntilMs > 0 {
			parts = append(parts, "until "+Time(is.IgnoreUntilMs, loc))
		}
		if is.IgnoreCountLimit > 0 {
			parts = append(parts, strconv.FormatInt(is.IgnoreCountLimit, 10)+" more events")
		}
		fmt.Fprintf(tw, "Ignored:\t%s\n", strings.Join(parts, ", "))
	}
	fmt.Fprintf(tw, "Level / Platform:\t%s / %s\n", is.Level, orDash(is.Platform))
	fmt.Fprintf(tw, "Events / Users:\t%d / %d\n", is.Count, is.UserCount)
	fmt.Fprintf(tw, "First / Last seen:\t%s / %s\n", Time(is.FirstSeenMs, loc), Time(is.LastSeenMs, loc))
	fmt.Fprintf(tw, "First / Last release:\t%s / %s\n", orDash(is.FirstRelease), orDash(is.LastRelease))
	fmt.Fprintf(tw, "Culprit:\t%s\n", orDash(is.Culprit))
	if is.FingerprintCount > 0 {
		fmt.Fprintf(tw, "Fingerprints:\t%d\n", is.FingerprintCount)
	}
	fmt.Fprintf(tw, "Link:\t%s\n", api.IssueDeepLink(is.ShortID))
	_ = tw.Flush()
	if ev != nil {
		fmt.Fprintf(w, "\nLatest event %s  %s  %s\n", ev.EventID, Time(ev.TS, loc), orDash(ev.Release))
		exceptionText(w, *ev, mode, n)
	}
}

// HistoryTable prints issue_history entries.
func HistoryTable(w io.Writer, hs []api.IssueHistoryEntry, loc *time.Location) {
	if len(hs) == 0 {
		fmt.Fprintln(w, "No history.")
		return
	}
	tw := newTab(w)
	fmt.Fprintln(tw, "TIME\tKIND\tFROM\tTO\tRELEASE\tACTOR")
	for _, h := range hs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", Time(h.AtMs, loc), h.Kind, orDash(string(h.FromStatus)),
			orDash(string(h.ToStatus)), orDash(h.Release), orDash(h.Actor))
	}
	_ = tw.Flush()
}

// EventSummaries prints GET /v1/issues/{ref}/events rows.
func EventSummaries(w io.Writer, evs []api.CrashEventSummary, loc *time.Location) {
	if len(evs) == 0 {
		fmt.Fprintln(w, "No events.")
		return
	}
	tw := newTab(w)
	fmt.Fprintln(tw, "EVENT\tTIME\tLEVEL\tRELEASE\tENV\tUSER\tTITLE")
	for _, e := range evs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.EventID, Time(e.TS, loc), e.Level, Truncate(orDash(e.Release), 28),
			orDash(e.Environment), Truncate(orDash(e.UserID), 12), Truncate(e.Title, 60))
	}
	_ = tw.Flush()
}

// IssueTags prints GET /v1/issues/{ref}/tags: one row per key with its top
// values and their share of the counted events.
func IssueTags(w io.Writer, r api.IssueTagsResponse) {
	if len(r.Tags) == 0 {
		fmt.Fprintln(w, "No tags.")
		return
	}
	fmt.Fprintf(w, "%d events\n", r.Events)
	tw := newTab(w)
	fmt.Fprintln(tw, "KEY\tTOTAL\tTOP_VALUES")
	for _, t := range r.Tags {
		vals := make([]string, 0, len(t.Values))
		for _, v := range t.Values {
			pct := int64(0)
			if r.Events > 0 {
				pct = (v.Count*100 + r.Events/2) / r.Events
			}
			vals = append(vals, fmt.Sprintf("%s (%d%%)", Truncate(v.Value, 40), pct))
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\n", t.Key, t.Total, strings.Join(vals, ", "))
	}
	_ = tw.Flush()
}

// Releases prints GET /v1/releases rows.
func Releases(w io.Writer, rs []api.Release, loc *time.Location) {
	if len(rs) == 0 {
		fmt.Fprintln(w, "No releases.")
		return
	}
	tw := newTab(w)
	fmt.Fprintln(tw, "VERSION\tEVENTS\tISSUES\tNEW\tSYMBOLS\tFIRST_EVENT\tLAST_EVENT")
	for _, r := range rs {
		sym := string(r.Symbols)
		if n := len(r.MissingDebugIDs); n > 0 {
			sym += fmt.Sprintf(" (%d missing)", n)
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\t%s\t%s\n", r.Version, r.EventCount, r.IssueCount, r.NewIssues, sym,
			Time(r.FirstEventMs, loc), Time(r.LastEventMs, loc))
	}
	_ = tw.Flush()
}

// DebugFiles prints GET /v1/debug-files rows.
func DebugFiles(w io.Writer, fs []api.DebugFile, loc *time.Location) {
	if len(fs) == 0 {
		fmt.Fprintln(w, "No debug files.")
		return
	}
	tw := newTab(w)
	fmt.Fprintln(tw, "DEBUG_ID\tKIND\tNAME\tSIZE\tUPLOADED\tLAST_USED")
	for _, f := range fs {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", f.DebugID, f.Kind, Truncate(orDash(f.Name), 40), Bytes(f.Size),
			Time(f.CreatedMs, loc), Time(f.LastUsedMs, loc))
	}
	_ = tw.Flush()
}

// --- frames ---

// PrimaryStack is the stack that names the event: the last exception with
// frames, else the crashed thread, else the first thread with frames.
func PrimaryStack(ev api.CrashEvent) *api.Stacktrace {
	for i := len(ev.Exceptions) - 1; i >= 0; i-- {
		if st := ev.Exceptions[i].Stacktrace; st != nil && len(st.Frames) > 0 {
			return st
		}
	}
	var first *api.Stacktrace
	for _, t := range ev.Threads {
		if t.Stacktrace == nil || len(t.Stacktrace.Frames) == 0 {
			continue
		}
		if t.Crashed {
			return t.Stacktrace
		}
		if first == nil {
			first = t.Stacktrace
		}
	}
	return first
}

// Frames returns a stack's frames crash site first, filtered by mode (all
// frames when mode is in-app and none is), at most n (n <= 0: all).
func Frames(st *api.Stacktrace, mode FrameMode, n int) []api.Frame {
	if st == nil {
		return nil
	}
	out := slices.Clone(st.Frames)
	slices.Reverse(out)
	if mode != FramesAll {
		var app []api.Frame
		for _, f := range out {
			if f.InApp {
				app = append(app, f)
			}
		}
		if len(app) > 0 {
			out = app
		}
	}
	if n > 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

// FrameLine is "function (file:line:col)", with the image offset for
// frames that are not symbolicated and the symbolication state when it is
// not ok.
func FrameLine(f api.Frame) string {
	fn := orDash(f.Function)
	if f.Function == "" {
		fn = "<unknown>"
	}
	loc := f.Filename
	if loc == "" {
		loc = f.Module
	}
	if loc == "" {
		loc = f.AbsPath
	}
	if loc == "" {
		loc = f.Package
	}
	if loc != "" && f.Lineno > 0 {
		loc += ":" + strconv.Itoa(f.Lineno)
		if f.Colno > 0 {
			loc += ":" + strconv.Itoa(f.Colno)
		}
	}
	s := fn
	if loc != "" {
		s += " (" + loc + ")"
	}
	if f.InstructionAddr != "" && f.Function == "" {
		s += " @" + f.InstructionAddr
	}
	if f.Symbolication != "" && f.Symbolication != api.SymOK {
		s += " [" + string(f.Symbolication) + "]"
	}
	return s
}

func exceptionHeader(e api.Exception) string {
	switch {
	case e.Type != "" && e.Value != "":
		return e.Type + ": " + e.Value
	case e.Type != "":
		return e.Type
	}
	return e.Value
}

// exceptionText prints the exception chain (last thrown first) with the
// primary stack's frames; a message event prints its message.
func exceptionText(w io.Writer, ev api.CrashEvent, mode FrameMode, n int) {
	for i := len(ev.Exceptions) - 1; i >= 0; i-- {
		e := ev.Exceptions[i]
		fmt.Fprintf(w, "%s\n", exceptionHeader(e))
		for _, f := range Frames(e.Stacktrace, mode, n) {
			fmt.Fprintf(w, "  %s %s\n", marker(f), FrameLine(f))
		}
	}
	if len(ev.Exceptions) == 0 {
		if ev.Message != "" {
			fmt.Fprintf(w, "%s\n", ev.Message)
		}
		for _, f := range Frames(PrimaryStack(ev), mode, n) {
			fmt.Fprintf(w, "  %s %s\n", marker(f), FrameLine(f))
		}
	}
}

func marker(f api.Frame) string {
	if f.InApp {
		return "*"
	}
	return " "
}

// --- event detail ---

type osCtx struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type deviceCtx struct {
	Model  string `json:"model"`
	Family string `json:"family"`
}

func ctxOf[T any](ev api.CrashEvent, name string) T {
	var v T
	if raw, ok := ev.Contexts[name]; ok {
		_ = json.Unmarshal(raw, &v)
	}
	return v
}

// facts are the environment rows shared by text and Markdown.
func facts(ev api.CrashEvent, loc *time.Location) [][2]string {
	rows := [][2]string{
		{"Event", ev.EventID},
		{"Issue", orDash(ev.ShortID)},
		{"Time", Time(ev.TS, loc)},
		{"Level", string(ev.Level)},
		{"Platform", orDash(ev.Platform)},
		{"Release", orDash(ev.Release)},
	}
	add := func(k, v string) {
		if v != "" {
			rows = append(rows, [2]string{k, v})
		}
	}
	add("Dist", ev.Dist)
	add("Environment", ev.Environment)
	o := ctxOf[osCtx](ev, "os")
	add("OS", strings.TrimSpace(o.Name+" "+o.Version))
	d := ctxOf[deviceCtx](ev, "device")
	add("Device", firstNonEmpty(d.Model, d.Family))
	if ev.SDK != nil {
		add("SDK", strings.TrimSpace(ev.SDK.Name+" "+ev.SDK.Version))
	}
	add("User", ev.DistinctID)
	add("Session", ev.SessionID)
	sym := string(ev.Symbolication)
	if len(ev.MissingDebugIDs) > 0 {
		sym += "; missing " + strings.Join(ev.MissingDebugIDs, ", ")
	}
	add("Symbolication", sym)
	return rows
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// EventText prints a crash event (GET /v1/events/{event_id}).
func EventText(w io.Writer, ev api.CrashEvent, mode FrameMode, loc *time.Location) {
	tw := newTab(w)
	for _, r := range facts(ev, loc) {
		fmt.Fprintf(tw, "%s:\t%s\n", r[0], r[1])
	}
	_ = tw.Flush()
	fmt.Fprintln(w)
	exceptionText(w, ev, mode, 0)
	if n := len(ev.Breadcrumbs); n > 0 {
		fmt.Fprintf(w, "\nBreadcrumbs (%d):\n", n)
		for _, b := range ev.Breadcrumbs {
			fmt.Fprintf(w, "  %s  %-10s %-7s %s\n", Time(b.TS, loc), orDash(firstNonEmpty(b.Category, b.Type)), orDash(string(b.Level)), Truncate(b.Message, 100))
		}
	}
	if len(ev.Tags) > 0 {
		fmt.Fprintln(w, "\nTags:")
		for _, k := range sortedKeys(ev.Tags) {
			fmt.Fprintf(w, "  %s = %s\n", k, ev.Tags[k])
		}
	}
	if len(ev.Attachments) > 0 {
		fmt.Fprintln(w, "\nAttachments:")
		for _, a := range ev.Attachments {
			fmt.Fprintf(w, "  %d  %s  %s  %s\n", a.ID, a.Filename, orDash(a.ContentType), Bytes(a.Size))
		}
	}
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// MaxMarkdownBreadcrumbs is how many of the latest breadcrumbs Markdown shows.
const MaxMarkdownBreadcrumbs = 20

// EventMarkdown writes an event as Markdown for an issue tracker or chat:
// a title, an environment table, the stack as a code block and the latest
// breadcrumbs.
func EventMarkdown(w io.Writer, ev api.CrashEvent, mode FrameMode, loc *time.Location) {
	title := ev.Title
	if title == "" {
		title = ev.Message
	}
	if ev.ShortID != "" {
		title = ev.ShortID + " · " + title
	}
	fmt.Fprintf(w, "### %s\n\n", mdText(title))
	fmt.Fprintln(w, "| | |")
	fmt.Fprintln(w, "|---|---|")
	for _, r := range facts(ev, loc) {
		fmt.Fprintf(w, "| %s | %s |\n", r[0], mdCell(r[1]))
	}
	if ev.ShortID != "" {
		fmt.Fprintf(w, "| Link | `%s` |\n", api.IssueDeepLink(ev.ShortID))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "```text")
	var b strings.Builder
	exceptionText(&b, ev, mode, 0)
	fmt.Fprint(w, strings.ReplaceAll(b.String(), "```", "'''"))
	fmt.Fprintln(w, "```")
	if n := len(ev.Breadcrumbs); n > 0 {
		crumbs := ev.Breadcrumbs
		if n > MaxMarkdownBreadcrumbs {
			crumbs = crumbs[n-MaxMarkdownBreadcrumbs:]
		}
		fmt.Fprintf(w, "\n**Breadcrumbs** (last %d of %d)\n\n", len(crumbs), n)
		fmt.Fprintln(w, "| Time | Category | Level | Message |")
		fmt.Fprintln(w, "|---|---|---|---|")
		for _, c := range crumbs {
			fmt.Fprintf(w, "| %s | %s | %s | %s |\n", Time(c.TS, loc), mdCell(firstNonEmpty(c.Category, c.Type)),
				mdCell(string(c.Level)), mdCell(Truncate(c.Message, 120)))
		}
	}
}

// mdCell escapes a table cell: pipes, newlines, backticks kept literal.
func mdCell(s string) string {
	if s == "" {
		return "-"
	}
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, "|", `\|`)
}

// mdText is one line of Markdown text.
func mdText(s string) string { return strings.Join(strings.Fields(s), " ") }
