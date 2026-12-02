package anakit

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

var tokyo, _ = time.LoadLocation("Asia/Tokyo")

func TestIntervals(t *testing.T) {
	cases := []struct {
		span    time.Duration
		def     api.Interval
		allowed []api.Interval
	}{
		{24 * time.Hour, api.IntervalHour, []api.Interval{"hour", "day"}},
		{7 * day, api.IntervalDay, []api.Interval{"hour", "day"}},
		{14 * day, api.IntervalDay, []api.Interval{"hour", "day", "week"}},
		{30 * day, api.IntervalDay, []api.Interval{"day", "week"}},
		{90 * day, api.IntervalWeek, []api.Interval{"day", "week", "month"}},
		{365 * day, api.IntervalMonth, []api.Interval{"day", "week", "month"}},
	}
	for _, c := range cases {
		def, allowed := Intervals(c.span)
		if def != c.def || !reflect.DeepEqual(allowed, c.allowed) {
			t.Errorf("Intervals(%v) = %s %v, want %s %v", c.span, def, allowed, c.def, c.allowed)
		}
		if !slices.Contains(allowed, def) {
			t.Errorf("default %s of %v not allowed", def, c.span)
		}
	}
	if got := ClampInterval(api.IntervalHour, 90*day); got != api.IntervalWeek {
		t.Errorf("90 days by the hour → %s", got)
	}
	if got := ClampInterval(api.IntervalMonth, 7*day); got != api.IntervalDay {
		t.Errorf("7 days by the month → %s", got)
	}
	if got := ClampInterval(api.IntervalWeek, 30*day); got != api.IntervalWeek {
		t.Errorf("30 days by the week → %s", got)
	}
	if got := ClampInterval("", 24*time.Hour); got != api.IntervalHour {
		t.Errorf("no choice → %s", got)
	}
	if a, b := PrevRange(100, 160); a != 40 || b != 100 {
		t.Errorf("PrevRange %d %d", a, b)
	}
}

func TestTrendTableCSV(t *testing.T) {
	d0 := time.Date(2026, 11, 26, 0, 0, 0, 0, tokyo).UnixMilli()
	d1 := time.Date(2026, 11, 27, 0, 0, 0, 0, tokyo).UnixMilli()
	r := api.TrendsResponse{
		Interval:  api.IntervalDay,
		BucketsMs: []int64{d0, d1},
		Series: []api.TrendSeries{
			{Event: "app_open", Breakdown: "ios", Values: []float64{3, 4}, Total: 7},
			{Event: "app_open", Breakdown: api.BreakdownNotSet, Values: []float64{0, 1}, Total: 1},
			{Event: "export", Breakdown: `a,"b"`, Values: []float64{2}, Total: 2},
		},
	}
	tb := TrendTable(r, tokyo, widgets.Count)
	if want := []string{"app_open · ios", "app_open · （未设置）", `export · a,"b"`}; !reflect.DeepEqual(tb.Columns, want) {
		t.Errorf("columns %q", tb.Columns)
	}
	want := "时间,app_open · ios,app_open · （未设置）,\"export · a,\"\"b\"\"\"\n" +
		"2026-11-26,3,0,2\n" +
		"2026-11-27,4,1,\n"
	if got := tb.CSV(nil); got != want {
		t.Errorf("CSV\n%s\nwant\n%s", got, want)
	}
	if got := tb.CSV([]int{1, 9}); got != "时间,app_open · ios,app_open · （未设置）,\"export · a,\"\"b\"\"\"\n2026-11-27,4,1,\n" {
		t.Errorf("CSV of row 1: %q", got)
	}
	// Means keep their decimals.
	pu := TrendTable(api.TrendsResponse{Interval: api.IntervalHour, BucketsMs: []int64{d1}, Series: []api.TrendSeries{{Values: []float64{1.23456}}}}, tokyo, widgets.Decimal)
	if got := pu.CSV(nil); got != "时间,所有事件\n2026-11-27 00:00,1.2346\n" {
		t.Errorf("per-user CSV %q", got)
	}
	if got := BucketLabel(d1, api.IntervalMonth, tokyo); got != "2026-11" {
		t.Errorf("month label %q", got)
	}
}

