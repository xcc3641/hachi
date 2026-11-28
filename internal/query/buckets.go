package query

import (
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// Time buckets. Go and ClickHouse must cut the same buckets: Go generates the
// full list (so empty buckets become zeros), ClickHouse labels each row with
// the start of its bucket (bucketSQL). Both use the tz database; tests check
// they agree in UTC, Asia/Tokyo, America/New_York across DST and
// Asia/Kolkata (+5:30).

const (
	maxBuckets = 1000
	maxRange   = 400 * 24 * time.Hour
	// minFromMs keeps real bucket starts far from 0, which marks total rows
	// of GROUPING SETS (see trends.go).
	minFromMs = 946684800000 // 2000-01-01T00:00:00Z
)

// bucketStart is the start of the bucket containing t, in loc.
func bucketStart(t time.Time, iv api.Interval, loc *time.Location) time.Time {
	t = t.In(loc)
	switch iv {
	case api.IntervalHour:
		// Absolute hour of the local clock: works for +5:30 zones too.
		_, off := t.Zone()
		sec := t.Unix()
		local := sec + int64(off)
		return time.Unix(sec-mod(local, 3600), 0).In(loc)
	case api.IntervalDay:
		y, m, d := t.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, loc)
	case api.IntervalWeek:
		y, m, d := t.Date()
		back := (int(t.Weekday()) + 6) % 7 // Monday = 0
		return time.Date(y, m, d-back, 0, 0, 0, 0, loc)
	default: // month
		y, m, _ := t.Date()
		return time.Date(y, m, 1, 0, 0, 0, 0, loc)
	}
}

func nextBucket(t time.Time, iv api.Interval, loc *time.Location) time.Time {
	switch iv {
	case api.IntervalHour:
		return bucketStart(t.Add(time.Hour), iv, loc)
	case api.IntervalDay:
		y, m, d := t.Date()
		return time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	case api.IntervalWeek:
		y, m, d := t.Date()
		return time.Date(y, m, d+7, 0, 0, 0, 0, loc)
	default:
		y, m, _ := t.Date()
		return time.Date(y, m+1, 1, 0, 0, 0, 0, loc)
	}
}

// buckets lists the bucket starts (UTC ms) covering [fromMs, toMs). The first
// one may start before fromMs.
func buckets(fromMs, toMs int64, iv api.Interval, loc *time.Location) ([]int64, *api.Error) {
	var out []int64
	end := time.UnixMilli(toMs)
	for b := bucketStart(time.UnixMilli(fromMs), iv, loc); b.Before(end); b = nextBucket(b, iv, loc) {
		if len(out) == maxBuckets {
			return nil, api.Errorf(api.CodeInvalidRequest, "more than %d %s buckets; narrow the range or use a larger interval", maxBuckets, iv)
		}
		out = append(out, b.UnixMilli())
	}
	return out, nil
}

func mod(a, b int64) int64 {
	r := a % b
	if r < 0 {
		r += b
	}
	return r
}

// bucketSQL is the bucket start (UTC ms, Int64) of a time column, cut in the
// request tz ({tz:String} must be bound).
func bucketSQL(col string, iv api.Interval) string {
	const tz = "{tz:String}"
	var start string
	switch iv {
	case api.IntervalHour:
		start = "toStartOfHour(" + col + ", " + tz + ")"
	case api.IntervalDay:
		start = "toDateTime(toDate(" + col + ", " + tz + "), " + tz + ")"
	case api.IntervalWeek:
		start = "toDateTime(toStartOfWeek(" + col + ", 1, " + tz + "), " + tz + ")"
	default:
		start = "toDateTime(toStartOfMonth(" + col + ", " + tz + "), " + tz + ")"
	}
	return "toInt64(toUnixTimestamp(" + start + ")) * 1000"
}

// loadTZ resolves the request tz (default Asia/Tokyo).
func loadTZ(name string) (string, *time.Location, *api.Error) {
	if name == "" {
		name = api.DefaultTZ
	}
	if len(name) > 64 || !validName(name) {
		return "", nil, api.Errorf(api.CodeInvalidRequest, "unknown tz %q", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		return "", nil, api.Errorf(api.CodeInvalidRequest, "unknown tz %q", name)
	}
	return name, loc, nil
}

// wholeHourTZ reports whether loc's UTC offset is a whole number of hours
// everywhere in [fromMs, toMs) — then UTC hour buckets regroup exactly into
// local days, which the daily_users fast path needs. Checked at both ends
// and at every zone transition in between (sampled hourly).
func wholeHourTZ(loc *time.Location, fromMs, toMs int64) bool {
	for t := time.UnixMilli(fromMs); t.UnixMilli() < toMs; t = t.Add(time.Hour) {
		if _, off := t.In(loc).Zone(); off%3600 != 0 {
			return false
		}
		_, end := t.In(loc).ZoneBounds()
		if !end.IsZero() && end.UnixMilli() > t.UnixMilli()+int64(time.Hour/time.Millisecond) {
			// Skip ahead to just before the next transition.
			t = end.Add(-time.Hour)
		}
	}
	_, off := time.UnixMilli(toMs).In(loc).Zone()
	return off%3600 == 0
}
