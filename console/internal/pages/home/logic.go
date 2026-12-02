package home

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/pkg/api"
)

// Days is how many days of daily active users a card reads: today and
// the 14 before, so yesterday has a same weekday a week back and a week
// of days before it.
const Days = 15

// DayStarts are the starts (UTC ms) of the Days local days ending today.
func DayStarts(now time.Time, loc *time.Location) []int64 {
	y, m, d := now.In(loc).Date()
	out := make([]int64, Days)
	for i := range Days {
		out[i] = time.Date(y, m, d-(Days-1-i), 0, 0, 0, 0, loc).UnixMilli()
	}
	return out
}

// DayValues are the source's values of r on the days starting at days,
// 0 for a day r has no bucket for; the breakdown value of each series is
// its source (a response without breakdown counts for src).
func DayValues(r *api.TrendsResponse, src api.Source, days []int64) []float64 {
	out := make([]float64, len(days))
	if r == nil {
		return out
	}
	at := map[int64]int{}
	for i, d := range days {
		at[d] = i
	}
	for _, se := range r.Series {
		if se.Breakdown != "" && se.Breakdown != string(src) {
			continue
		}
		for j, ms := range r.BucketsMs {
			if i, ok := at[ms]; ok && j < len(se.Values) && !math.IsNaN(se.Values[j]) {
				out[i] += se.Values[j]
			}
		}
	}
	return out
}

// Total is the source's people over r's whole range: 0 when r has no
// series for it (nobody came), NaN without an answer.
func Total(r *api.TrendsResponse, src api.Source) float64 {
	if r == nil {
		return math.NaN()
	}
	for _, se := range r.Series {
		if se.Breakdown == "" || se.Breakdown == string(src) {
			return se.Total
		}
	}
	return 0
}

// PlatformShare is one App platform's active users (DAU / WAU / MAU) and
// share of the App's 7-day active users.
type PlatformShare struct {
	Raw   string
	Label string
	Users float64 // WAU (7-day active users), kept for legacy callers
	DAU   float64 // today's unique users (NaN when unknown)
	WAU   float64 // 7-day unique users
	MAU   float64 // 30-day unique users (NaN when unknown)
	Share float64
}

// SourceStat is one source of a starred project: people today (DAU), yesterday,
// the same weekday a week before yesterday, over 7 days (WAU), over 30 days
// (MAU), and the daily mean of the 7 days before yesterday.
type SourceStat struct {
	Source    api.Source
	Today     float64
	Yesterday float64
	LastWeek  float64
	Week      float64 // unique over the last 7 days; NaN when unknown
	Month     float64 // unique over the last 30 days; NaN when unknown
	Base      float64
	Daily     []float64       // the last 14 days, today last
	Merged    []string        // other projects added in (notepad-ja, notepad-en)
	Platforms []PlatformShare // App-only breakdown by platform (never includes Web)
}

// StatOf reads a SourceStat from Days daily values (today last).
func StatOf(src api.Source, daily []float64, week float64) SourceStat {
	s := SourceStat{Source: src, Week: week, Month: math.NaN(), LastWeek: math.NaN(), Base: math.NaN()}
	n := len(daily)
	if n == 0 {
		return s
	}
	s.Today = daily[n-1]
	s.Daily = daily[max(0, n-14):]
	if n >= 2 {
		s.Yesterday = daily[n-2]
	}
	if n >= 9 {
		s.LastWeek = daily[n-9]
		var sum float64
		for _, v := range daily[n-9 : n-2] {
			sum += v
		}
		s.Base = sum / 7
	}
	return s
}

// Add merges another project's stat of the same source into s: people
// of two apps are added (they are other apps' users, NotePad ja + en).
func (s *SourceStat) Add(o SourceStat, slug string) {
	s.Today += o.Today
	s.Yesterday += o.Yesterday
	s.LastWeek = addNaN(s.LastWeek, o.LastWeek)
	s.Base = addNaN(s.Base, o.Base)
	s.Week = addNaN(s.Week, o.Week)
	s.Month = addNaN(s.Month, o.Month)
	for i := range min(len(s.Daily), len(o.Daily)) {
		s.Daily[i] += o.Daily[i]
	}
	s.Platforms = MergePlatformShares(s.Platforms, o.Platforms, s.Week)
	s.Merged = append(s.Merged, slug)
}

