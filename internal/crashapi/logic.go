package crashapi

import (
	"strconv"
	"strings"

	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/pkg/api"
)

// Pure helpers: status mapping (D11), filters, cursors, refs.

// APIStatus maps the stored status + substatus to the contract status.
func APIStatus(status string, regressed bool) api.IssueStatus {
	if status == string(grouping.StatusUnresolved) && regressed {
		return api.StatusRegressed
	}
	return api.IssueStatus(status)
}

// StatusFilter maps the list filter to SQL terms: the stored status to
// match ("" = any) and whether only regressed ones count. unresolved
// includes regressed (D11); "" defaults to unresolved; "open" is crashlite's
// name for unresolved.
func StatusFilter(s string) (status string, onlyRegressed bool, err error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "open", string(api.StatusUnresolved):
		return string(grouping.StatusUnresolved), false, nil
	case string(api.StatusRegressed):
		return string(grouping.StatusUnresolved), true, nil
	case string(api.StatusResolved):
		return string(grouping.StatusResolved), false, nil
	case string(api.StatusIgnored):
		return string(grouping.StatusIgnored), false, nil
	case api.IssueStatusAll:
		return "", false, nil
	}
	return "", false, api.Errorf(api.CodeInvalidRequest, "status must be unresolved, regressed, resolved, ignored or all")
}

var levelOrder = []api.Level{api.LevelDebug, api.LevelInfo, api.LevelWarning, api.LevelError, api.LevelFatal}

// LevelsAtLeast lists the levels at least as severe as l ("" = nil, no filter).
func LevelsAtLeast(l api.Level) ([]string, error) {
	if l == "" {
		return nil, nil
	}
	for i, x := range levelOrder {
		if x == l {
			out := make([]string, 0, len(levelOrder)-i)
			for _, y := range levelOrder[i:] {
				out = append(out, string(y))
			}
			return out, nil
		}
	}
	return nil, api.Errorf(api.CodeInvalidRequest, "level must be fatal, error, warning, info or debug")
}

// SortColumn is the SQL key of an issue sort (an integer expression).
func SortColumn(s api.IssueSort) (string, error) {
	switch s {
	case "", api.SortLastSeen:
		return "floor(extract(epoch FROM i.last_seen) * 1000)::bigint", nil
	case api.SortFirstSeen:
		return "floor(extract(epoch FROM i.first_seen) * 1000)::bigint", nil
	case api.SortCount:
		return "i.event_count", nil
	case api.SortUserCount:
		return "i.user_count", nil
	}
	return "", api.Errorf(api.CodeInvalidRequest, "sort must be last_seen, first_seen, count or user_count")
}

// SortKey is the value of the sort column of an issue (for the next cursor).
func SortKey(s api.IssueSort, is api.Issue) int64 {
	switch s {
	case api.SortFirstSeen:
		return is.FirstSeenMs
	case api.SortCount:
		return is.Count
	case api.SortUserCount:
		return is.UserCount
	}
	return is.LastSeenMs
}

// Cursor is "<key>_<id>": key is a number, id a number or text.
type Cursor struct {
	Key int64
	ID  string
	Set bool
}

func (c Cursor) String() string { return strconv.FormatInt(c.Key, 10) + "_" + c.ID }

// ParseCursor reads a cursor ("" = none).
func ParseCursor(s string) (Cursor, error) {
	if s == "" {
		return Cursor{}, nil
	}
	k, id, ok := strings.Cut(s, "_")
	n, err := strconv.ParseInt(k, 10, 64)
	if !ok || err != nil || id == "" {
		return Cursor{}, api.Errorf(api.CodeInvalidRequest, "bad cursor")
	}
	return Cursor{Key: n, ID: id, Set: true}, nil
}

// Limit applies the wire default (50) and cap (1000).
func Limit(n int) (int, error) {
	switch {
	case n == 0:
		return 50, nil
	case n < 0 || n > 1000:
		return 0, api.Errorf(api.CodeInvalidRequest, "limit must be 1..1000")
	}
	return n, nil
}

// IssueRef is a parsed {ref}: a numeric id, or a short ID's prefix and number.
type IssueRef struct {
	ID     int64
	Prefix string
	Number int64
}

// ParseRef parses a numeric id or a short ID (case-insensitive). ok is false
// for anything else (answered 404 like a missing issue).
func ParseRef(ref string) (IssueRef, bool) {
	id, short := api.ParseIssueRef(strings.TrimSpace(ref))
	if id > 0 {
		return IssueRef{ID: id}, true
	}
	i := strings.LastIndexByte(short, '-')
	if i <= 0 {
		return IssueRef{}, false
	}
	n, err := strconv.ParseInt(short[i+1:], 10, 64)
	if err != nil || n <= 0 {
		return IssueRef{}, false
	}
	return IssueRef{Prefix: short[:i], Number: n}, true
}

// likePattern is a case-insensitive substring pattern with LIKE wildcards escaped.
func likePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// PlatformMatches expands a platform filter value into the lower-case
// platform / OS names it matches against issues.platform, crash_events.platform
// and crash_events.os. Empty input returns nil (no filter).
func PlatformMatches(raw string) []string {
	p := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
	if p == "" {
		return nil
	}
	switch p {
	case "ios", "iphoneos", "iphone os", "ipados", "ipad os":
		return []string{"ios", "ipados", "iphoneos", "iphone os", "ipad os"}
	case "android", "android os":
		return []string{"android", "android os"}
	case "macos", "mac os", "mac os x", "os x", "darwin":
		return []string{"macos", "mac os", "mac os x", "os x", "darwin"}
	case "web", "browser":
		return []string{"web", "browser", "javascript"}
	case "windows", "win", "win32", "windows nt":
		return []string{"windows", "win", "win32", "windows nt"}
	case "linux", "gnu/linux":
		return []string{"linux", "gnu/linux"}
	default:
		return []string{p}
	}
}

// ResolveRequestFor turns a normalized patch into grouping's request.
func ResolveRequestFor(c api.IssueChange, nowMs int64) (grouping.ResolveRequest, error) {
	a, err := grouping.ActionFor(grouping.Status(c.Status), c.ResolvedInRelease, c.InNextRelease)
	if err != nil {
		return grouping.ResolveRequest{}, api.Errorf(api.CodeInvalidRequest, "%s", strings.TrimPrefix(err.Error(), "grouping: "))
	}
	return grouping.ResolveRequest{
		Action: a, Release: c.ResolvedInRelease, NowMs: nowMs,
		IgnoreUntilMs: c.IgnoreUntilMs, IgnoreCountLimit: c.IgnoreCount,
	}, nil
}
