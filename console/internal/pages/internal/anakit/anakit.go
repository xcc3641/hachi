// Package anakit holds the pure parts the analytics pages share:
// granularity rules, the trend table and its CSV, time in words, event
// property summaries, merging cursor pages, the timeline by day, the
// retention day-N lines and the funnel's table. All tested in
// anakit_test.go.
package anakit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// --- granularity ---

// AllIntervals in the picker's order.
var AllIntervals = []api.Interval{api.IntervalHour, api.IntervalDay, api.IntervalWeek, api.IntervalMonth}

// IntervalLabel is a granularity in words.
func IntervalLabel(i api.Interval) string {
	switch i {
	case api.IntervalHour:
		return "按小时"
	case api.IntervalDay:
		return "按天"
	case api.IntervalWeek:
		return "按周"
	case api.IntervalMonth:
		return "按月"
	}
	return string(i)
}

const day = 24 * time.Hour

// Intervals are the granularities that make sense for a range of span:
// hours up to 14 days (the server stops at 1000 buckets, about 41 days),
// days always, weeks from 14 days, months from 60 days. def is the
// default: hours up to 2 days, days up to 60, weeks up to 180, else
// months.
func Intervals(span time.Duration) (def api.Interval, allowed []api.Interval) {
	if span <= 14*day {
		allowed = append(allowed, api.IntervalHour)
	}
	allowed = append(allowed, api.IntervalDay)
	if span >= 14*day {
		allowed = append(allowed, api.IntervalWeek)
	}
	if span >= 60*day {
		allowed = append(allowed, api.IntervalMonth)
	}
	switch {
	case span <= 2*day:
		def = api.IntervalHour
	case span <= 60*day:
		def = api.IntervalDay
	case span <= 180*day:
		def = api.IntervalWeek
	default:
		def = api.IntervalMonth
	}
	return def, allowed
}

// ClampInterval is want when it is allowed for span, else the default
// (an empty want is the default too).
func ClampInterval(want api.Interval, span time.Duration) api.Interval {
	def, allowed := Intervals(span)
	if slices.Contains(allowed, want) {
		return want
	}
	return def
}

// PrevRange is the period of the same length just before [from, to).
func PrevRange(fromMs, toMs int64) (int64, int64) {
	return fromMs - (toMs - fromMs), fromMs
}

// --- the trend table ---

// Table is a trend as rows: a bucket per row, a series per column.
type Table struct {
	Columns []string    // series names
	Times   []string    // bucket labels
	Values  [][]float64 // [bucket][series]
	Totals  []float64   // per series, over the range
	Kind    widgets.Kind
}

// SeriesName names a trend series as the chart does: the event (所有事件
// for none), its breakdown value ((未设置), 其他), both when several events.
func SeriesName(s api.TrendSeries, manyEvents bool) string {
	ev := s.Event
	if ev == "" {
		ev = "所有事件"
	}
	if s.Breakdown == "" {
		return ev
	}
	b := s.Breakdown
	switch b {
	case api.BreakdownNotSet:
		b = "（未设置）"
	case "$other":
		b = "其他"
	}
	if manyEvents {
		return ev + " · " + b
	}
	return b
}

// TrendTable lays r out in tz: every bucket of r (the server fills empty
// ones), every series (not folded as the chart's 其他).
func TrendTable(r api.TrendsResponse, tz *time.Location, kind widgets.Kind) Table {
	events := map[string]bool{}
	for _, s := range r.Series {
		events[s.Event] = true
	}
	t := Table{Kind: kind}
	for _, s := range r.Series {
		t.Columns = append(t.Columns, SeriesName(s, len(events) > 1))
		t.Totals = append(t.Totals, s.Total)
	}
	for i, ms := range r.BucketsMs {
		t.Times = append(t.Times, BucketLabel(ms, r.Interval, tz))
		row := make([]float64, len(r.Series))
		for j, s := range r.Series {
			row[j] = math.NaN()
			if i < len(s.Values) {
				row[j] = s.Values[i]
			}
		}
		t.Values = append(t.Values, row)
	}
	return t
}

// BucketLabel writes a bucket's start for a table: 2026-11-27 14:00 by
// the hour, 2026-11-27 by the day or week, 2026-11 by the month.
func BucketLabel(ms int64, iv api.Interval, tz *time.Location) string {
	if tz == nil {
		tz = time.UTC
	}
	t := time.UnixMilli(ms).In(tz)
	switch iv {
	case api.IntervalHour:
		return t.Format("2006-01-02 15:04")
	case api.IntervalMonth:
		return t.Format("2006-01")
	}
	return t.Format("2006-01-02")
}