// PlatformShares turns a 7-day platform-breakdown trends response into sorted
// App platform shares (Web is always excluded). appWeekTotal is the exact
// 7-day App active user count when known.
func PlatformShares(r *api.TrendsResponse, appWeekTotal float64) []PlatformShare {
	if r == nil {
		return nil
	}
	var raw []PlatformShare
	for _, sr := range r.Series {
		if sr.Total <= 0 || math.IsNaN(sr.Total) {
			continue
		}
		if api.SourceOfPlatform(sr.Breakdown) == api.SourceWeb {
			continue
		}
		raw = append(raw, PlatformShare{
			Raw:   sr.Breakdown,
			Label: kit.PlatformBreakdownLabel(sr.Breakdown),
			Users: sr.Total,
			DAU:   math.NaN(),
			WAU:   sr.Total,
			MAU:   math.NaN(),
		})
	}
	return MergePlatformShares(raw, nil, appWeekTotal)
}

// MergePlatformShares combines two platform lists by canonical Label, sorts
// descending by Users/WAU (then MAU, DAU, with special labels last), and
// recomputes Share against appWeekTotal (falling back to the sum of Users).
func MergePlatformShares(a, b []PlatformShare, appWeekTotal float64) []PlatformShare {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	byLabel := map[string]*PlatformShare{}
	add := func(list []PlatformShare) {
		for _, p := range list {
			wau := p.WAU
			if wau == 0 && p.Users > 0 {
				wau = p.Users
			}
			hasVal := (wau > 0 && !math.IsNaN(wau)) || (p.MAU > 0 && !math.IsNaN(p.MAU)) || (p.DAU > 0 && !math.IsNaN(p.DAU))
			if !hasVal {
				continue
			}
			label := p.Label
			if label == "" {
				label = kit.PlatformBreakdownLabel(p.Raw)
			}
			cur := byLabel[label]
			if cur == nil {
				cur = &PlatformShare{Raw: p.Raw, Label: label, DAU: math.NaN(), MAU: math.NaN()}
				byLabel[label] = cur
			}
			cur.Users += wau
			cur.WAU += wau
			cur.DAU = addNaN(cur.DAU, p.DAU)
			cur.MAU = addNaN(cur.MAU, p.MAU)
		}
	}
	add(a)
	add(b)
	if len(byLabel) == 0 {
		return nil
	}
	out := make([]PlatformShare, 0, len(byLabel))
	var sum float64
	for _, p := range byLabel {
		out = append(out, *p)
		sum += p.Users
	}
	special := func(l string) int {
		switch l {
		case "（未设置）":
			return 1
		case "其他":
			return 2
		default:
			return 0
		}
	}
	slices.SortStableFunc(out, func(x, y PlatformShare) int {
		if c := cmp.Compare(special(x.Label), special(y.Label)); c != 0 {
			return c
		}
		if c := cmp.Compare(y.Users, x.Users); c != 0 {
			return c
		}
		xm, ym := x.MAU, y.MAU
		if math.IsNaN(xm) {
			xm = 0
		}
		if math.IsNaN(ym) {
			ym = 0
		}
		if c := cmp.Compare(ym, xm); c != 0 {
			return c
		}
		return cmp.Compare(x.Label, y.Label)
	})
	denom := appWeekTotal
	if math.IsNaN(denom) || denom <= 0 {
		denom = sum
	}
	for i := range out {
		if denom > 0 {
			out[i].Share = math.Min(1, math.Max(0, out[i].Users/denom))
		}
	}
	return out
}

// CardSummary is what a starred project card shows.
type CardSummary struct {
	Sources []SourceStat
	Crash   *Crash // nil for a project without an App
	Alerts  []Alert
}

