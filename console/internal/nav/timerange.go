package nav

import (
	"fmt"
	"time"
)

// Preset is a choice of the top bar's time range.
type Preset string

const (
	Last24h Preset = "24h"
	Last7d  Preset = "7d"
	Last30d Preset = "30d"
	Last90d Preset = "90d"
	Custom  Preset = "custom"
)

// Presets in the picker's order.
var Presets = []Preset{Last24h, Last7d, Last30d, Last90d, Custom}

// Label is the picker's text.
func (p Preset) Label() string {
	switch p {
	case Last24h:
		return "24 小时"
	case Last7d:
		return "7 天"
	case Last30d:
		return "30 天"
	case Last90d:
		return "90 天"
	case Custom:
		return "自定义"
	}
	return string(p)
}

func (p Preset) span() time.Duration {
	switch p {
	case Last24h:
		return 24 * time.Hour
	case Last7d:
		return 7 * 24 * time.Hour
	case Last30d:
		return 30 * 24 * time.Hour
	case Last90d:
		return 90 * 24 * time.Hour
	}
	return 0
}

// TimeRange is the global time range every page reads. For Custom,
// From and To are days: From's start to the end of To, in the query tz.
type TimeRange struct {
	Preset   Preset
	From, To time.Time
}

// DefaultRange is 7 days.
var DefaultRange = TimeRange{Preset: Last7d}

// Bounds is the range as [from, to) at now, in loc. A preset ends now;
// a custom range covers whole days of loc, From before To.
func (r TimeRange) Bounds(now time.Time, loc *time.Location) (from, to time.Time) {
	if loc == nil {
		loc = time.UTC
	}
	if r.Preset != Custom {
		p := r.Preset
		if p.span() == 0 {
			p = DefaultRange.Preset
		}
		return now.Add(-p.span()), now
	}
	a, b := r.From, r.To
	if a.IsZero() {
		a = now
	}
	if b.IsZero() {
		b = now
	}
	if b.Before(a) {
		a, b = b, a
	}
	ay, am, ad := a.In(loc).Date()
	by, bm, bd := b.In(loc).Date()
	return time.Date(ay, am, ad, 0, 0, 0, 0, loc), time.Date(by, bm, bd+1, 0, 0, 0, 0, loc)
}

// Ms is Bounds in Unix milliseconds, as the API takes them (D7).
func (r TimeRange) Ms(now time.Time, loc *time.Location) (fromMs, toMs int64) {
	f, t := r.Bounds(now, loc)
	return f.UnixMilli(), t.UnixMilli()
}

// Key is a string that changes when the range does, for loaders.
func (r TimeRange) Key() string {
	if r.Preset != Custom {
		return string(r.Preset)
	}
	return fmt.Sprintf("custom:%s..%s", r.From.Format("2006-01-02"), r.To.Format("2006-01-02"))
}

// Label is the range for a title: "近 7 天", "11-01 – 11-27".
func (r TimeRange) Label(now time.Time, loc *time.Location) string {
	if r.Preset != Custom {
		return "近 " + r.Preset.Label()
	}
	f, t := r.Bounds(now, loc)
	return f.Format("2006-01-02") + " – " + t.Add(-time.Nanosecond).Format("2006-01-02")
}
