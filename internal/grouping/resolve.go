// Regression gating ported from crashlite internal/storage/resolve_in_release.go
// @7ce0ebf (author: Hugo), rewritten as pure functions over a release list
// instead of SQL. Rules: crashlite docs/resolve-in-release.md.

package grouping

import (
	"cmp"
	"errors"
	"slices"
	"strings"
)

// Status is an issue's stored status. Regressed is a sub-state of
// unresolved (IssueState.Regressed), as in the issues table.
type Status string

const (
	StatusUnresolved Status = "unresolved"
	StatusResolved   Status = "resolved"
	StatusIgnored    Status = "ignored"
)

// IssueState is the part of an issue the lifecycle rules read and write.
type IssueState struct {
	Status    Status
	Regressed bool // substatus = regressed (only with StatusUnresolved)

	// Resolution: ResolvedInRelease set → resolved in that release. With
	// ResolvedInNextRelease it holds the snapshot of the latest release at
	// resolve time ("" when the project had none).
	ResolvedInRelease     string
	ResolvedInNextRelease bool
	ResolvedAtMs          int64

	RegressedAtMs    int64
	RegressedRelease string

	// Ignore: until a time and / or until N more events.
	IgnoreUntilMs    int64
	IgnoreCountLimit int64
	IgnoreCount      int64 // events seen since ignoring
}

// Release is one row of the project's releases table, for ordering
// releases that do not parse as versions.
type Release struct {
	Version       string
	DateReleaseMs int64 // crashlite deployed_at
	DateCreatedMs int64 // crashlite created_at
}

// EventFacts is what Decide needs about a new event of the issue.
type EventFacts struct {
	Release     string
	TimestampMs int64     // event timestamp
	NowMs       int64     // processing time; regressed_at, ignore expiry
	Releases    []Release // the project's releases (time fallback)
}

// HistoryKind is the issue_history row to write ("" = none).
type HistoryKind string

const (
	HistoryNone          HistoryKind = ""
	HistoryCreated       HistoryKind = "created"
	HistoryStatusChanged HistoryKind = "status_changed"
	HistoryRegressed     HistoryKind = "regressed"
)

// Decision is the outcome of one event on an existing issue.
type Decision struct {
	Next         IssueState
	Regressed    bool // resolved → unresolved + regressed; fire the regression alert
	KeptResolved bool // resolved in a release, event from an older one: count only
	KeptIgnored  bool // still ignored (IgnoreCount advanced when limited)
	Unignored    bool // ignore expired (time or count): back to unresolved, no alert
	History      HistoryKind
	// LateEvent: the event happened before the issue was resolved (an
	// offline SDK sending late). Informational: the rules still regress on
	// it, as crashlite does.
	LateEvent bool
}

// Decide applies the lifecycle rules to a new event of an issue.
func Decide(st IssueState, ev EventFacts) Decision {
	d := Decision{Next: st}
	now := ev.NowMs
	if now == 0 {
		now = ev.TimestampMs
	}
	switch st.Status {
	case StatusResolved:
		d.LateEvent = st.ResolvedAtMs > 0 && ev.TimestampMs > 0 && ev.TimestampMs < st.ResolvedAtMs
		if !ShouldRegress(st, ev.Release, ev.Releases) {
			d.KeptResolved = true
			return d
		}
		d.Regressed = true
		d.History = HistoryRegressed
		d.Next.Status = StatusUnresolved
		d.Next.Regressed = true
		d.Next.RegressedAtMs = now
		d.Next.RegressedRelease = strings.TrimSpace(ev.Release)
		d.Next.ResolvedInRelease = ""
		d.Next.ResolvedInNextRelease = false
		return d
	case StatusIgnored:
		expired := st.IgnoreUntilMs > 0 && now >= st.IgnoreUntilMs
		if st.IgnoreCountLimit > 0 {
			d.Next.IgnoreCount = st.IgnoreCount + 1
			expired = expired || d.Next.IgnoreCount >= st.IgnoreCountLimit
		}
		if !expired {
			d.KeptIgnored = true
			return d
		}
		d.Unignored = true
		d.History = HistoryStatusChanged
		d.Next.Status = StatusUnresolved
		d.Next.Regressed = false
		d.Next.IgnoreUntilMs, d.Next.IgnoreCountLimit, d.Next.IgnoreCount = 0, 0, 0
		return d
	default: // unresolved (regressed or not), or unknown: count only
		return d
	}
}