func TestTimeWords(t *testing.T) {
	ms := time.Date(2026, 11, 27, 0, 30, 5, 0, time.UTC).UnixMilli()
	if got := FormatTime(ms, tokyo); got != "2026-11-27 09:30:05" {
		t.Errorf("FormatTime Tokyo %q", got)
	}
	if got := ShortTime(ms, tokyo); got != "11-27 09:30:05" {
		t.Errorf("ShortTime %q", got)
	}
	ny, _ := time.LoadLocation("America/New_York")
	if got := FormatTime(ms, ny); got != "2026-11-26 19:30:05" {
		t.Errorf("FormatTime New York %q", got)
	}
	now := time.UnixMilli(ms)
	cases := map[time.Duration]string{
		10 * time.Second: "刚刚",
		5 * time.Minute:  "5 分钟前",
		3 * time.Hour:    "3 小时前",
		49 * time.Hour:   "2 天前",
		40 * day:         "2026-10-18",
		-2 * time.Hour:   "2026-11-27",
	}
	for ago, want := range cases {
		if got := Relative(now.Add(-ago).UnixMilli(), now, tokyo); got != want {
			t.Errorf("Relative(%v ago) = %q, want %q", ago, got, want)
		}
	}
	if Relative(0, now, tokyo) != "—" || FormatTime(0, tokyo) != "—" {
		t.Error("zero time")
	}
	if got := DayTitle(ms, tokyo); got != "2026年11月27日 周五" {
		t.Errorf("DayTitle %q", got)
	}
	if Took(85*time.Millisecond) != "85 ms" || Took(1250*time.Millisecond) != "1.2 s" {
		t.Error("Took")
	}
}

func TestPropSummary(t *testing.T) {
	props := map[string]json.RawMessage{
		"$lib":     json.RawMessage(`"flutter"`),
		"screen":   json.RawMessage(`"settings/advanced/very/long/path"`),
		"count":    json.RawMessage(`3`),
		"vip":      json.RawMessage(`true`),
		"order_id": json.RawMessage(`12345678901234567890`),
		"tags":     json.RawMessage(`[ "4k", "hdr" ]`),
	}
	if got := PropSummary(props, 3, 12, 0); got != "count=3 · order_id=12345678901… · screen=settings/ad… · …" {
		t.Errorf("3 keys: %q", got)
	}
	if got := PropSummary(props, 10, 0, 0); got != `count=3 · order_id=12345678901234567890 · screen=settings/advanced/very/long/path · tags=["4k","hdr"] · vip=true · $lib=flutter` {
		t.Errorf("all keys: %q", got)
	}
	if got := PropSummary(props, 10, 0, 20); got != "count=3 · order_id=…" {
		t.Errorf("cut at 20: %q", got)
	}
	if PropSummary(nil, 3, 10, 10) != "" {
		t.Error("no props")
	}
	if got := Cut("用户属性很长", 4); got != "用户属…" {
		t.Errorf("Cut runes %q", got)
	}
}

func ev(ts int64, id string) api.Event { return api.Event{ID: id, TS: ts} }

func ids(es []api.Event) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return out
}

func TestMergeEvents(t *testing.T) {
	// Page 1 ends inside a millisecond holding four events; page 2 starts
	// with the rest of it, and the poll brings a newer one and one again.
	p1 := []api.Event{ev(300, "e"), ev(200, "d"), ev(200, "c")}
	p2 := []api.Event{ev(200, "b"), ev(200, "a"), ev(100, "z")}
	got := MergeEvents(p1, p2)
	if want := []string{"e", "d", "c", "b", "a", "z"}; !reflect.DeepEqual(ids(got), want) {
		t.Errorf("pages: %v", ids(got))
	}
	// A page asked again overlaps: nothing twice.
	got = MergeEvents(got, p2)
	polled := []api.Event{ev(400, "n"), ev(300, "e"), ev(200, "d")}
	got = MergeEvents(got, polled)
	if want := []string{"n", "e", "d", "c", "b", "a", "z"}; !reflect.DeepEqual(ids(got), want) {
		t.Errorf("after the poll: %v", ids(got))
	}
}

func TestMergeEventsKeepsIDsUnique(t *testing.T) {
	p1 := []api.Event{ev(300, "c"), ev(200, "c")} // the same id twice (a redelivery)
	got := MergeEvents(p1, []api.Event{ev(300, "c")})
	if len(got) != 1 || got[0].TS != 300 {
		t.Errorf("one row per id, the first kept: %+v", got)
	}
}

