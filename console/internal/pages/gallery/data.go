package gallery

import (
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// All fake data is made from fixed seeds, so screenshots are the same
// from run to run. Charts get it the way pages will: as api responses
// through the widgets.From* adapters.

var tokyo = mustLoad("Asia/Tokyo")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.FixedZone("JST", 9*3600)
	}
	return loc
}

// base is the last day the fake data covers.
var base = time.Date(2026, 11, 27, 0, 0, 0, 0, tokyo)

// buckets are n buckets of iv ending with the one holding base.
func buckets(n int, iv api.Interval) []int64 {
	out := make([]int64, n)
	t := base
	switch iv {
	case api.IntervalHour:
		t = base.Add(-time.Duration(n-24) * time.Hour)
	case api.IntervalWeek:
		t = base.AddDate(0, 0, -int(base.Weekday()+6)%7-7*(n-1))
	case api.IntervalMonth:
		t = time.Date(base.Year(), base.Month()-time.Month(n-1), 1, 0, 0, 0, 0, tokyo)
	default:
		t = base.AddDate(0, 0, -(n - 1))
	}
	for i := range n {
		out[i] = t.UnixMilli()
		t = widgets.NextBucket(t, iv, tokyo)
	}
	return out
}

// wave is a series with a weekly swing, a trend and noise.
func wave(r *rand.Rand, ms []int64, level, weekAmp, noise, trend float64) []float64 {
	out := make([]float64, len(ms))
	for i, m := range ms {
		d := time.UnixMilli(m).In(tokyo)
		w := 1.0
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
			w += weekAmp
		}
		v := level * w * (1 + trend*float64(i)/float64(len(ms))) * (1 + noise*(r.Float64()*2-1))
		out[i] = math.Round(v)
	}
	return out
}

func trends(iv api.Interval, ms []int64, series ...api.TrendSeries) widgets.LineData {
	for i := range series {
		t := 0.0
		for _, v := range series[i].Values {
			t += v
		}
		series[i].Total = t
	}
	return widgets.FromTrends(api.TrendsResponse{Interval: iv, BucketsMs: ms, Series: series}, tokyo)
}

func ev(name string, vals []float64) api.TrendSeries {
	return api.TrendSeries{Event: name, Values: vals}
}

// line30 is 30 days of three events of the same order of magnitude, so
// they share one axis, against the 30 days before.
func line30() widgets.LineData {
	r := rand.New(rand.NewPCG(1, 2))
	ms := buckets(30, api.IntervalDay)
	d := trends(api.IntervalDay, ms,
		ev("app_open", wave(r, ms, 5200, 0.25, 0.06, 0.15)),
		ev("export_done", wave(r, ms, 2900, 0.35, 0.10, 0.25)),
		ev("share_tap", wave(r, ms, 1400, 0.40, 0.14, -0.10)))
	d.Title = "事件数 · 近 30 天"
	d.Height = 240
	prev := trends(api.IntervalDay, ms,
		ev("app_open", wave(r, ms, 4700, 0.25, 0.06, 0.10)),
		ev("export_done", wave(r, ms, 2500, 0.35, 0.10, 0.20)),
		ev("share_tap", wave(r, ms, 1500, 0.40, 0.14, -0.05)))
	return d.WithCompare(prev)
}

// dense is a year of daily values, k series.
func dense(k int) widgets.LineData {
	r := rand.New(rand.NewPCG(3, 4))
	ms := buckets(365, api.IntervalDay)
	var ss []api.TrendSeries
	for s := range k {
		vals := make([]float64, len(ms))
		for i := range vals {
			season := 1 + 0.18*math.Sin(float64(i)/365*2*math.Pi*2+float64(s))
			launch := 1.0
			if i > 200 {
				launch = 1.35
			}
			vals[i] = math.Round(1800 * (1 - 0.25*float64(s)) * season * launch * (1 + 0.08*(r.Float64()*2-1)))
		}
		ss = append(ss, ev([]string{"DAU", "导出用户", "分享用户"}[s], vals))
	}
	d := trends(api.IntervalDay, ms, ss...)
	d.Title = "DAU · 近 365 天"
	if k > 1 {
		d.Title = "活跃 · 近 365 天 × 3 条"
	}
	d.Area = k == 1
	d.Height = 200
	return d
}

func lineEmpty() widgets.LineData {
	d := trends(api.IntervalDay, buckets(7, api.IntervalDay))
	d.Title = "空：没有序列"
	return d
}

func lineZero() widgets.LineData {
	ms := buckets(14, api.IntervalDay)
	d := trends(api.IntervalDay, ms, ev("purchase", make([]float64, len(ms))))
	d.Title = "全 0"
	return d
}

func lineSingle() widgets.LineData {
	d := trends(api.IntervalDay, buckets(1, api.IntervalDay), ev("app_open", []float64{4210}), ev("export_done", []float64{2380}))
	d.Title = "单点：今天"
	return d
}