// Cell writes a table value: whole numbers for counts, up to 4 decimals
// for means, blank for none.
func Cell(v float64, k widgets.Kind) string {
	if math.IsNaN(v) {
		return ""
	}
	if k == widgets.Count {
		return fmt.Sprintf("%.0f", v)
	}
	s := fmt.Sprintf("%.4f", v)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s
}

// CSV is the table as RFC 4180 text with a 时间 column first; rows picks
// some rows (nil for all), in the table's order.
func (t Table) CSV(rows []int) string {
	var b strings.Builder
	write := func(fields []string) {
		for i, f := range fields {
			if i > 0 {
				b.WriteByte(',')
			}
			if strings.ContainsAny(f, ",\"\n\r") {
				f = `"` + strings.ReplaceAll(f, `"`, `""`) + `"`
			}
			b.WriteString(f)
		}
		b.WriteString("\n")
	}
	write(append([]string{"时间"}, t.Columns...))
	if rows == nil {
		rows = make([]int, len(t.Times))
		for i := range rows {
			rows[i] = i
		}
	}
	for _, i := range rows {
		if i < 0 || i >= len(t.Times) {
			continue
		}
		f := []string{t.Times[i]}
		for _, v := range t.Values[i] {
			f = append(f, Cell(v, t.Kind))
		}
		write(f)
	}
	return b.String()
}

// --- time in words ---

// FormatTime writes ms in tz to the second: 2026-11-27 14:03:05.
func FormatTime(ms int64, tz *time.Location) string {
	if ms == 0 {
		return "—"
	}
	if tz == nil {
		tz = time.UTC
	}
	return time.UnixMilli(ms).In(tz).Format("2006-01-02 15:04:05")
}

// Relative writes how long ago ms was at now: 刚刚, 5 分钟前, 3 小时前,
// 2 天前; past 30 days (and in the future) the date in tz.
func Relative(ms int64, now time.Time, tz *time.Location) string {
	if ms == 0 {
		return "—"
	}
	d := now.Sub(time.UnixMilli(ms))
	switch {
	case d < -time.Minute:
		return FormatDate(ms, tz)
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d/time.Minute))
	case d < day:
		return fmt.Sprintf("%d 小时前", int(d/time.Hour))
	case d < 30*day:
		return fmt.Sprintf("%d 天前", int(d/day))
	}
	return FormatDate(ms, tz)
}

// FormatDate writes ms's day in tz: 2026-11-27.
func FormatDate(ms int64, tz *time.Location) string {
	if tz == nil {
		tz = time.UTC
	}
	return time.UnixMilli(ms).In(tz).Format("2006-01-02")
}

// DayTitle is a timeline's day header in tz: 11月27日 周五.
func DayTitle(ms int64, tz *time.Location) string {
	if tz == nil {
		tz = time.UTC
	}
	t := time.UnixMilli(ms).In(tz)
	return fmt.Sprintf("%d年%d月%d日 %s", t.Year(), t.Month(), t.Day(), [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[t.Weekday()])
}

// Took writes a query's time: 85 ms, 1.2 s.
func Took(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%d ms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1f s", d.Seconds())
}

// --- event properties ---

// PropSummary writes the first keys of props, in key order, as
// k=v · k=v: keys starting with $ last, string values bare, each value cut
// at valLen runes and the whole at maxLen, with … where cut. max keys at
// most.
func PropSummary(props map[string]json.RawMessage, max, valLen, maxLen int) string {
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		di, dj := strings.HasPrefix(keys[i], "$"), strings.HasPrefix(keys[j], "$")
		if di != dj {
			return dj
		}
		return keys[i] < keys[j]
	})
	var parts []string
	for i, k := range keys {
		if i == max {
			parts = append(parts, "…")
			break
		}
		parts = append(parts, k+"="+Cut(ValueText(props[k]), valLen))
	}
	return Cut(strings.Join(parts, " · "), maxLen)
}

// ValueText writes a JSON value for a person: strings without quotes,
// the rest as compact JSON.
func ValueText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return string(raw)
	}
	return b.String()
}

