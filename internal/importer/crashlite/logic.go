package crashlite

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MapStatus is the crashlite → hachi issue status mapping (D11,
// §5): open → unresolved; regressed → unresolved + substatus regressed;
// resolved and ignored unchanged. sql/08_issues.sql does the same in SQL.
func MapStatus(legacy string) (status, substatus string) {
	switch legacy {
	case "open":
		return "unresolved", ""
	case "regressed":
		return "unresolved", "regressed"
	default:
		return legacy, ""
	}
}

// EventsWindow parses --events: "all" (zero, true), "none" (false), or
// "<N>d" (events with timestamp ≥ now − N days).
func EventsWindow(s string, now time.Time) (since time.Time, include bool, err error) {
	switch s = strings.TrimSpace(s); s {
	case "", "all":
		return time.Time{}, true, nil
	case "none":
		return time.Time{}, false, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	if !strings.HasSuffix(s, "d") || err != nil || n <= 0 {
		return time.Time{}, false, fmt.Errorf("--events %q: want all, none or <days>d (e.g. 90d)", s)
	}
	return now.AddDate(0, 0, -n), true, nil
}

// Claim is "an imported event of this issue grouped to this hachi
// fingerprint".
type Claim struct {
	ProjectID   int64
	Fingerprint string
	Source      string // computed | custom
	IssueID     int64
	ShortID     string
	FirstSeen   time.Time
	ShortNumber int64
	Events      int // events behind the claim (filled by ResolveClaims)
}

// FingerprintConflict is a hachi fingerprint produced by events of more than
// one old issue (clipapp-6 / clipapp-26), or already registered to another
// issue in hachi. New events with it go to Kept.
type FingerprintConflict struct {
	ProjectID   int64  `json:"project_id"`
	Fingerprint string `json:"fingerprint"`
	Kept        string `json:"kept"`   // short ID that owns the fingerprint
	Lost        string `json:"lost"`   // short ID whose events also produced it
	Events      int    `json:"events"` // events of Lost that produced it
	Reason      string `json:"reason"`
}

// ResolveClaims picks one issue per (project, fingerprint). Rule: the issue
// seen first (issues.first_seen) wins; ties go to the smaller short number,
// then the smaller id, so the result never depends on event order. The other
// issues are returned as conflicts; their events stay in their own issue.
func ResolveClaims(claims []Claim) (winners []Claim, conflicts []FingerprintConflict) {
	type key struct {
		p  int64
		fp string
	}
	byKey := map[key]map[int64]*Claim{}
	var order []key
	for _, c := range claims {
		k := key{c.ProjectID, c.Fingerprint}
		m := byKey[k]
		if m == nil {
			m = map[int64]*Claim{}
			byKey[k] = m
			order = append(order, k)
		}
		if cur := m[c.IssueID]; cur != nil {
			cur.Events++
			continue
		}
		cc := c
		cc.Events = 1
		m[c.IssueID] = &cc
	}
	for _, k := range order {
		cands := make([]Claim, 0, len(byKey[k]))
		for _, c := range byKey[k] {
			cands = append(cands, *c)
		}
		slices.SortFunc(cands, func(a, b Claim) int {
			if c := a.FirstSeen.Compare(b.FirstSeen); c != 0 {
				return c
			}
			if c := cmp.Compare(a.ShortNumber, b.ShortNumber); c != 0 {
				return c
			}
			return cmp.Compare(a.IssueID, b.IssueID)
		})
		winners = append(winners, cands[0])
		for _, l := range cands[1:] {
			conflicts = append(conflicts, FingerprintConflict{
				ProjectID: k.p, Fingerprint: k.fp, Kept: cands[0].ShortID, Lost: l.ShortID, Events: l.Events,
				Reason: "same hachi fingerprint from two crashlite issues; the one seen first keeps it",
			})
		}
	}
	return winners, conflicts
}

// FileAction is what the copy step does with one file.
type FileAction string

const (
	ActCopy    FileAction = "copy"    // missing or different size at the destination
	ActSkip    FileAction = "skip"    // destination has the same size: done before
	ActMissing FileAction = "missing" // not in the source (tar / directory)
)

// DecideCopy is the per-file rule of the copy step: copy unless the
// destination already has a file of the source's size (an earlier run or a
// resumed copy got there; a partial copy never has the final name).
func DecideCopy(srcSize int64, srcOK bool, dstSize int64, dstOK bool) FileAction {
	switch {
	case !srcOK:
		return ActMissing
	case dstOK && dstSize == srcSize:
		return ActSkip
	default:
		return ActCopy
	}
}
