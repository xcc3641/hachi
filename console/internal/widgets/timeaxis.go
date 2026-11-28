package widgets

import (
	"fmt"
	"slices"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// XTick is a labeled tick on a time axis: the bucket it sits on.
type XTick struct {
	Index int
	Label string
}

// tickLevel is one way of picking round buckets: keep says whether the
// bucket at local time t is one, label writes it (prev is the tick before,
// zero for the first).
type tickLevel struct {
	keep  func(t time.Time) bool
	label func(t, prev time.Time) string
}

// TimeTicks picks the buckets to label on a time axis and writes their
// labels in loc: the finest round level whose labels have room when
// buckets are slot DIPs apart — every hour, 3 hours, midnight, Monday,
// the 1st, January — so labels never overlap.
//
// Labels say what changed: "14:00", a new day "11/28", a new month
// "12月", a new year "2027年" (or "2027/1/4" for a day). Buckets are
// placed by index, not time, so 23- and 25-hour days (DST) and months of
// any length take one slot each.
func TimeTicks(ms []int64, iv api.Interval, loc *time.Location, slot float32) []XTick {
	n := len(ms)
	if n == 0 {
		return nil
	}
	if loc == nil {
		loc = time.UTC
	}
	ts := make([]time.Time, n)
	for i, m := range ms {
		ts[i] = time.UnixMilli(m).In(loc)
	}
	levels := levelsFor(iv)
	var last []XTick
	for _, lv := range levels {
		ticks := pick(ts, lv)
		if len(ticks) == 0 {
			continue
		}
		last = ticks
		if fits(ticks, slot) {
			return ticks
		}
	}
	if last == nil {
		return []XTick{{0, bucketShort(ts[0], iv)}}
	}
	// Even the coarsest level is too dense: keep every k-th of it.
	labels := make([]string, len(last))
	for i, t := range last {
		labels[i] = t.Label
	}
	minDiff := n
	for i := 1; i < len(last); i++ {
		minDiff = min(minDiff, last[i].Index-last[i-1].Index)
	}
	k := thinEvery(labels, slot*float32(minDiff), tickFont)
	var out []XTick
	for i := 0; i < len(last); i += k {
		out = append(out, last[i])
	}
	return out
}

// tickFont is the size of tick labels.
const tickFont = 11

func pick(ts []time.Time, lv tickLevel) []XTick {
	var out []XTick
	var prev time.Time
	for i, t := range ts {
		if !lv.keep(t) {
			continue
		}
		out = append(out, XTick{i, lv.label(t, prev)})
		prev = t
	}
	return out
}

func fits(ticks []XTick, slot float32) bool {
	for i := 1; i < len(ticks); i++ {
		a, b := ticks[i-1], ticks[i]
		room := float32(b.Index-a.Index) * slot
		need := (labelWidth(a.Label, tickFont)+labelWidth(b.Label, tickFont))/2 + tickGap
		if room < need {
			return false
		}
	}
	return true
}

func levelsFor(iv api.Interval) []tickLevel {
	switch iv {
	case api.IntervalHour:
		var out []tickLevel
		for _, k := range []int{1, 2, 3, 6, 12} {
			out = append(out, tickLevel{
				keep:  func(t time.Time) bool { return t.Minute() == 0 && t.Hour()%k == 0 },
				label: hourLabel,
			})
		}
		midnight := func(t time.Time) bool { return t.Hour() == 0 && t.Minute() == 0 }
		for _, lv := range dayLevels() {
			out = append(out, tickLevel{
				keep:  func(t time.Time) bool { return midnight(t) && lv.keep(t) },
				label: lv.label,
			})
		}
		return out
	case api.IntervalWeek:
		return []tickLevel{
			{func(time.Time) bool { return true }, dayLabel},
			{func(t time.Time) bool { _, w := t.ISOWeek(); return w%2 == 1 }, dayLabel},
			{func(t time.Time) bool { return t.Day() <= 7 }, monthLabel},
			{func(t time.Time) bool { return t.Day() <= 7 && t.Month()%3 == 1 }, monthLabel},
			{func(t time.Time) bool { return t.Day() <= 7 && t.Month()%6 == 1 }, monthLabel},
			{func(t time.Time) bool { return t.Day() <= 7 && t.Month() == 1 }, yearLabel},
		}
	case api.IntervalMonth:
		return []tickLevel{
			{func(time.Time) bool { return true }, monthLabel},
			{func(t time.Time) bool { return t.Month()%2 == 1 }, monthLabel},
			{func(t time.Time) bool { return t.Month()%3 == 1 }, monthLabel},
			{func(t time.Time) bool { return t.Month()%6 == 1 }, monthLabel},
			{func(t time.Time) bool { return t.Month() == 1 }, yearLabel},
		}
	default: // day
		return dayLevels()
	}
}

func dayLevels() []tickLevel {
	return []tickLevel{
		{func(time.Time) bool { return true }, dayLabel},
		{func(t time.Time) bool { return civilDay(t)%2 == 0 }, dayLabel},
		{func(t time.Time) bool { return t.Weekday() == time.Monday }, dayLabel},
		{func(t time.Time) bool { _, w := t.ISOWeek(); return t.Weekday() == time.Monday && w%2 == 1 }, dayLabel},
		{func(t time.Time) bool { return t.Day() == 1 }, monthLabel},
		{func(t time.Time) bool { return t.Day() == 1 && t.Month()%3 == 1 }, monthLabel},
		{func(t time.Time) bool { return t.Day() == 1 && t.Month()%6 == 1 }, monthLabel},
		{func(t time.Time) bool { return t.Day() == 1 && t.Month() == 1 }, yearLabel},
	}
}

// civilDay numbers local dates, so "every other day" stays put when the
// range moves.
func civilDay(t time.Time) int64 {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

func hourLabel(t, prev time.Time) string {
	if t.Hour() == 0 && t.Minute() == 0 {
		return dayLabel(t, prev)
	}
	return t.Format("15:04")
}

func dayLabel(t, prev time.Time) string {
	if !prev.IsZero() && prev.Year() != t.Year() {
		return fmt.Sprintf("%d/%d/%d", t.Year(), t.Month(), t.Day())
	}
	return fmt.Sprintf("%d/%d", t.Month(), t.Day())
}

func monthLabel(t, prev time.Time) string {
	if t.Month() == 1 {
		return yearLabel(t, prev)
	}
	return fmt.Sprintf("%d月", t.Month())
}

func yearLabel(t, _ time.Time) string { return fmt.Sprintf("%d年", t.Year()) }

// bucketShort is a bucket's label on its own.
func bucketShort(t time.Time, iv api.Interval) string {
	switch iv {
	case api.IntervalHour:
		return t.Format("15:04")
	case api.IntervalMonth:
		return fmt.Sprintf("%d月", t.Month())
	default:
		return fmt.Sprintf("%d/%d", t.Month(), t.Day())
	}
}

var weekdays = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

// BucketTitle names a bucket in full, for tooltips: "2026/11/27 14:00",
// "2026/11/27 周五", "2026/11/23 – 11/29", "2026年11月".
func BucketTitle(ms int64, iv api.Interval, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	t := time.UnixMilli(ms).In(loc)
	switch iv {
	case api.IntervalHour:
		return t.Format("2006/1/2 15:04")
	case api.IntervalWeek:
		e := t.AddDate(0, 0, 6)
		return fmt.Sprintf("%d/%d/%d – %d/%d", t.Year(), t.Month(), t.Day(), e.Month(), e.Day())
	case api.IntervalMonth:
		return fmt.Sprintf("%d年%d月", t.Year(), t.Month())
	default:
		return fmt.Sprintf("%d/%d/%d %s", t.Year(), t.Month(), t.Day(), weekdays[t.Weekday()])
	}
}

// NextBucket is the start of the bucket after the one starting at t, in
// loc: an hour later, the next local midnight, Monday or 1st.
func NextBucket(t time.Time, iv api.Interval, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	t = t.In(loc)
	y, m, d := t.Date()
	switch iv {
	case api.IntervalHour:
		return t.Add(time.Hour)
	case api.IntervalWeek:
		return time.Date(y, m, d+7, 0, 0, 0, 0, loc)
	case api.IntervalMonth:
		return time.Date(y, m+1, 1, 0, 0, 0, 0, loc)
	default:
		return time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	}
}

// FillBuckets returns every bucket from the first of ms to the last, so
// that a response missing some has them back; buckets of ms off that
// grid are kept, in order. At most maxBuckets.
func FillBuckets(ms []int64, iv api.Interval, loc *time.Location) []int64 {
	if len(ms) < 2 {
		return append([]int64(nil), ms...)
	}
	first, last := ms[0], ms[0]
	for _, m := range ms {
		first, last = min(first, m), max(last, m)
	}
	set := make(map[int64]bool, len(ms))
	for _, m := range ms {
		set[m] = true
	}
	out := make([]int64, 0, len(ms))
	for t := time.UnixMilli(first); t.UnixMilli() <= last && len(out) < maxBuckets; t = NextBucket(t, iv, loc) {
		out = append(out, t.UnixMilli())
		delete(set, t.UnixMilli())
	}
	if len(set) > 0 { // off-grid buckets: merge them in
		for m := range set {
			out = append(out, m)
		}
		slices.Sort(out)
	}
	return out
}

// maxBuckets is the server's limit (wire.md 5.1).
const maxBuckets = 1000