func TestTimelineByDay(t *testing.T) {
	at := func(d, h int) int64 { return time.Date(2026, 11, d, h, 0, 0, 0, tokyo).UnixMilli() }
	page1 := []api.TimelineItem{
		{Kind: api.TimelineCrash, TS: at(27, 10), Crash: &api.TimelineCrashRef{EventID: "x1", ShortID: "DEMO-1"}},
		{Kind: api.TimelineEvent, TS: at(27, 9), Event: &api.Event{ID: "e1"}},
		{Kind: api.TimelineEvent, TS: at(27, 0), Event: &api.Event{ID: "e2"}},
	}
	page2 := []api.TimelineItem{
		{Kind: api.TimelineEvent, TS: at(27, 0), Event: &api.Event{ID: "e2"}}, // again
		{Kind: api.TimelineEvent, TS: at(26, 23), Event: &api.Event{ID: "e3"}},
		{Kind: api.TimelineEvent, TS: at(25, 8), Event: &api.Event{ID: "e4"}},
	}
	items := MergeTimeline(page1, page2)
	if len(items) != 5 {
		t.Fatalf("merged %d items", len(items))
	}
	rows := ByDay(items, tokyo)
	var got []string
	for _, r := range rows {
		if r.Item == nil {
			got = append(got, "# "+r.Day)
		} else {
			got = append(got, ItemID(*r.Item))
		}
	}
	want := []string{"# 2026年11月27日 周五", "c:x1", "e:e1", "e:e2", "# 2026年11月26日 周四", "e:e3", "# 2026年11月25日 周三", "e:e4"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("by day\n got %q\nwant %q", got, want)
	}
	// In UTC, 00:00 Tokyo is the day before.
	utc := ByDay(items, time.UTC)
	if utc[0].Day != "2026年11月27日 周五" || utc[3].Day != "2026年11月26日 周四" {
		t.Errorf("UTC days: %q %q", utc[0].Day, utc[3].Day)
	}
}

func TestDayN(t *testing.T) {
	r := api.RetentionResponse{Interval: api.IntervalDay, Cohorts: []api.RetentionCohort{
		{StartMs: 1, Users: 10, Retained: []int64{10, 4, 3, 1, 1, 1, 1, 2}},
		{StartMs: 2, Users: 0, Retained: []int64{0, 0}},
		{StartMs: 3, Users: 5, Retained: []int64{5, 1}},
		{StartMs: 4, Users: 8, Retained: []int64{8}},
	}}
	d1 := DayN(r, 1)
	if d1[0] != 0.4 || !math.IsNaN(d1[1]) || d1[2] != 0.2 || !math.IsNaN(d1[3]) {
		t.Errorf("day 1 %v", d1)
	}
	d7 := DayN(r, 7)
	if d7[0] != 0.2 || !math.IsNaN(d7[2]) {
		t.Errorf("day 7 %v", d7)
	}
	lines := DayNLines(r, DayNs, "天")
	if len(lines) != 2 || lines[0].Name != "第 1 天" || lines[1].Name != "第 7 天" {
		t.Errorf("lines %+v", lines)
	}
	if RetentionPeriods(7*day, api.IntervalDay) != 8 || RetentionPeriods(30*day, api.IntervalDay) != 31 ||
		RetentionPeriods(90*day, api.IntervalDay) != 31 || RetentionPeriods(24*time.Hour, api.IntervalDay) != 2 ||
		RetentionPeriods(30*day, api.IntervalWeek) != 5 {
		t.Error("RetentionPeriods")
	}
}

func TestFunnelRows(t *testing.T) {
	rows := FunnelRows([]api.FunnelStepResult{
		{Event: "app_open", Users: 50},
		{Event: "export_start", Users: 20, MedianMsFromPrev: 90_000},
		{Event: "export_done", Users: 0},
		{Event: "share", Users: 0},
	})
	want := []FunnelRow{
		{Name: "app_open", Users: 50, FromPrev: "—", FromFirst: "100.0%", Median: "—"},
		{Name: "export_start", Users: 20, FromPrev: "40.0%", FromFirst: "40.0%", Dropped: 30, Median: rows[1].Median},
		{Name: "export_done", Users: 0, FromPrev: "0.0%", FromFirst: "0.0%", Dropped: 20, Median: "—"},
		{Name: "share", Users: 0, FromPrev: "—", FromFirst: "0.0%", Dropped: 0, Median: "—"},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("rows\n got %+v\nwant %+v", rows, want)
	}
	if rows[1].Median == "—" || rows[1].Median == "" {
		t.Errorf("median %q", rows[1].Median)
	}
	// Nobody at step 1: no division by zero anywhere.
	zero := FunnelRows([]api.FunnelStepResult{{Event: "a"}, {Event: "b"}})
	if zero[0].FromFirst != "—" || zero[1].FromPrev != "—" || zero[1].FromFirst != "—" {
		t.Errorf("zero %+v", zero)
	}
	if !math.IsNaN(Overall(nil)) || Overall([]api.FunnelStepResult{{Users: 4}, {Users: 1}}) != 0.25 {
		t.Error("Overall")
	}
}