// Cut shortens s to n runes, the last one …; n ≤ 0 keeps it.
func Cut(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// PrettyJSON indents v two spaces, map keys sorted.
func PrettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// --- cursor pages ---

// MergeEvents puts page into have: one row per event id (the copy
// already there stays), newest first, ties by id descending as the
// server's (ts, event_id) cursor orders them.
func MergeEvents(have, page []api.Event) []api.Event {
	seen := make(map[string]bool, len(have)+len(page))
	out := make([]api.Event, 0, len(have)+len(page))
	for _, list := range [][]api.Event{have, page} {
		for _, e := range list {
			if seen[e.ID] {
				continue
			}
			seen[e.ID] = true
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b api.Event) int {
		switch {
		case a.TS != b.TS:
			if a.TS > b.TS {
				return -1
			}
			return 1
		case a.ID > b.ID:
			return -1
		case a.ID < b.ID:
			return 1
		}
		return 0
	})
	return out
}

// ItemID is a timeline item's id: its event's, or its crash's.
func ItemID(it api.TimelineItem) string {
	switch {
	case it.Event != nil:
		return "e:" + it.Event.ID
	case it.Crash != nil:
		return "c:" + it.Crash.EventID
	}
	return fmt.Sprintf("t:%d", it.TS)
}

// MergeTimeline appends page to have, without items already there, newest
// first.
func MergeTimeline(have, page []api.TimelineItem) []api.TimelineItem {
	seen := make(map[string]bool, len(have)+len(page))
	out := make([]api.TimelineItem, 0, len(have)+len(page))
	for _, list := range [][]api.TimelineItem{have, page} {
		for _, it := range list {
			id := ItemID(it)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, it)
		}
	}
	slices.SortStableFunc(out, func(a, b api.TimelineItem) int {
		switch {
		case a.TS > b.TS:
			return -1
		case a.TS < b.TS:
			return 1
		}
		return 0
	})
	return out
}

// TimelineRow is a row of the timeline as drawn: a day header (Item nil)
// or an item.
type TimelineRow struct {
	Day  string
	Item *api.TimelineItem
}

// ByDay puts a header before the first item of each day of tz; items are
// newest first.
func ByDay(items []api.TimelineItem, tz *time.Location) []TimelineRow {
	var out []TimelineRow
	last := ""
	for i := range items {
		d := DayTitle(items[i].TS, tz)
		if d != last {
			out = append(out, TimelineRow{Day: d})
			last = d
		}
		out = append(out, TimelineRow{Day: d, Item: &items[i]})
	}
	return out
}

// --- retention ---

// DayNs are the periods drawn as lines under the grid.
var DayNs = []int{1, 7, 14, 30}

// DayN is the share of each cohort back in period n, one value per
// cohort in r's order: NaN where the period has not come (or no one
// started).
func DayN(r api.RetentionResponse, n int) []float64 {
	out := make([]float64, len(r.Cohorts))
	for i, c := range r.Cohorts {
		out[i] = math.NaN()
		if n < len(c.Retained) && c.Users > 0 {
			out[i] = float64(c.Retained[n]) / float64(c.Users)
		}
	}
	return out
}

// DayNLines are the day-N lines of r that have at least one value, for
// the periods ns.
func DayNLines(r api.RetentionResponse, ns []int, unit string) []widgets.Series {
	var out []widgets.Series
	for _, n := range ns {
		v := DayN(r, n)
		if slices.ContainsFunc(v, func(x float64) bool { return !math.IsNaN(x) }) {
			out = append(out, widgets.Series{Name: fmt.Sprintf("第 %d %s", n, unit), Values: v})
		}
	}
	return out
}

// RetentionPeriods is how many periods to ask for a range of span: up to
// day 30 (0…30) by the day, week 12 by the week, never past the range.
func RetentionPeriods(span time.Duration, iv api.Interval) int {
	if iv == api.IntervalWeek {
		return min(max(int(span/(7*day))+1, 2), 13)
	}
	return min(max(int(span/day)+1, 2), 31)
}

// --- the funnel ---

// FunnelRow is a step of the funnel's table.
type FunnelRow struct {
	Name      string
	Users     int64
	FromPrev  string // 相对上一步, — on step 1 and after 0 people
	FromFirst string // 相对第一步
	Dropped   int64
	Median    string // 与上一步的中位间隔
}

// FunnelRows computes the table of a funnel's steps on the client: rates
// of 0 people are —, never a division by zero.
func FunnelRows(steps []api.FunnelStepResult) []FunnelRow {
	out := make([]FunnelRow, len(steps))
	var first int64
	if len(steps) > 0 {
		first = steps[0].Users
	}
	for i, s := range steps {
		name := s.Event
		if name == "" {
			name = "所有事件"
		}
		r := FunnelRow{Name: name, Users: s.Users, FromPrev: "—", FromFirst: rate(s.Users, first), Median: "—"}
		if i > 0 {
			p := steps[i-1].Users
			r.FromPrev = rate(s.Users, p)
			r.Dropped = max(0, p-s.Users)
			if s.MedianMsFromPrev > 0 {
				r.Median = widgets.FormatDuration(time.Duration(s.MedianMsFromPrev) * time.Millisecond)
			}
		}
		out[i] = r
	}
	return out
}

