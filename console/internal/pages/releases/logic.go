package releases

import (
	"fmt"
	"sort"
	"strings"

	"github.com/xcc3641/hachi/console/internal/pages/issues"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// The pure parts of the releases page.

// CrashFree is a release's crash-free user rate: the server's field when
// set, else the crash-free row of the same version (D17: the release
// string itself, else version + build, build only when the release has
// one); nil when neither knows.
func CrashFree(r api.Release, rows []api.CrashFreeRow) *float64 {
	if r.CrashFreeRate != nil {
		return r.CrashFreeRate
	}
	for _, row := range rows {
		if row.Release != "" && row.Release == r.Version {
			return row.CrashFreeRate
		}
	}
	if r.VersionName == "" {
		return nil
	}
	for _, row := range rows {
		if row.AppVersion == r.VersionName && (r.Build == "" || row.Build == r.Build) {
			return row.CrashFreeRate
		}
	}
	return nil
}

// NeedsCrashFree says whether any release lacks the server's rate, so
// the page asks POST /v1/query/crash-free.
func NeedsCrashFree(rs []api.Release) bool {
	for _, r := range rs {
		if r.CrashFreeRate == nil {
			return true
		}
	}
	return false
}

// Symbols is how a release's debug files read: 齐 / 缺 N 个 / —.
func Symbols(r api.Release) (string, issues.Tone) {
	switch r.Symbols {
	case api.SymbolsComplete:
		return "齐", issues.ToneSuccess
	case api.SymbolsPartial, api.SymbolsMissing:
		n := len(r.MissingDebugIDs)
		if n == 0 {
			return "缺", issues.ToneDanger
		}
		return fmt.Sprintf("缺 %d 个", n), issues.ToneDanger
	}
	return "—", issues.ToneMuted
}

// Missing is one debug id a release lacks, with the kinds of debug file
// uploaded under that id (others than the one the crash needs; usually
// none).
type Missing struct {
	DebugID string
	Have    []api.DebugFileKind
}

// MissingOf lists the debug ids a release lacks with what files there are
// for each.
func MissingOf(r api.Release, files []api.DebugFile) []Missing {
	by := map[string][]api.DebugFileKind{}
	for _, f := range files {
		id := strings.ToLower(f.DebugID)
		by[id] = append(by[id], f.Kind)
	}
	out := make([]Missing, 0, len(r.MissingDebugIDs))
	for _, id := range r.MissingDebugIDs {
		have := by[strings.ToLower(id)]
		sort.Slice(have, func(i, j int) bool { return have[i] < have[j] })
		out = append(out, Missing{DebugID: id, Have: have})
	}
	return out
}

// KindsText is the kinds of a Missing, as the page prints them.
func (m Missing) KindsText() string {
	if len(m.Have) == 0 {
		return "任何类型都没上传"
	}
	s := make([]string, len(m.Have))
	for i, k := range m.Have {
		s[i] = string(k)
	}
	return "已有 " + strings.Join(s, "、") + "，仍缺崩溃要的那种"
}

// RankTop is how many versions the chart shows.
const RankTop = 10

// Ranking is the crash events by version, most first, at most RankTop.
func Ranking(rs []api.Release) widgets.RankData {
	sorted := make([]api.Release, 0, len(rs))
	for _, r := range rs {
		if r.EventCount > 0 {
			sorted = append(sorted, r)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].EventCount > sorted[j].EventCount })
	if len(sorted) > RankTop {
		sorted = sorted[:RankTop]
	}
	d := widgets.RankData{Title: "崩溃事件 · 按版本", Kind: widgets.Count}
	for _, r := range sorted {
		d.Items = append(d.Items, widgets.RankItem{Label: Label(r), Value: float64(r.EventCount), Note: fmt.Sprintf("%d 个 issue", r.IssueCount)})
	}
	return d
}

// Label is a release's short name: the last part of its package and
// version+build, as "tide 1.5.1+27" (one project may ship two apps).
func Label(r api.Release) string {
	v := issues.ShortRelease(r.Version)
	if r.VersionName != "" {
		v = r.VersionName
		if r.Build != "" {
			v += "+" + r.Build
		}
	}
	pkg := r.Package
	if pkg == "" {
		if i := strings.LastIndexByte(r.Version, '@'); i > 0 {
			pkg = r.Version[:i]
		}
	}
	if i := strings.LastIndexByte(pkg, '.'); i >= 0 {
		pkg = pkg[i+1:]
	}
	if pkg == "" {
		return v
	}
	return pkg + " " + v
}

// ReprocessCommand builds the exact hachi CLI command to re-symbolicate
// crashes for project after uploading missing debug files.
func ReprocessCommand(project string) string {
	if project == "" {
		return "hachi admin reprocess"
	}
	return "hachi admin reprocess --project " + project
}

// ReleaseInsight summarizes the newest release's health (crash-free rate and
// symbol completeness) in one crisp line.
func ReleaseInsight(rs []api.Release, cf []api.CrashFreeRow) (summary string, hasMissing bool) {
	if len(rs) == 0 {
		return "", false
	}
	latest := rs[0]
	parts := []string{"最新版本 " + Label(latest)}
	if rate := CrashFree(latest, cf); rate != nil {
		parts = append(parts, "无崩溃率 "+widgets.Percent.Full(*rate))
	}
	if len(latest.MissingDebugIDs) > 0 {
		hasMissing = true
		parts = append(parts, fmt.Sprintf("缺 %d 个符号文件，上传后可执行 reprocess 补还原", len(latest.MissingDebugIDs)))
	} else if latest.Symbols == api.SymbolsComplete {
		parts = append(parts, "符号完整")
	}
	return strings.Join(parts, " · "), hasMissing
}