func TestCountByBucket(t *testing.T) {
	got := CountByBucket([]int64{5, 10, 11, 19, 20, 29, 30, 4}, []int64{10, 20}, 30)
	if !reflect.DeepEqual(got, []float64{3, 2}) {
		t.Errorf("CountByBucket %v", got)
	}
	if got := CountByBucket([]int64{1}, nil, 9); len(got) != 0 {
		t.Errorf("no buckets %v", got)
	}
}

func TestAppendUnique(t *testing.T) {
	id := func(p api.Person) string { return p.DistinctID }
	got := AppendUnique([]api.Person{{DistinctID: "a"}, {DistinctID: "b"}}, []api.Person{{DistinctID: "b"}, {DistinctID: "c"}}, id)
	if len(got) != 3 || got[2].DistinctID != "c" {
		t.Errorf("AppendUnique %+v", got)
	}
}

func TestTrimCohorts(t *testing.T) {
	r := api.RetentionResponse{
		Cohorts: []api.RetentionCohort{{StartMs: 1}, {StartMs: 2, Users: 3}, {StartMs: 3}, {StartMs: 4, Users: 1}},
		Breakdowns: []api.RetentionGroup{
			{Breakdown: "ios", Cohorts: []api.RetentionCohort{{StartMs: 1}, {StartMs: 2, Users: 2, Retained: []int64{2, 1}}, {StartMs: 3}, {StartMs: 4, Users: 1, Retained: []int64{1}}}},
		},
	}
	got := TrimCohorts(r)
	if len(got.Cohorts) != 3 || got.Cohorts[0].StartMs != 2 || len(r.Cohorts) != 4 {
		t.Errorf("TrimCohorts %+v", got.Cohorts)
	}
	if len(got.Breakdowns) != 1 || len(got.Breakdowns[0].Cohorts) != 3 || got.Breakdowns[0].Cohorts[0].StartMs != 2 {
		t.Errorf("TrimCohorts breakdowns %+v", got.Breakdowns)
	}
	if len(TrimCohorts(api.RetentionResponse{Cohorts: []api.RetentionCohort{{StartMs: 1}}}).Cohorts) != 0 {
		t.Error("all empty")
	}
}

func TestRetentionBreakdownCurves(t *testing.T) {
	d0 := time.Date(2026, 11, 20, 0, 0, 0, 0, tokyo).UnixMilli()
	d1 := time.Date(2026, 11, 21, 0, 0, 0, 0, tokyo).UnixMilli()
	r := api.RetentionResponse{
		Interval: api.IntervalDay,
		Cohorts: []api.RetentionCohort{
			{StartMs: d0, Users: 30, Retained: []int64{30, 15, 9}},
			{StartMs: d1, Users: 20, Retained: []int64{20, 10}},
		},
		Breakdowns: []api.RetentionGroup{
			{Breakdown: "ios", Cohorts: []api.RetentionCohort{
				{StartMs: d0, Users: 20, Retained: []int64{20, 12, 8}},
				{StartMs: d1, Users: 10, Retained: []int64{10, 6}},
			}},
			{Breakdown: "android", Cohorts: []api.RetentionCohort{
				{StartMs: d0, Users: 10, Retained: []int64{10, 3, 1}},
				{StartMs: d1, Users: 10, Retained: []int64{10, 4}},
			}},
		},
	}
	labels, series, sums := RetentionBreakdownCurves(r, tokyo, "天", func(s string) string {
		if s == "ios" {
			return "iOS"
		}
		return "Android"
	}, nil)
	if !reflect.DeepEqual(labels, []string{"第 0 天", "第 1 天", "第 2 天"}) {
		t.Fatalf("labels %v", labels)
	}
	if len(series) != 2 || series[0].Name != "iOS" || series[1].Name != "Android" {
		t.Fatalf("series %+v", series)
	}
	// iOS weighted avg: d0=30/30=1, d1=18/30=0.6, d2=8/20=0.4
	if math.Abs(series[0].Values[1]-0.6) > 1e-9 || math.Abs(series[0].Values[2]-0.4) > 1e-9 {
		t.Errorf("ios avg %v", series[0].Values)
	}
	// Android weighted avg: d0=20/20=1, d1=7/20=0.35, d2=1/10=0.1
	if math.Abs(series[1].Values[1]-0.35) > 1e-9 || math.Abs(series[1].Values[2]-0.1) > 1e-9 {
		t.Errorf("android avg %v", series[1].Values)
	}
	if len(sums) != 2 || sums[0].Users != 30 || sums[1].Users != 20 {
		t.Errorf("summaries %+v", sums)
	}
}