// HomeQuerySlugs collects every starred project slug and its App sibling
// slugs in deterministic order, deduplicated, for one GET /v1/home/summary call.
func HomeQuerySlugs(starred []api.Project, all []api.Project) []string {
	seen := map[string]bool{}
	var out []string
	add := func(slug string) {
		if slug != "" && !seen[slug] {
			seen[slug] = true
			out = append(out, slug)
		}
	}
	for _, p := range starred {
		add(p.Slug)
		for _, sib := range Siblings(p.Slug, all) {
			add(sib)
		}
	}
	return out
}

// SourceStatFromHome converts one HomeSourceSummary from GET /v1/home/summary
// into a SourceStat.
func SourceStatFromHome(hs api.HomeSourceSummary) SourceStat {
	daily := make([]float64, len(hs.Daily))
	for i, v := range hs.Daily {
		daily[i] = float64(v)
	}
	st := StatOf(hs.Source, daily, float64(hs.WAU))
	st.Today = float64(hs.DAU)
	st.Month = float64(hs.MAU)
	if hs.Source == api.SourceApp && len(hs.Platforms) > 0 {
		raw := make([]PlatformShare, 0, len(hs.Platforms))
		for _, p := range hs.Platforms {
			if api.SourceOfPlatform(p.Platform) == api.SourceWeb {
				continue
			}
			raw = append(raw, PlatformShare{
				Raw:   p.Platform,
				Label: kit.PlatformBreakdownLabel(p.Platform),
				Users: float64(p.WAU),
				DAU:   float64(p.DAU),
				WAU:   float64(p.WAU),
				MAU:   float64(p.MAU),
			})
		}
		st.Platforms = MergePlatformShares(raw, nil, st.Week)
	}
	return st
}

// CardSummaryFromHome builds one starred project's CardSummary from the
// aggregated GET /v1/home/summary response, folding any sibling App projects.
func CardSummaryFromHome(p api.Project, sibs []string, bySlug map[string]api.HomeProjectSummary) *CardSummary {
	hp, ok := bySlug[p.Slug]
	if !ok {
		return nil
	}
	bySrc := map[api.Source]SourceStat{}
	for _, hs := range hp.Sources {
		bySrc[hs.Source] = SourceStatFromHome(hs)
	}
	srcs := p.Sources
	if len(srcs) == 0 {
		srcs = []api.Source{api.SourceApp}
	}
	out := &CardSummary{}
	for _, src := range srcs {
		st, found := bySrc[src]
		if !found {
			st = StatOf(src, make([]float64, Days), 0)
			st.Month = 0
		}
		if src == api.SourceApp {
			for _, sib := range sibs {
				if shp, ok := bySlug[sib]; ok {
					for _, shs := range shp.Sources {
						if shs.Source == api.SourceApp {
							st.Add(SourceStatFromHome(shs), sib)
							break
						}
					}
				}
			}
		}
		out.Sources = append(out.Sources, st)
	}
	if hp.Crash != nil {
		cr := &Crash{
			New7:        int(hp.Crash.New7),
			New24:       int(hp.Crash.New24),
			NewBase:     float64(max(0, hp.Crash.New7-hp.Crash.New24)) / 6,
			Regressed7:  int(hp.Crash.Regressed7),
			Regressed24: int(hp.Crash.Regressed24),
			Version:     hp.Crash.LatestVersion,
			Rate:        math.NaN(),
		}
		if hp.Crash.CrashFreeRate != nil {
			cr.Rate = *hp.Crash.CrashFreeRate
		}
		out.Crash = cr
	}
	out.Alerts = Alerts(out.Sources, out.Crash)
	return out
}

// HasPlatformBreakdownMetrics reports whether shares include DAU/MAU numbers
// from GET /v1/home/summary (as opposed to legacy WAU-only shares).
func HasPlatformBreakdownMetrics(shares []PlatformShare) bool {
	for _, s := range shares {
		if !math.IsNaN(s.DAU) && !math.IsNaN(s.MAU) {
			return true
		}
	}
	return false
}

