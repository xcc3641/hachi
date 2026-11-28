package importer

import (
	"testing"
	"time"
)

func TestParseSince(t *testing.T) {
	jst := time.FixedZone("JST", 9*3600)
	utc := time.UTC
	for _, c := range []struct {
		name, in string
		now      time.Time
		loc      *time.Location
		want     time.Time
		bad      bool
	}{
		{"7 whole days + today", "7d", time.Date(2026, 11, 28, 9, 42, 0, 0, jst), jst, time.Date(2026, 11, 21, 0, 0, 0, 0, jst), false},
		{"now given in UTC, Tokyo already the next day", "7d", time.Date(2026, 11, 27, 20, 0, 0, 0, utc), jst, time.Date(2026, 11, 21, 0, 0, 0, 0, jst), false},
		{"across a month", "7d", time.Date(2026, 12, 3, 12, 0, 0, 0, jst), jst, time.Date(2026, 11, 26, 0, 0, 0, 0, jst), false},
		{"across a year", "7d", time.Date(2027, 1, 2, 0, 0, 0, 0, jst), jst, time.Date(2026, 12, 26, 0, 0, 0, 0, jst), false},
		{"0d = today's midnight", "0d", time.Date(2026, 11, 28, 23, 59, 0, 0, jst), jst, time.Date(2026, 11, 28, 0, 0, 0, 0, jst), false},
		{"spaces", " 2d ", time.Date(2026, 11, 28, 9, 0, 0, 0, jst), jst, time.Date(2026, 11, 26, 0, 0, 0, 0, jst), false},
		{"other zone", "1d", time.Date(2026, 11, 28, 1, 0, 0, 0, utc), utc, time.Date(2026, 11, 27, 0, 0, 0, 0, utc), false},
		{"no unit", "7", time.Now(), jst, time.Time{}, true},
		{"negative", "-1d", time.Now(), jst, time.Time{}, true},
		{"plus sign", "+7d", time.Now(), jst, time.Time{}, true},
		{"hours", "7h", time.Now(), jst, time.Time{}, true},
		{"empty", "", time.Now(), jst, time.Time{}, true},
		{"date", "2026-11-21", time.Now(), jst, time.Time{}, true},
	} {
		got, err := ParseSince(c.in, c.now, c.loc)
		if c.bad {
			if err == nil {
				t.Errorf("%s: %q accepted as %v", c.name, c.in, got)
			}
			continue
		}
		if err != nil || !got.Equal(c.want) {
			t.Errorf("%s: %q at %v = %v, %v; want %v", c.name, c.in, c.now, got, err, c.want)
		}
	}
	if d, err := SinceDay("7d", time.Date(2026, 11, 28, 9, 0, 0, 0, jst), Tokyo()); err != nil || d != "2026-11-21" {
		t.Fatalf("SinceDay = %q, %v", d, err)
	}
}
