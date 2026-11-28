// Package notify is the console's system notifications (U8): every minute
// it asks every paired server for the newest issues and the regressed
// ones, and shows a notification for each it has not seen; a click opens
// the issue on its server (the notification's ID is its deep link,
// hachi://issue/<short ID>?server=<origin>).
//
// Decide, which says what to notify, is pure and tested. What it remembers
// (Mark: the newest time seen, and the issues at that time) lives in
// notify.json of the user data directory, per server. The first poll of a
// server only takes the marks: no history is notified.
package notify

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/xcc3641/hachi/pkg/api"
)

// Prefs are the settings page's switches.
type Prefs struct {
	Enabled   bool `json:"enabled"`
	ErrorOnly bool `json:"error_only"` // only fatal and error issues
}

// DefaultPrefs: on, errors only.
var DefaultPrefs = Prefs{Enabled: true, ErrorOnly: true}

// Mark is how far a kind of event was seen: the newest time, and the
// issues seen at exactly that time (two issues can share a millisecond).
type Mark struct {
	Ms  int64   `json:"ms"`
	IDs []int64 `json:"ids,omitempty"`
}

// after says whether an event of issue id at ms is past the mark.
func (m Mark) after(id, ms int64) bool {
	return ms > m.Ms || (ms == m.Ms && !slices.Contains(m.IDs, id))
}

// take moves the mark over an event.
func (m *Mark) take(id, ms int64) {
	switch {
	case ms > m.Ms:
		m.Ms, m.IDs = ms, []int64{id}
	case ms == m.Ms && !slices.Contains(m.IDs, id):
		m.IDs = append(m.IDs, id)
	}
}

// State is what one server's polls remember.
type State struct {
	Init bool `json:"init"` // the first poll took the marks
	New  Mark `json:"new"`  // first_seen of new issues
	Reg  Mark `json:"reg"`  // regressed_at of regressions
}

// Notice is one notification to show.
type Notice struct {
	ID       string // the deep link a click opens; also the system's ID
	Title    string
	Subtitle string
	Body     string
	Group    string // project slug
}

// MaxNotices is the most notifications one poll shows; past it, one sums
// them up and opens the issue list of the newest one's project.
const MaxNotices = 3

// Decide compares what the server listed (the newest issues by
// first_seen, and the regressed ones) with st, and returns the new state
// and what to notify: issues first seen after the mark, and regressions
// after theirs (an issue that regresses again is notified again). The
// first call only takes the marks. Off or filtered-out issues move the
// marks too, so turning notifications on later notifies nothing old.
func Decide(st State, p Prefs, newest, regressed []api.Issue) (State, []Notice) {
	type hit struct {
		is  api.Issue
		ms  int64
		reg bool
	}
	var hits []hit
	st.New.IDs = slices.Clone(st.New.IDs)
	st.Reg.IDs = slices.Clone(st.Reg.IDs)
	next := st
	for _, is := range newest {
		if is.FirstSeenMs <= 0 {
			continue
		}
		if st.New.after(is.ID, is.FirstSeenMs) {
			hits = append(hits, hit{is, is.FirstSeenMs, false})
		}
		next.New.take(is.ID, is.FirstSeenMs)
	}
	for _, is := range regressed {
		if is.Status != api.StatusRegressed || is.RegressedAtMs <= 0 {
			continue
		}
		if st.Reg.after(is.ID, is.RegressedAtMs) {
			hits = append(hits, hit{is, is.RegressedAtMs, true})
		}
		next.Reg.take(is.ID, is.RegressedAtMs)
	}
	if !st.Init {
		next.Init = true
		return next, nil
	}
	if !p.Enabled {
		return next, nil
	}
	// Newest first; one notice per issue, a regression over its creation.
	slices.SortStableFunc(hits, func(a, b hit) int {
		if a.ms != b.ms {
			return int(b.ms - a.ms)
		}
		return int(b.is.ID - a.is.ID)
	})
	var out []Notice
	seen := map[int64]bool{}
	for _, h := range hits {
		if seen[h.is.ID] || (p.ErrorOnly && !severe(h.is.Level)) {
			continue
		}
		if !h.reg && slices.ContainsFunc(hits, func(o hit) bool { return o.reg && o.is.ID == h.is.ID }) {
			continue
		}
		seen[h.is.ID] = true
		out = append(out, notice(h.is, h.reg))
	}
	if len(out) > MaxNotices {
		n := len(out)
		out = []Notice{{
			ID:    "hachi://project/" + url.PathEscape(out[0].Group) + "/issues",
			Title: fmt.Sprintf("%d 个新 issue 或回归", n),
			Body:  summaryBody(out),
			Group: out[0].Group,
		}}
	}
	return next, out
}

// severe: fatal and error (and no level, which the server stores as error).
func severe(l api.Level) bool {
	return l == api.LevelFatal || l == api.LevelError || l == ""
}

func notice(is api.Issue, reg bool) Notice {
	kind, rel := "新 issue", is.FirstRelease
	if reg {
		kind, rel = "回归", is.RegressedRelease
		if rel == "" {
			rel = is.LastRelease
		}
	}
	parts := []string{is.ShortID, fmt.Sprintf("%d 次", is.Count)}
	if v := Version(rel); v != "" {
		parts = append(parts, v)
	}
	title := strings.TrimSpace(is.Title)
	if title == "" {
		title = is.ShortID
	}
	return Notice{
		ID:       api.IssueDeepLink(is.ShortID),
		Title:    title,
		Subtitle: kind + " · " + is.Project,
		Body:     strings.Join(parts, " · "),
		Group:    is.Project,
	}
}

func summaryBody(ns []Notice) string {
	var ids []string
	for i, n := range ns {
		if i == MaxNotices {
			ids = append(ids, "…")
			break
		}
		id, _ := strings.CutPrefix(n.ID, "hachi://issue/")
		ids = append(ids, id)
	}
	return strings.Join(ids, "、")
}

// Tag says which server notices came from: a click opens them there
// (?server= on the link), and with more than one server paired the
// subtitle starts with its name.
func Tag(ns []Notice, src Source) []Notice {
	out := make([]Notice, len(ns))
	for i, n := range ns {
		n.ID = ServerLink(n.ID, src.Server)
		if src.Label && src.Name != "" {
			if n.Subtitle == "" {
				n.Subtitle = src.Name
			} else {
				n.Subtitle = src.Name + " · " + n.Subtitle
			}
		}
		out[i] = n
	}
	return out
}

// ServerLink adds ?server=<origin> to a deep link.
func ServerLink(link, server string) string {
	if server == "" || link == "" {
		return link
	}
	sep := "?"
	if strings.Contains(link, "?") {
		sep = "&"
	}
	return link + sep + "server=" + url.QueryEscape(server)
}

// Version is a release without its package: com.acme.tide@1.5.1+27 →
// 1.5.1+27.
func Version(release string) string {
	if _, v, ok := strings.Cut(release, "@"); ok {
		return v
	}
	return release
}