// PlatformSummary formats a compact single-line breakdown (e.g. "iOS 64% · Android 36%")
// and a full tooltip with user counts.
func PlatformSummary(shares []PlatformShare, maxItems int) (line, tip string) {
	if len(shares) == 0 {
		return "", ""
	}
	if maxItems <= 0 {
		maxItems = 2
	}
	shown := shares
	if len(shown) > maxItems {
		shown = shares[:maxItems]
	}
	parts := make([]string, 0, len(shown)+1)
	for _, p := range shown {
		parts = append(parts, fmt.Sprintf("%s %s", p.Label, compactPct(p.Share)))
	}
	if len(shares) > len(shown) {
		parts = append(parts, fmt.Sprintf("等 %d 个平台", len(shares)))
	}
	tipParts := make([]string, len(shares))
	for i, p := range shares {
		tipParts[i] = fmt.Sprintf("%s %s 人（%.1f%%）", p.Label, count(p.Users), p.Share*100)
	}
	return strings.Join(parts, " · "), "近 7 天按平台：" + strings.Join(tipParts, " · ")
}

func compactPct(share float64) string {
	if share <= 0 || math.IsNaN(share) {
		return "0%"
	}
	if share < 0.01 {
		return "<1%"
	}
	return fmt.Sprintf("%.0f%%", share*100)
}

func addNaN(a, b float64) float64 {
	switch {
	case math.IsNaN(a):
		return b
	case math.IsNaN(b):
		return a
	}
	return a + b
}

// Siblings are the projects whose App users count with slug's: enabled
// App projects named <slug>-<something> (notepad-ja, notepad-en), not the
// merged-away <slug>-web.
func Siblings(slug string, projects []api.Project) []string {
	var out []string
	for _, p := range projects {
		if p.Disabled || !strings.HasPrefix(p.Slug, slug+"-") || !hasApp(p) {
			continue
		}
		out = append(out, p.Slug)
	}
	slices.Sort(out)
	return out
}

func hasApp(p api.Project) bool {
	return len(p.Sources) == 0 || slices.Contains(p.Sources, api.SourceApp)
}

// Crash is the crash side of a starred project with an App.
type Crash struct {
	New7, Regressed7 int     // issues first seen / regressed in the last 7 days
	New24            int     // first seen in the last 24 hours
	NewBase          float64 // daily mean of new issues over the 6 days before
	Rate             float64 // crash-free users of the latest version; NaN none
	Version          string  // that version, "1.5.0 (27)"
	Regressed24      int
}

// CountIssues fills the issue counts of c from issues, as of now.
func CountIssues(c *Crash, issues []api.Issue, now time.Time) {
	day := int64(24 * time.Hour / time.Millisecond)
	n := now.UnixMilli()
	prior := 0
	for _, i := range issues {
		if t := i.FirstSeenMs; t > n-7*day && t <= n {
			c.New7++
			if t > n-day {
				c.New24++
			} else {
				prior++
			}
		}
		if t := i.RegressedAtMs; t > n-7*day && t <= n {
			c.Regressed7++
			if t > n-day {
				c.Regressed24++
			}
		}
	}
	c.NewBase = float64(prior) / 6
}

// VersionLabel is a crash-free row's version: "1.5.0 (27)".
func VersionLabel(r api.CrashFreeRow) string {
	if r.Build == "" {
		return r.AppVersion
	}
	return r.AppVersion + " (" + r.Build + ")"
}

// Level is how much an alert calls for attention.
type Level int

const (
	Fine Level = iota
	Warn
	Bad
)

// Alert is one thing to look at on a starred project.
type Alert struct {
	Level Level
	Text  string
}

// Thresholds of the alerts.
const (
	MinBase    = 20   // daily people under which a drop is noise
	DropWarn   = 0.40 // yesterday this far under the mean: 活跃骤降
	DropBad    = 0.60
	SpikeTimes = 3 // new issues in 24 h this many times the daily mean …
	SpikeMin   = 3 // … and at least this many: 崩溃骤增
	CrashWarn  = 0.995
	CrashBad   = 0.99
)