func rate(a, b int64) string {
	if b <= 0 {
		return "—"
	}
	return widgets.Percent.Full(float64(a) / float64(b))
}

// Overall is the share of step 1 that reached the last step, NaN for none.
func Overall(steps []api.FunnelStepResult) float64 {
	if len(steps) == 0 || steps[0].Users <= 0 {
		return math.NaN()
	}
	return float64(steps[len(steps)-1].Users) / float64(steps[0].Users)
}

// --- counting by bucket ---

// CountByBucket counts the times falling in each bucket: buckets are
// starts in order, the last one running to end. Times outside are left
// out.
func CountByBucket(times []int64, buckets []int64, end int64) []float64 {
	out := make([]float64, len(buckets))
	for _, t := range times {
		if len(buckets) == 0 || t < buckets[0] || t >= end {
			continue
		}
		i := sort.Search(len(buckets), func(i int) bool { return buckets[i] > t }) - 1
		out[i]++
	}
	return out
}

// AppendUnique appends the items of page whose id is not in have yet.
func AppendUnique[T any](have, page []T, id func(T) string) []T {
	seen := make(map[string]bool, len(have)+len(page))
	out := make([]T, 0, len(have)+len(page))
	for _, list := range [][]T{have, page} {
		for _, x := range list {
			k := id(x)
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, x)
		}
	}
	return out
}

// TrimCohorts drops the cohorts before the first with anyone in it (a
// range reaching back before the data), keeping empty ones after it.
// Breakdown groups are trimmed by the same prefix so every group stays
// aligned with overall Cohorts.
func TrimCohorts(r api.RetentionResponse) api.RetentionResponse {
	i := slices.IndexFunc(r.Cohorts, func(c api.RetentionCohort) bool { return c.Users > 0 })
	if i < 0 {
		i = len(r.Cohorts)
	}
	r.Cohorts = r.Cohorts[i:]
	if len(r.Breakdowns) > 0 {
		bds := make([]api.RetentionGroup, len(r.Breakdowns))
		for j, g := range r.Breakdowns {
			if i < len(g.Cohorts) {
				g.Cohorts = g.Cohorts[i:]
			} else {
				g.Cohorts = nil
			}
			bds[j] = g
		}
		r.Breakdowns = bds
	}
	return r
}

// RetentionCurveSummary holds a breakdown group's weighted-average retention
// curve across periods 0..P-1, for comparing platforms side by side.
type RetentionCurveSummary struct {
	Raw     string
	Label   string
	Users   int64
	Average []float64 // per period 0..P-1; NaN when no cohort reached it
}

// RetentionBreakdownCurves builds period axis labels ("第 0 天", "第 1 天", …),
// line chart series (one per breakdown group), and per-group weighted averages.
func RetentionBreakdownCurves(r api.RetentionResponse, tz *time.Location, unit string, labelFn func(string) string, colorFn func(string) ui.Color) (labels []string, series []widgets.Series, summaries []RetentionCurveSummary) {
	if len(r.Breakdowns) == 0 {
		return nil, nil, nil
	}
	periods := 0
	for _, g := range r.Breakdowns {
		for _, c := range g.Cohorts {
			periods = max(periods, len(c.Retained))
		}
	}
	if periods == 0 {
		return nil, nil, nil
	}
	labels = make([]string, periods)
	for k := range periods {
		labels[k] = fmt.Sprintf("第 %d %s", k, unit)
	}
	for _, g := range r.Breakdowns {
		d := widgets.FromRetention(api.RetentionResponse{Interval: r.Interval, Cohorts: g.Cohorts}, tz)
		avg := make([]float64, periods)
		for k := range periods {
			if k < len(d.Average) {
				avg[k] = d.Average[k]
			} else {
				avg[k] = math.NaN()
			}
		}
		var users int64
		for _, c := range g.Cohorts {
			users += c.Users
		}
		if users == 0 {
			continue
		}
		lbl := g.Breakdown
		if labelFn != nil {
			lbl = labelFn(g.Breakdown)
		}
		var col ui.Color
		if colorFn != nil {
			col = colorFn(g.Breakdown)
		}
		series = append(series, widgets.Series{Name: lbl, Values: avg, Color: col})
		summaries = append(summaries, RetentionCurveSummary{Raw: g.Breakdown, Label: lbl, Users: users, Average: avg})
	}
	return labels, series, summaries
}

// ShortTime writes ms in tz without the year, for tables: 11-27 14:03:05.
func ShortTime(ms int64, tz *time.Location) string {
	if tz == nil {
		tz = time.UTC
	}
	return time.UnixMilli(ms).In(tz).Format("01-02 15:04:05")
}