// lineGaps is a response missing buckets (the adapter puts them back as
// 0) and a comparison with no data for its first days (NaN breaks the
// dashed line).
func lineGaps() widgets.LineData {
	r := rand.New(rand.NewPCG(9, 9))
	ms := buckets(21, api.IntervalDay)
	vals := wave(r, ms, 800, 0.3, 0.1, 0)
	var keepMs []int64
	var keepV []float64
	for i := range ms {
		if i%5 == 3 || i == 10 || i == 11 {
			continue
		}
		keepMs = append(keepMs, ms[i])
		keepV = append(keepV, vals[i])
	}
	d := trends(api.IntervalDay, keepMs, ev("export_done", keepV))
	d.Title = "缺桶：响应少了 6 个桶，补 0"
	prev := trends(api.IntervalDay, ms, ev("export_done", wave(r, ms, 700, 0.3, 0.1, 0)))
	d = d.WithCompare(prev)
	for i := range 6 {
		d.Compare[0].Values[i] = math.NaN()
	}
	return d
}

func lineHourly() widgets.LineData {
	r := rand.New(rand.NewPCG(11, 12))
	ms := buckets(48, api.IntervalHour)
	vals := make([]float64, len(ms))
	for i, m := range ms {
		h := time.UnixMilli(m).In(tokyo).Hour()
		vals[i] = math.Round(300 + 260*math.Sin(float64(h-8)/24*2*math.Pi) + 40*r.Float64())
	}
	d := trends(api.IntervalHour, ms, ev("app_open", vals))
	d.Title = "按小时 · 48 小时（Asia/Tokyo）"
	d.Area = true
	return d
}

func lineMonthly() widgets.LineData {
	r := rand.New(rand.NewPCG(13, 14))
	ms := buckets(18, api.IntervalMonth)
	d := trends(api.IntervalMonth, ms, ev("新用户", wave(r, ms, 42000, 0, 0.2, 0.8)), ev("付费用户", wave(r, ms, 9000, 0, 0.2, 1.1)))
	d.Title = "按月 · 18 个月（跨年）"
	return d
}

// lineMany is 11 breakdown values with long names: TopN keeps 7 and
// folds 4 into 其他.
func lineMany() widgets.LineData {
	r := rand.New(rand.NewPCG(15, 16))
	ms := buckets(30, api.IntervalDay)
	names := []string{"1.5.1", "1.5.0", "1.4.3-beta.4+build.20261120", "1.4.2", "1.4.1", "1.4.0", "2.5.9", "2.5.8", "2.5.7", "$not_set", "$other"}
	var ss []api.TrendSeries
	for i, n := range names {
		s := ev("app_open", wave(r, ms, 3000/float64(i+1), 0.2, 0.1, 0))
		s.Breakdown = n
		ss = append(ss, s)
	}
	d := trends(api.IntervalDay, ms, ss...)
	d.Title = "按版本拆分 · 11 个值 → 7 + 其他"
	d.Height = 260
	return d
}

// lineExtreme is billions on one chart and tiny ratios on another.
func lineExtreme() (big, tiny widgets.LineData) {
	r := rand.New(rand.NewPCG(17, 18))
	ms := buckets(30, api.IntervalDay)
	big = trends(api.IntervalDay, ms, ev("$pageview", wave(r, ms, 3.4e9, 0.1, 0.05, 0.3)))
	big.Title = "极端值：十亿级"
	tinyVals := make([]float64, len(ms))
	for i := range tinyVals {
		tinyVals[i] = 0.001 + 0.003*r.Float64()
	}
	tiny = trends(api.IntervalDay, ms, ev("崩溃率", tinyVals))
	tiny.Title = "极端值：0–0.4%"
	tiny.Kind = widgets.Percent
	return big, tiny
}

func barSingle() widgets.BarData {
	r := rand.New(rand.NewPCG(5, 6))
	ms := buckets(30, api.IntervalDay)
	d := trends(api.IntervalDay, ms, ev("事件", wave(r, ms, 49000, 0.3, 0.08, 0.25))).Bars(false)
	d.Title = "每日事件数"
	d.Height = 200
	return d
}

func barStacked() widgets.BarData {
	r := rand.New(rand.NewPCG(5, 6))
	ms := buckets(30, api.IntervalDay)
	ios := api.TrendSeries{Event: "app_open", Breakdown: "iOS", Values: wave(r, ms, 31000, 0.3, 0.08, 0.2)}
	and := api.TrendSeries{Event: "app_open", Breakdown: "Android", Values: wave(r, ms, 18000, 0.3, 0.12, 0.35)}
	web := api.TrendSeries{Event: "app_open", Breakdown: "$not_set", Values: wave(r, ms, 2500, 0.1, 0.3, 0)}
	d := trends(api.IntervalDay, ms, ios, and, web).Bars(true)
	d.Title = "每日事件数 · 按平台堆叠"
	return d
}

func barFew() widgets.BarData {
	ms := buckets(3, api.IntervalWeek)
	d := trends(api.IntervalWeek, ms, ev("export_done", []float64{18200, 20410, 17730}), ev("share_tap", []float64{6100, 7020, 5900})).Bars(false)
	d.Title = "3 个桶 · 按周，两条并排"
	d.Height = 180
	return d
}