// Alerts are what a card warns of, the worst first: active people that
// dropped yesterday, a spike of new issues, regressions in the last day,
// and a crash-free rate under the levels of the overview's meter.
func Alerts(sources []SourceStat, crash *Crash) []Alert {
	var out []Alert
	for _, s := range sources {
		if math.IsNaN(s.Base) || s.Base < MinBase {
			continue
		}
		drop := 1 - s.Yesterday/s.Base
		if drop >= DropWarn {
			lv := Warn
			if drop >= DropBad {
				lv = Bad
			}
			out = append(out, Alert{lv, fmt.Sprintf("%s 活跃骤降：昨日 %s，低于 7 日均值 %.0f%%", sourceName(s.Source), count(s.Yesterday), drop*100)})
		}
	}
	if crash != nil {
		if crash.New24 >= SpikeMin && float64(crash.New24) >= SpikeTimes*math.Max(crash.NewBase, 1) {
			out = append(out, Alert{Bad, fmt.Sprintf("崩溃骤增：24 小时新 issue %d 个（前 6 天日均 %.1f）", crash.New24, crash.NewBase)})
		}
		if crash.Regressed24 > 0 {
			out = append(out, Alert{Warn, fmt.Sprintf("24 小时内 %d 个 issue 回归", crash.Regressed24)})
		}
		switch r := crash.Rate; {
		case math.IsNaN(r):
		case r < CrashBad:
			out = append(out, Alert{Bad, fmt.Sprintf("无崩溃用户率 %.1f%%（%s）", r*100, crash.Version)})
		case r < CrashWarn:
			out = append(out, Alert{Warn, fmt.Sprintf("无崩溃用户率 %.2f%%（%s）", r*100, crash.Version)})
		}
	}
	slices.SortStableFunc(out, func(a, b Alert) int { return cmp.Compare(b.Level, a.Level) })
	return out
}

// Worst is the highest level of alerts (Fine with none).
func Worst(alerts []Alert) Level {
	w := Fine
	for _, a := range alerts {
		w = max(w, a.Level)
	}
	return w
}

// Order sorts starred slugs for the page: the ones with the worse alerts
// first, else in the order they were starred. level gives a slug's worst
// level; one not loaded yet is Fine.
func Order(starred []string, level func(string) Level) []string {
	out := slices.Clone(starred)
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(level(b), level(a)) })
	return out
}

// Change is yesterday against the same weekday a week before, and
// whether there is one to show.
func Change(s SourceStat) (float64, bool) {
	if math.IsNaN(s.LastWeek) || s.LastWeek <= 0 {
		return 0, false
	}
	return (s.Yesterday - s.LastWeek) / s.LastWeek, true
}

// CardGridColumns picks a balanced column count for n starred project cards
// so 4 projects render as a clean 2×2 grid without a giant orphan row or
// cramped dual-source cards.
func CardGridColumns(n int) int {
	switch {
	case n <= 1:
		return 1
	case n == 3:
		return 3
	default:
		return 2
	}
}

// BriefingTarget tells the home briefing's primary CTA where to navigate.
type BriefingTarget int

const (
	TargetAllIssues BriefingTarget = iota
	TargetProjectIssues
	TargetProjectRegressed
	TargetProjectReleases
)

// Briefing is the one-line morning summary at the top of 总览, built purely
// from the loaded cards so a developer knows within 3 seconds if anything
// needs action and can jump straight to the worst problem in one click.
type Briefing struct {
	Level       Level
	Summary     string
	ActionLabel string
	Target      BriefingTarget
	TargetSlug  string
}

