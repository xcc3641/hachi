package grouping

import (
	"cmp"
	"slices"
)

// EvalEvent is one historical event for Evaluate: the partition it had in
// the old system (Issue) and the Input hachi groups it by.
type EvalEvent struct {
	ID      string // event id, for the report
	Project string // fingerprints are per project
	Issue   string // old issue id
	Title   string // old issue title
	Input   Input
	// Merged: the old issue went through a manual merge, so a split there
	// is not an algorithm disagreement.
	Merged bool
}

// EvalMiss is an event not attributed to its old issue.
type EvalMiss struct {
	Event       EvalEvent
	Result      Result
	MappedIssue string // the old issue its hachi fingerprint maps to
	MappedTitle string
}

// EvalGroup is a hachi fingerprint or an old issue with the other side's
// members, for merge / split listings.
type EvalGroup struct {
	Project string
	Key     string            // hachi fingerprint (merge) or old issue (split)
	Members map[string]int    // other side → event count
	Titles  map[string]string // old issue → title
	Merged  bool              // split of a manually merged issue
}

// EvalReport is the outcome of replaying old events through Compute.
type EvalReport struct {
	Events, Issues, Fingerprints int
	Correct                      int
	Rate                         float64 // Correct / Events
	TitleMatches                 int
	Misses                       []EvalMiss
	MergeErrors                  []EvalGroup // one fingerprint over several old issues
	Splits                       []EvalGroup // one old issue over several fingerprints
	ByVariant                    map[Variant]int
}

// Evaluate replays events and compares hachi's partition with the old one.
// Each fingerprint is mapped to the old issue holding most of its events
// (ties: the issue with the smaller id, for determinism); an event counts as
// correct when its fingerprint maps to its own issue.
func Evaluate(events []EvalEvent) EvalReport {
	type key struct{ project, fp string }
	results := make([]Result, len(events))
	byFP := map[key]map[string]int{}
	byIssue := map[key]map[string]int{} // (project, issue) → fp → n
	titles := map[string]string{}
	merged := map[string]bool{}
	rep := EvalReport{ByVariant: map[Variant]int{}}
	for i, ev := range events {
		r := Compute(ev.Input)
		results[i] = r
		rep.ByVariant[r.Variant]++
		k := key{ev.Project, r.Fingerprint}
		if byFP[k] == nil {
			byFP[k] = map[string]int{}
		}
		byFP[k][ev.Issue]++
		ik := key{ev.Project, ev.Issue}
		if byIssue[ik] == nil {
			byIssue[ik] = map[string]int{}
		}
		byIssue[ik][r.Fingerprint]++
		titles[ev.Issue] = ev.Title
		merged[ev.Issue] = merged[ev.Issue] || ev.Merged
		if r.Title == ev.Title {
			rep.TitleMatches++
		}
	}
	mapping := map[key]string{}
	for k, issues := range byFP {
		best, bestN := "", -1
		for is, n := range issues {
			if n > bestN || (n == bestN && is < best) {
				best, bestN = is, n
			}
		}
		mapping[k] = best
		if len(issues) > 1 {
			g := EvalGroup{Project: k.project, Key: k.fp, Members: issues, Titles: map[string]string{}}
			for is := range issues {
				g.Titles[is] = titles[is]
			}
			rep.MergeErrors = append(rep.MergeErrors, g)
		}
	}
	for k, fps := range byIssue {
		if len(fps) > 1 {
			rep.Splits = append(rep.Splits, EvalGroup{
				Project: k.project, Key: k.fp, Members: fps,
				Titles: map[string]string{k.fp: titles[k.fp]}, Merged: merged[k.fp],
			})
		}
	}
	for i, ev := range events {
		m := mapping[key{ev.Project, results[i].Fingerprint}]
		if m == ev.Issue {
			rep.Correct++
			continue
		}
		rep.Misses = append(rep.Misses, EvalMiss{Event: ev, Result: results[i], MappedIssue: m, MappedTitle: titles[m]})
	}
	rep.Events = len(events)
	rep.Issues = len(byIssue)
	rep.Fingerprints = len(byFP)
	if rep.Events > 0 {
		rep.Rate = float64(rep.Correct) / float64(rep.Events)
	}
	sortGroups := func(gs []EvalGroup) {
		slices.SortFunc(gs, func(a, b EvalGroup) int {
			return cmp.Or(cmp.Compare(a.Project, b.Project), cmp.Compare(a.Key, b.Key))
		})
	}
	sortGroups(rep.MergeErrors)
	sortGroups(rep.Splits)
	return rep
}
