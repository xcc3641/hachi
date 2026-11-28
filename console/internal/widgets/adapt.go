package widgets

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// Names of the server's special breakdown values (wire.md 5.1).
const (
	nameNotSet    = "（未设置）"
	nameOther     = "其他"
	nameAllEvents = "所有事件"
	breakdownOthr = "$other"
)

// FromTrends turns a trends response into a line chart's data, in tz
// (the request's): every bucket from the first to the last, missing ones
// as 0 (an empty bucket is 0, wire.md 5.1); series named by event and
// breakdown value; past MaxSeries, the smallest folded into 其他. Kind is
// Count; set Decimal for per_user.
func FromTrends(r api.TrendsResponse, tz *time.Location) LineData {
	grid := FillBuckets(r.BucketsMs, r.Interval, tz)
	at := make(map[int64]int, len(grid))
	for i, m := range grid {
		at[m] = i
	}
	events := map[string]bool{}
	for _, s := range r.Series {
		events[s.Event] = true
	}
	series := make([]Series, 0, len(r.Series))
	for _, s := range r.Series {
		vals := make([]float64, len(grid))
		for j, m := range r.BucketsMs {
			if j < len(s.Values) {
				vals[at[m]] = s.Values[j]
			}
		}
		series = append(series, Series{Name: trendName(s, len(events) > 1), Values: vals, Total: s.Total})
	}
	return LineData{
		X:      Axis{Ms: grid, Interval: r.Interval, TZ: tz},
		Series: TopN(series, MaxSeries),
		Kind:   Count,
	}
}

func trendName(s api.TrendSeries, manyEvents bool) string {
	ev := s.Event
	if ev == "" {
		ev = nameAllEvents
	}
	if s.Breakdown == "" {
		return ev
	}
	b := s.Breakdown
	switch b {
	case api.BreakdownNotSet:
		b = nameNotSet
	case breakdownOthr:
		b = nameOther
	}
	if manyEvents {
		return ev + " · " + b
	}
	return b
}

// TopN keeps the n−1 series of the largest Total, in their order, and
// folds the rest (and any 其他 already there) into one 其他 at the end,
// bucket by bucket; with n or fewer series it returns them as they are.
// 其他 of unique users is a sum, so it counts a person in two folded
// values twice.
func TopN(series []Series, n int) []Series {
	if len(series) <= n || n < 1 {
		return series
	}
	idx := make([]int, 0, len(series))
	for i, s := range series {
		if s.Name != nameOther && !isOther(s.Name) {
			idx = append(idx, i)
		}
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		ta, tb := series[a].Total, series[b].Total
		switch {
		case ta > tb:
			return -1
		case ta < tb:
			return 1
		}
		return 0
	})
	keep := map[int]bool{}
	for _, i := range idx[:min(n-1, len(idx))] {
		keep[i] = true
	}
	out := make([]Series, 0, n)
	other := Series{Name: nameOther}
	for i, s := range series {
		if keep[i] {
			out = append(out, s)
			continue
		}
		if len(s.Values) > len(other.Values) {
			other.Values = append(other.Values, make([]float64, len(s.Values)-len(other.Values))...)
		}
		for j, v := range s.Values {
			if !math.IsNaN(v) {
				other.Values[j] += v
			}
		}
		other.Total += s.Total
	}
	return append(out, other)
}

// isOther matches "其他" and "<event> · 其他".
func isOther(name string) bool {
	const sfx = " · " + nameOther
	return len(name) > len(sfx) && name[len(name)-len(sfx):] == sfx
}

// FromFunnel turns a funnel response into FunnelBars' data.
func FromFunnel(r api.FunnelResponse) FunnelData {
	d := FunnelData{Steps: funnelSteps(r.Overall.Steps)}
	for _, g := range r.Breakdowns {
		name := g.Breakdown
		switch name {
		case api.BreakdownNotSet:
			name = nameNotSet
		case breakdownOthr:
			name = nameOther
		}
		d.Groups = append(d.Groups, FunnelGroup{Name: name, Steps: funnelSteps(g.Steps)})
	}
	return d
}

func funnelSteps(in []api.FunnelStepResult) []FunnelStep {
	out := make([]FunnelStep, len(in))
	for i, s := range in {
		name := s.Event
		if name == "" {
			name = nameAllEvents
		}
		out[i] = FunnelStep{Name: name, Users: s.Users, MedianMsFromPrev: s.MedianMsFromPrev}
	}
	return out
}

// FromRetention turns a retention response into RetentionGrid's data:
// cohorts labeled in tz, as many columns as the oldest cohort has, and
// the weighted average of each.
func FromRetention(r api.RetentionResponse, tz *time.Location) RetentionData {
	if tz == nil {
		tz = time.UTC
	}
	d := RetentionData{Interval: r.Interval}
	for _, c := range r.Cohorts {
		t := time.UnixMilli(c.StartMs).In(tz)
		label := fmt.Sprintf("%d/%d", t.Month(), t.Day())
		if r.Interval == api.IntervalWeek {
			label += " 周"
		}
		d.Rows = append(d.Rows, RetentionRow{Label: label, StartMs: c.StartMs, Users: c.Users, Retained: c.Retained})
		d.Periods = max(d.Periods, len(c.Retained))
	}
	d.Average = WeightedAverage(d.Rows, d.Periods)
	return d
}

// FromCrashFree turns a crash-free response into per-version rows and
// their overall rate, for Meter and RankBars.
func FromCrashFree(r api.CrashFreeResponse) CrashFreeData {
	var d CrashFreeData
	for _, row := range r.Rows {
		v := row.AppVersion
		if row.Build != "" {
			v += " (" + row.Build + ")"
		}
		rate := math.NaN()
		if row.CrashFreeRate != nil {
			rate = *row.CrashFreeRate
		} else if row.Users > 0 {
			rate = 1 - float64(row.CrashedUsers)/float64(row.Users)
		}
		d.Rows = append(d.Rows, CrashFreeRow{Version: v, Users: row.Users, Crashed: row.CrashedUsers, Rate: rate})
		d.Users += row.Users
		d.Crashed += row.CrashedUsers
	}
	d.Overall = math.NaN()
	if d.Users > 0 {
		d.Overall = 1 - float64(d.Crashed)/float64(d.Users)
	}
	return d
}
