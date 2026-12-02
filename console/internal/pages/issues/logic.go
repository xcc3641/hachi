package issues

import (
	"fmt"
	"strings"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// The pure parts of the crash pages, shared by issues, issue and
// releases: how a status reads, relative times, the filter bar as a
// request, and the resolve actions as patches.

// Tone is the color a badge takes from the theme.
type Tone int

const (
	ToneNeutral Tone = iota
	ToneDanger
	ToneWarning
	ToneSuccess
	ToneMuted
)

// Badge is a status as a label and a tone. D11: a regression is
// unresolved, shown apart.
func Badge(is api.Issue) (string, Tone) {
	switch is.Status {
	case api.StatusRegressed:
		return "回归", ToneDanger
	case api.StatusResolved:
		switch {
		case is.ResolvedInNextRelease:
			return "已解决（下个版本）", ToneSuccess
		case is.ResolvedInRelease != "":
			return "已解决（" + ShortRelease(is.ResolvedInRelease) + "）", ToneSuccess
		}
		return "已解决", ToneSuccess
	case api.StatusIgnored:
		return "已忽略", ToneMuted
	}
	return "未解决", ToneWarning
}

// LevelTone is the tone of an event level.
func LevelTone(l api.Level) Tone {
	switch l {
	case api.LevelFatal, api.LevelError:
		return ToneDanger
	case api.LevelWarning:
		return ToneWarning
	}
	return ToneMuted
}

// RelTime is how long ago ms was, as 刚刚 / 5 分钟前 / 3 小时前 / 2 天前,
// then the date; "—" for 0. A time ahead of now (clock skew) is 刚刚.
func RelTime(now time.Time, ms int64, loc *time.Location) string {
	if ms == 0 {
		return "—"
	}
	t := time.UnixMilli(ms)
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d/time.Hour))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%d 天前", int(d/(24*time.Hour)))
	}
	if loc == nil {
		loc = time.UTC
	}
	if t.In(loc).Year() == now.In(loc).Year() {
		return t.In(loc).Format("1月2日")
	}
	return t.In(loc).Format("2006-01-02")
}

// ShortRelease drops the package of a Sentry release:
// com.acme.tide@1.5.0+24 → 1.5.0+24.
func ShortRelease(r string) string {
	if i := strings.LastIndexByte(r, '@'); i >= 0 {
		return r[i+1:]
	}
	return r
}

// ReleaseSpan is "first → last" of an issue's releases, short.
func ReleaseSpan(first, last string) string {
	f, l := ShortRelease(first), ShortRelease(last)
	switch {
	case f == "" && l == "":
		return "—"
	case f == "" || f == l:
		return l
	case l == "":
		return f
	}
	return f + " → " + l
}

// Status choices of the filter bar, in order; the first is the default
// (unresolved, regressions included, D11).
var Statuses = []struct {
	Label string
	Value string
}{
	{"未解决", string(api.StatusUnresolved)},
	{"回归", string(api.StatusRegressed)},
	{"已解决", string(api.StatusResolved)},
	{"已忽略", string(api.StatusIgnored)},
	{"全部", api.IssueStatusAll},
}

// Levels of the filter bar: "" is any, else this level or more severe.
var Levels = []struct {
	Label string
	Value api.Level
}{
	{"全部级别", ""},
	{"fatal", api.LevelFatal},
	{"error 及以上", api.LevelError},
	{"warning 及以上", api.LevelWarning},
	{"info 及以上", api.LevelInfo},
}

// Sorts of the filter bar.
var Sorts = []struct {
	Label string
	Value api.IssueSort
}{
	{"最近出现", api.SortLastSeen},
	{"首次出现", api.SortFirstSeen},
	{"次数", api.SortCount},
	{"用户数", api.SortUserCount},
}

// Platforms of the filter bar: "" is all platforms.
var Platforms = []struct {
	Label string
	Value string
}{
	{"全部平台", ""},
	{"iOS", "ios"},
	{"Android", "android"},
	{"macOS", "macos"},
	{"Web", "web"},
	{"Flutter", "flutter"},
	{"Windows", "windows"},
	{"Linux", "linux"},
}

// PageSize is how many issues a page of the list asks for.
const PageSize = 50

// Filter is the list's filter bar.
type Filter struct {
	Status        int // index of Statuses
	Level         int // index of Levels
	Platform      int // index of Platforms
	Sort          int // index of Sorts
	UnhandledOnly bool
	Environment   string
	Release       string
	Query         string // the applied search, after the debounce
	Variant       string // the top bar's App variant (D34), copied in each frame
}

// Request is the filter as GET /v1/issues for a project and the top
// bar's [from, to).
func (f Filter) Request(project string, fromMs, toMs int64, cursor string) api.IssueListRequest {
	r := api.IssueListRequest{
		Project:       project,
		Query:         strings.TrimSpace(f.Query),
		Environment:   strings.TrimSpace(f.Environment),
		Release:       strings.TrimSpace(f.Release),
		Variant:       f.Variant,
		UnhandledOnly: f.UnhandledOnly,
		FromMs:        fromMs,
		ToMs:          toMs,
		Cursor:        cursor,
		Limit:         PageSize,
	}
	if f.Status >= 0 && f.Status < len(Statuses) {
		r.Status = Statuses[f.Status].Value
	}
	if f.Level >= 0 && f.Level < len(Levels) {
		r.Level = Levels[f.Level].Value
	}
	if f.Platform >= 0 && f.Platform < len(Platforms) {
		r.Platform = Platforms[f.Platform].Value
	}
	if f.Sort >= 0 && f.Sort < len(Sorts) {
		r.Sort = Sorts[f.Sort].Value
	}
	if r.Sort == api.SortLastSeen {
		r.Sort = "" // the server's default
	}
	return r
}