// BuildBriefing aggregates starred project cards (in alert-sorted order) into
// a concise Chinese briefing and top-priority one-click action.
func BuildBriefing(projects []api.Project, cards map[string]*CardSummary, order []string) Briefing {
	by := make(map[string]api.Project, len(projects))
	for _, p := range projects {
		by[p.Slug] = p
	}
	var totalAppDAU float64
	hasApp := false
	alertCount := 0
	worst := Fine
	var highlights []string
	var topSlug, topName string
	var topTarget BriefingTarget

	for _, slug := range order {
		p, ok := by[slug]
		if !ok {
			continue
		}
		v := cards[slug]
		if v == nil {
			continue
		}
		name := p.Name
		if name == "" {
			name = p.Slug
		}
		for _, st := range v.Sources {
			if st.Source == api.SourceApp && !math.IsNaN(st.Today) {
				totalAppDAU += st.Today
				hasApp = true
			}
		}
		if len(v.Alerts) > 0 {
			alertCount++
			lv := Worst(v.Alerts)
			if lv > worst {
				worst = lv
			}
			if len(highlights) < 2 {
				highlights = append(highlights, name+" "+shortAlert(v))
			}
			if topSlug == "" {
				topSlug, topName = slug, name
				topTarget = pickTarget(v)
			}
		}
	}

	prefix := fmt.Sprintf("今日 %d 个项目", len(order))
	if hasApp {
		prefix = fmt.Sprintf("今日 %d 个 App 共 %s DAU", len(order), count(totalAppDAU))
	}
	if alertCount == 0 {
		return Briefing{
			Level:       Fine,
			Summary:     prefix + " · 一切平稳，无新增回归或崩溃骤增",
			ActionLabel: "全部 Issues →",
			Target:      TargetAllIssues,
		}
	}
	summary := fmt.Sprintf("%s · %d 个需关注：%s", prefix, alertCount, strings.Join(highlights, "、"))
	if alertCount > len(highlights) {
		summary += fmt.Sprintf(" 等 %d 项", alertCount)
	}
	action := "处理 " + topName + " 崩溃 →"
	if topTarget == TargetProjectRegressed {
		action = "查看 " + topName + " 回归 →"
	} else if topTarget == TargetProjectReleases {
		action = "检查 " + topName + " 版本 →"
	}
	return Briefing{
		Level:       worst,
		Summary:     summary,
		ActionLabel: action,
		Target:      topTarget,
		TargetSlug:  topSlug,
	}
}

func shortAlert(v *CardSummary) string {
	if v == nil || len(v.Alerts) == 0 {
		return ""
	}
	if v.Crash != nil {
		if v.Crash.New24 >= SpikeMin && float64(v.Crash.New24) >= SpikeTimes*math.Max(v.Crash.NewBase, 1) {
			return fmt.Sprintf("崩溃骤增（24h +%d）", v.Crash.New24)
		}
		if !math.IsNaN(v.Crash.Rate) && v.Crash.Rate < CrashBad {
			return fmt.Sprintf("无崩溃率 %.1f%%", v.Crash.Rate*100)
		}
		if v.Crash.Regressed24 > 0 {
			return fmt.Sprintf("回归 %d 个", v.Crash.Regressed24)
		}
		if !math.IsNaN(v.Crash.Rate) && v.Crash.Rate < CrashWarn {
			return fmt.Sprintf("无崩溃率 %.2f%%", v.Crash.Rate*100)
		}
	}
	return v.Alerts[0].Text
}

func pickTarget(v *CardSummary) BriefingTarget {
	if v == nil || v.Crash == nil {
		return TargetProjectIssues
	}
	if v.Crash.Regressed24 > 0 && (math.IsNaN(v.Crash.Rate) || v.Crash.Rate >= CrashBad) {
		return TargetProjectRegressed
	}
	if !math.IsNaN(v.Crash.Rate) && v.Crash.Rate < CrashBad {
		return TargetProjectIssues
	}
	if v.Crash.New24 >= SpikeMin {
		return TargetProjectIssues
	}
	return TargetProjectReleases
}

func sourceName(s api.Source) string {
	if s == api.SourceWeb {
		return "Web"
	}
	return "App"
}

// count writes a number of people: 1,234.
func count(v float64) string {
	if math.IsNaN(v) {
		return "—"
	}
	s := fmt.Sprintf("%.0f", v)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}