func barMany() widgets.BarData {
	r := rand.New(rand.NewPCG(19, 20))
	ms := buckets(90, api.IntervalDay)
	d := trends(api.IntervalDay, ms, ev("crash", wave(r, ms, 120, 0.2, 0.4, -0.3))).Bars(false)
	d.Title = "90 个桶"
	d.Height = 180
	return d
}

func crashFree() widgets.CrashFreeData {
	f := func(v float64) *float64 { return &v }
	rows := []api.CrashFreeRow{
		{AppVersion: "1.5.1", Build: "27", Users: 15200, CrashedUsers: 71, CrashFreeRate: f(1 - 71.0/15200)},
		{AppVersion: "1.5.0", Build: "141", Users: 8100, CrashedUsers: 122, CrashFreeRate: f(1 - 122.0/8100)},
		{AppVersion: "1.4.3", Build: "130", Users: 2100, CrashedUsers: 9, CrashFreeRate: f(1 - 9.0/2100)},
		{AppVersion: "1.4.3-beta.4+build.20261120", Build: "128", Users: 310, CrashedUsers: 14, CrashFreeRate: f(1 - 14.0/310)},
		{AppVersion: "2.5.9", Build: "301", Users: 940, CrashedUsers: 2, CrashFreeRate: f(1 - 2.0/940)},
		{AppVersion: "2.5.0", Build: "260", Users: 0, CrashedUsers: 0},
	}
	return widgets.FromCrashFree(api.CrashFreeResponse{Rows: rows})
}

func funnel4() widgets.FunnelData {
	d := widgets.FromFunnel(api.FunnelResponse{Overall: api.FunnelGroup{Steps: []api.FunnelStepResult{
		{Event: "app_open", Users: 18420},
		{Event: "studio_open", Users: 11230, MedianMsFromPrev: 41000},
		{Event: "export_done", Users: 6120, MedianMsFromPrev: 312000},
		{Event: "share_tap", Users: 1730, MedianMsFromPrev: 95000},
	}}})
	d.Title = "漏斗 · 4 步（近 7 天）"
	return d
}

func funnel8() widgets.FunnelData {
	names := []string{"app_open", "onboarding_permission_photo_library_granted", "template_gallery_open", "template_pick", "editor_timeline_first_clip_added", "export_start", "export_done", "share_sheet_completed_to_instagram_story"}
	users := []int64{24000, 19800, 14100, 9020, 0, 0, 0, 0}
	var steps []api.FunnelStepResult
	for i, n := range names {
		steps = append(steps, api.FunnelStepResult{Event: n, Users: users[i]})
	}
	d := widgets.FromFunnel(api.FunnelResponse{Overall: api.FunnelGroup{Steps: steps}})
	d.Title = "漏斗 · 8 步，长名字，中途 0 人"
	return d
}

// retention is n daily (or weekly) cohorts, each with the periods that
// have come.
func retention(n int, iv api.Interval, periods int) widgets.RetentionData {
	r := rand.New(rand.NewPCG(7, 8))
	ms := buckets(n, iv)
	var cs []api.RetentionCohort
	for k, m := range ms {
		users := int64(900 + r.IntN(600))
		co := api.RetentionCohort{StartMs: m, Users: users}
		for p := range min(periods, n-k) {
			share := 1.0
			if p > 0 {
				share = 0.42*math.Pow(float64(p), -0.45) + 0.03*(r.Float64()*2-1)
			}
			co.Retained = append(co.Retained, int64(math.Round(share*float64(users))))
		}
		cs = append(cs, co)
	}
	d := widgets.FromRetention(api.RetentionResponse{Interval: iv, Cohorts: cs}, tokyo)
	d.Title = fmt.Sprintf("留存 · %d 个群组 × %d 列（app_open → 任意事件）", n, periods)
	return d
}

// retentionLong is more cohorts than fit: the rows scroll, the header
// stays.
func retentionLong() widgets.RetentionData {
	d := retention(24, api.IntervalDay, 8)
	d.Title = "留存 · 24 个群组（超过 10 行滚动，表头固定）"
	return d
}

func stats() []widgets.StatData {
	r := rand.New(rand.NewPCG(21, 22))
	ms := buckets(14, api.IntervalDay)
	return []widgets.StatData{
		{Title: "活跃用户（DAU）", Value: 5210, Prev: 4870, Spark: wave(r, ms, 5000, 0.2, 0.05, 0.1)},
		{Title: "事件数", Value: 1.284e6, Prev: 1.31e6, Spark: wave(r, ms, 1.3e6, 0.2, 0.05, 0)},
		{Title: "新崩溃", Value: 7, Prev: 3, LowerIsBetter: true, Spark: wave(r, ms, 4, 0, 0.6, 0), Note: "2 个回归"},
		{Title: "无崩溃用户率", Value: 0.9921, Prev: 0.9887, Kind: widgets.Percent, Note: "近 7 天"},
	}
}
