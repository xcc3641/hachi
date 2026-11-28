package home

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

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

// SourceStat is one source of a starred project: people today, yesterday,
// the same weekday a week before yesterday, over 7 days, and the daily
// mean of the 7 days before yesterday.
type SourceStat struct {
	Source    api.Source
	Today     float64
	Yesterday float64
	LastWeek  float64
	Week      float64 // unique over the last 7 days; NaN when unknown
	Base      float64
	Daily     []float64 // the last 14 days, today last
	Merged    []string  // other projects added in (notepad-ja, notepad-en)
}

// StatOf reads a SourceStat from Days daily values (today last).
func StatOf(src api.Source, daily []float64, week float64) SourceStat {
	s := SourceStat{Source: src, Week: week, LastWeek: math.NaN(), Base: math.NaN()}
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
	for i := range min(len(s.Daily), len(o.Daily)) {
		s.Daily[i] += o.Daily[i]
	}
	s.Merged = append(s.Merged, slug)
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