// ShouldRegress decides whether an event of release eventRelease regresses
// a resolved issue (crashlite shouldRegressOnRelease):
//   - plain resolve: always;
//   - version-gated resolve and the event has no release: never;
//   - in next release with no snapshot: any release;
//   - in next release: strictly newer than the snapshot;
//   - in release: the same release or newer;
//   - releases that cannot be ordered: no.
func ShouldRegress(st IssueState, eventRelease string, releases []Release) bool {
	target := strings.TrimSpace(st.ResolvedInRelease)
	if target == "" && !st.ResolvedInNextRelease {
		return true
	}
	eventRelease = strings.TrimSpace(eventRelease)
	if eventRelease == "" {
		return false
	}
	if st.ResolvedInNextRelease {
		if target == "" {
			return true
		}
		c, known := CompareReleases(eventRelease, target, releases)
		return known && c > 0
	}
	c, known := CompareReleases(eventRelease, target, releases)
	return known && c >= 0
}

// CompareReleases orders two releases: by version + build when both parse
// and share a package, else by the releases table (deployed, then created);
// a release missing from the table is newer than one in it (it was not seen
// yet when the other was). known is false when nothing orders them.
func CompareReleases(a, b string, releases []Release) (c int, known bool) {
	if c, ok := CompareReleaseVersions(a, b); ok {
		return c, true
	}
	ra, okA := findRelease(releases, a)
	rb, okB := findRelease(releases, b)
	switch {
	case okA && okB:
		return cmp.Or(cmp.Compare(ra.DateReleaseMs, rb.DateReleaseMs), cmp.Compare(ra.DateCreatedMs, rb.DateCreatedMs)), true
	case okA:
		return -1, true
	case okB:
		return 1, true
	}
	return 0, false
}

func findRelease(rs []Release, v string) (Release, bool) {
	for _, r := range rs {
		if r.Version == v {
			return r, true
		}
	}
	return Release{}, false
}

// LatestRelease is the snapshot "resolve in next release" stores
// (crashlite latestReleaseForIssue). issueRelease is the release of the
// issue's latest event (or its first_release). Releases sharing its package
// are preferred so a project with an iOS and an Android version line does
// not cross-compare. Among the candidates the newest by version wins, by
// time when versions do not order; the issue's own release wins when it is
// newer than all of them. "" when there is nothing.
func LatestRelease(issueRelease string, releases []Release) string {
	issueRelease = strings.TrimSpace(issueRelease)
	all := slices.Clone(releases)
	slices.SortStableFunc(all, func(a, b Release) int { // deployed DESC, created DESC
		return cmp.Or(cmp.Compare(b.DateReleaseMs, a.DateReleaseMs), cmp.Compare(b.DateCreatedMs, a.DateCreatedMs))
	})
	if len(all) > 200 {
		all = all[:200]
	}
	candidates := all
	if pkg := ReleasePackage(issueRelease); pkg != "" {
		var matched []Release
		for _, r := range all {
			if ReleasePackage(r.Version) == pkg {
				matched = append(matched, r)
			}
		}
		if len(matched) > 0 {
			candidates = matched
		}
	}
	if len(candidates) == 0 {
		return issueRelease
	}
	best := candidates[0]
	for _, r := range candidates[1:] {
		if c, ok := CompareReleaseVersions(r.Version, best.Version); ok {
			if c > 0 {
				best = r
			}
			continue
		}
		if cmp.Or(cmp.Compare(r.DateReleaseMs, best.DateReleaseMs), cmp.Compare(r.DateCreatedMs, best.DateCreatedMs)) > 0 {
			best = r
		}
	}
	if issueRelease != "" {
		if c, ok := CompareReleaseVersions(issueRelease, best.Version); ok && c > 0 {
			return issueRelease
		}
	}
	return best.Version
}

// Action is a status change requested by a person (console / CLI / API).
type Action string