// Key is what the first page depends on, for kit.Resource.Use.
func (f Filter) Key() string {
	return fmt.Sprintf("%d|%d|%d|%d|%t|%s|%s|%s|%s", f.Status, f.Level, f.Platform, f.Sort, f.UnhandledOnly, f.Environment, f.Release, f.Query, f.Variant)
}

// HasActive reports whether any user-controlled filter diverges from the
// default view (unresolved, all levels/platforms, newest first, empty search/env/release).
func (f Filter) HasActive(search string) bool {
	return f.Status != 0 || f.Level != 0 || f.Platform != 0 || f.Sort != 0 || f.UnhandledOnly ||
		strings.TrimSpace(search) != "" ||
		strings.TrimSpace(f.Query) != "" ||
		strings.TrimSpace(f.Environment) != "" ||
		strings.TrimSpace(f.Release) != ""
}

// Reset clears every user-controlled filter while keeping the top bar's Variant.
func (f Filter) Reset() Filter {
	return Filter{Variant: f.Variant}
}

// ProjectForIssue resolves an issue's project slug against the loaded project
// list and returns the matching Project (synthesizing a slug-only fallback)
// along with its display name.
func ProjectForIssue(slug string, projects []api.Project) (api.Project, string) {
	for _, p := range projects {
		if p.Slug == slug {
			if p.Name != "" {
				return p, p.Name
			}
			return p, p.Slug
		}
	}
	return api.Project{Slug: slug, Name: slug}, slug
}

// SearchDelay is the search box's debounce.
const SearchDelay = 350 * time.Millisecond

// Debounce says whether an edit made at editedAt is due at now, and if
// not, how long until it is.
func Debounce(now, editedAt time.Time, d time.Duration) (bool, time.Duration) {
	left := d - now.Sub(editedAt)
	if left <= 0 {
		return true, 0
	}
	return false, left
}

// Action is a status change of an issue.
type Action int

const (
	Resolve         Action = iota // 立即解决
	ResolveInLatest               // 在当前最新版本解决
	ResolveInNext                 // 下个版本解决
	Ignore                        // 忽略
	Unresolve                     // 取消解决 / 取消忽略
)

// Label of an action, for menus and toasts.
func (a Action) Label() string {
	switch a {
	case Resolve:
		return "立即解决"
	case ResolveInLatest:
		return "在当前最新版本解决"
	case ResolveInNext:
		return "下个版本解决"
	case Ignore:
		return "忽略"
	case Unresolve:
		return "取消解决"
	}
	return ""
}

// Patch is the action as PATCH /v1/issues/{ref}. release is the latest
// release for ResolveInLatest; without one it resolves now.
func Patch(a Action, release string) api.IssuePatch {
	switch a {
	case ResolveInLatest:
		if release == "" {
			return api.IssuePatch{Status: api.StatusResolved}
		}
		return api.IssuePatch{Status: api.StatusResolved, ResolvedInRelease: release}
	case ResolveInNext:
		return api.IssuePatch{Status: api.StatusResolved, InNextRelease: true}
	case Ignore:
		return api.IssuePatch{Status: api.StatusIgnored}
	case Unresolve:
		return api.IssuePatch{Status: api.StatusUnresolved}
	}
	return api.IssuePatch{Status: api.StatusResolved}
}

// releasePackage is the package of a release, "" when it has none.
func releasePackage(r string) string {
	if i := strings.LastIndexByte(r, '@'); i >= 0 {
		return r[:i]
	}
	return ""
}

// LatestRelease is the release ResolveInLatest resolves in: the newest
// of rels (sorted newest first, sort=version) of the package of the
// issue's last release, else the last release itself.
func LatestRelease(rels []api.Release, issueLast string) string {
	pkg := releasePackage(issueLast)
	for _, r := range rels {
		p := r.Package
		if p == "" {
			p = releasePackage(r.Version)
		}
		if p == pkg {
			return r.Version
		}
	}
	return issueLast
}

// pendingFilter is an initial filter another page asked the list to open
// with (OpenWithRelease / OpenWithStatus); the list takes it once.
var pendingFilter *Filter

// OpenWithRelease shows the issue list filtered to a release, from
// another page (the releases page): the list's filter takes it on its
// next frame.
func OpenWithRelease(goTo func(string), release string) {
	f := Filter{Release: release}
	pendingFilter = &f
	goTo("/issues")
}

// OpenWithStatus shows the issue list filtered to a specific status index
// (e.g. 0 = 未解决, 1 = 回归) from another page (home / overview).
func OpenWithStatus(goTo func(string), statusIdx int) {
	f := Filter{Status: statusIdx}
	pendingFilter = &f
	goTo("/issues")
}

// takePendingFilter returns the pending filter asked for, once.
func takePendingFilter() (Filter, bool) {
	if pendingFilter == nil {
		return Filter{}, false
	}
	f := *pendingFilter
	pendingFilter = nil
	return f, true
}
