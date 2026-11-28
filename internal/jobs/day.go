package jobs

import (
	"fmt"
	"time"
	_ "time/tzdata" // the export calendar must not depend on the image having zoneinfo
)

// Tokyo is the export calendar: one file per Asia/Tokyo day, the lake's
// time-zone contract (data-lake AGENTS.md §1).
var Tokyo = mustLoad("Asia/Tokyo")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// Day is a Tokyo calendar day.
type Day struct {
	Y int
	M time.Month
	D int
}

// DayOf is the Tokyo day t falls in.
func DayOf(t time.Time) Day {
	y, m, d := t.In(Tokyo).Date()
	return Day{y, m, d}
}

// ParseDay reads YYYY-MM-DD.
func ParseDay(s string) (Day, error) {
	t, err := time.ParseInLocation("2006-01-02", s, Tokyo)
	if err != nil {
		return Day{}, fmt.Errorf("bad day %q: want YYYY-MM-DD", s)
	}
	return DayOf(t), nil
}

// Start is 00:00 Tokyo of the day.
func (d Day) Start() time.Time { return time.Date(d.Y, d.M, d.D, 0, 0, 0, 0, Tokyo) }

// End is 00:00 Tokyo of the next day (exclusive bound).
func (d Day) End() time.Time { return d.Add(1).Start() }

// Add moves n days (n may be negative), normalising months and years.
func (d Day) Add(n int) Day { return DayOf(time.Date(d.Y, d.M, d.D+n, 12, 0, 0, 0, Tokyo)) }

func (d Day) String() string { return fmt.Sprintf("%04d-%02d-%02d", d.Y, d.M, d.D) }

// FileName is raw_YYYY-MM-DD.parquet, the lake's partition file name.
func (d Day) FileName() string { return "raw_" + d.String() + ".parquet" }

// Epoch is the Parquet DATE value: days since 1970-01-01.
func (d Day) Epoch() int32 {
	return int32(time.Date(d.Y, d.M, d.D, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

// RecentDays is the rewrite window: the n complete Tokyo days before now's
// day (oldest first), plus now's own, still-open day when today is true.
func RecentDays(now time.Time, n int, today bool) []Day {
	t := DayOf(now)
	var out []Day
	for i := n; i >= 1; i-- {
		out = append(out, t.Add(-i))
	}
	if today {
		out = append(out, t)
	}
	return out
}

// DaysEnding is the n days ending at last (oldest first): the backfill window
// of `hachi admin export events --day last --days n`.
func DaysEnding(last Day, n int) []Day {
	out := make([]Day, 0, n)
	for i := n - 1; i >= 0; i-- {
		out = append(out, last.Add(-i))
	}
	return out
}