const (
	ActionResolve              Action = "resolve"                 // plain: any new event regresses
	ActionResolveInRelease     Action = "resolve_in_release"      // older releases keep reporting quietly
	ActionResolveInNextRelease Action = "resolve_in_next_release" // snapshot of the latest release
	ActionIgnore               Action = "ignore"
	ActionUnresolve            Action = "unresolve"
)

// ResolveRequest is one normalized status change (from api.IssueChange:
// status resolved + resolved_in_release → ActionResolveInRelease, …).
type ResolveRequest struct {
	Action           Action
	Release          string // ActionResolveInRelease
	IgnoreUntilMs    int64  // ActionIgnore
	IgnoreCountLimit int64  // ActionIgnore
	NowMs            int64

	// For ActionResolveInNextRelease.
	IssueRelease string
	Releases     []Release
}

// HistoryEntry is the issue_history row of a status change.
type HistoryEntry struct {
	Kind                  HistoryKind
	From, To              Status
	ResolvedInRelease     string
	ResolvedInNextRelease bool
}

// ActionFor maps a normalized status change (api.IssueChange: status,
// resolved_in_release, in_next_release) to an Action. A release together with
// in-next-release is a conflict (crashlite answers 400).
func ActionFor(status Status, release string, inNextRelease bool) (Action, error) {
	release = strings.TrimSpace(release)
	if release != "" && inNextRelease {
		return "", ErrConflictingRelease
	}
	switch status {
	case StatusResolved:
		switch {
		case inNextRelease:
			return ActionResolveInNextRelease, nil
		case release != "":
			return ActionResolveInRelease, nil
		}
		return ActionResolve, nil
	case StatusIgnored, StatusUnresolved:
		if release != "" || inNextRelease {
			return "", ErrReleaseNeedsResolve
		}
		if status == StatusIgnored {
			return ActionIgnore, nil
		}
		return ActionUnresolve, nil
	}
	return "", ErrUnknownAction
}

var (
	ErrConflictingRelease  = errors.New("grouping: resolved_in_release and in_next_release are exclusive")
	ErrReleaseNeedsResolve = errors.New("grouping: a release needs status resolved")
	ErrUnknownAction       = errors.New("grouping: unknown status action")
	ErrReleaseMissing      = errors.New("grouping: resolve in release needs a release")
	ErrBadIgnore           = errors.New("grouping: ignore limits must not be negative")
)

// ApplyResolve returns the issue state after a person's status change and
// the history row to write. Every manual change clears the regressed
// sub-state and the other mode's fields; ignoring resets the ignore count.
func ApplyResolve(cur IssueState, req ResolveRequest) (IssueState, HistoryEntry, error) {
	next := IssueState{ // keep the facts, reset the mode fields
		ResolvedAtMs:     cur.ResolvedAtMs,
		RegressedAtMs:    cur.RegressedAtMs,
		RegressedRelease: cur.RegressedRelease,
	}
	switch req.Action {
	case ActionResolve, ActionResolveInRelease, ActionResolveInNextRelease:
		next.Status = StatusResolved
		next.ResolvedAtMs = req.NowMs
		switch req.Action {
		case ActionResolveInRelease:
			rel := strings.TrimSpace(req.Release)
			if rel == "" {
				return cur, HistoryEntry{}, ErrReleaseMissing
			}
			next.ResolvedInRelease = rel
		case ActionResolveInNextRelease:
			next.ResolvedInNextRelease = true
			next.ResolvedInRelease = LatestRelease(req.IssueRelease, req.Releases)
		}
	case ActionIgnore:
		if req.IgnoreUntilMs < 0 || req.IgnoreCountLimit < 0 {
			return cur, HistoryEntry{}, ErrBadIgnore
		}
		next.Status = StatusIgnored
		next.IgnoreUntilMs = req.IgnoreUntilMs
		next.IgnoreCountLimit = req.IgnoreCountLimit
	case ActionUnresolve:
		next.Status = StatusUnresolved
	default:
		return cur, HistoryEntry{}, ErrUnknownAction
	}
	h := HistoryEntry{
		Kind:                  HistoryStatusChanged,
		From:                  cur.Status,
		To:                    next.Status,
		ResolvedInRelease:     next.ResolvedInRelease,
		ResolvedInNextRelease: next.ResolvedInNextRelease,
	}
	return next, h, nil
}
