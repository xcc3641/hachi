package jobs

import (
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestDailyAtNextTokyo(t *testing.T) {
	s := DailyAt(0, 20, Tokyo)
	cases := []struct{ now, want string }{
		{"2026-11-27T00:10:00+09:00", "2026-11-27T00:20:00+09:00"}, // before today's trigger
		{"2026-11-27T00:20:00+09:00", "2026-11-28T00:20:00+09:00"}, // exactly at it: strictly after
		{"2026-11-27T13:00:00+09:00", "2026-11-28T00:20:00+09:00"},
		{"2026-11-27T15:10:00Z", "2026-11-28T00:20:00+09:00"},      // UTC date 27 = JST 28 00:10
		{"2026-12-31T23:59:00+09:00", "2027-01-01T00:20:00+09:00"}, // across the year
		{"2027-02-28T01:00:00+09:00", "2027-03-01T00:20:00+09:00"}, // across the month
	}
	for _, c := range cases {
		got := s.Next(at(t, c.now))
		if !got.Equal(at(t, c.want)) {
			t.Errorf("Next(%s) = %s, want %s", c.now, got, c.want)
		}
	}
	if s.String() != "daily 00:20 Asia/Tokyo" {
		t.Errorf("String() = %q", s.String())
	}
}

func TestDailyAtMissed(t *testing.T) {
	s := DailyAt(0, 20, Tokyo)
	cases := []struct {
		lastOK, now string
		want        bool
	}{
		{"", "2026-11-27T10:00:00+09:00", true},                                          // never ran
		{"2026-11-27T00:21:00+09:00", "2026-11-27T10:00:00+09:00", false},                // ran today after the trigger
		{"2026-11-26T00:21:00+09:00", "2026-11-27T10:00:00+09:00", true},                 // last ran yesterday
		{"2026-11-26T00:21:00+09:00", "2026-11-27T00:10:00+09:00", false},                // today's trigger not reached yet
		{"2026-11-25T23:00:00+09:00", "2026-11-27T00:10:00+09:00", true},                 // missed yesterday's too
		{"2026-11-27T00:20:00+09:00", "2026-11-27T00:20:00+09:00", false},                // ran at the trigger instant
		{"2026-11-26T15:30:00Z", "2026-11-27T01:00:00+09:00", false},                     // 00:30 JST on the 27th, in UTC terms
		{"2026-11-26T15:10:00Z" /* 00:10 JST 27th */, "2026-11-27T01:00:00+09:00", true}, // before the 27th's trigger
	}
	for _, c := range cases {
		var last time.Time
		if c.lastOK != "" {
			last = at(t, c.lastOK)
		}
		if got := s.Missed(last, at(t, c.now)); got != c.want {
			t.Errorf("Missed(%q, %s) = %v, want %v", c.lastOK, c.now, got, c.want)
		}
	}
}

// Across DST transitions a daily schedule fires exactly once per local day,
// including the day whose wall-clock time is skipped or repeated.
func TestDailyAtDST(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	for _, c := range []struct {
		name      string
		hour, min int
		from      string
	}{
		{"spring gap 02:30", 2, 30, "2026-03-05T00:00:00-05:00"},   // 2026-03-08 02:30 does not exist
		{"fall overlap 01:30", 1, 30, "2026-10-29T00:00:00-04:00"}, // 2026-11-01 01:30 happens twice
		{"plain 09:00", 9, 0, "2026-03-05T00:00:00-05:00"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := DailyAt(c.hour, c.min, ny)
			perDay := map[string]int{}
			cur := at(t, c.from)
			for i := 0; i < 8; i++ {
				next := s.Next(cur)
				if !next.After(cur) {
					t.Fatalf("Next(%s) = %s not after", cur, next)
				}
				if gap := next.Sub(cur); i > 0 && (gap < 22*time.Hour || gap > 26*time.Hour) {
					t.Errorf("gap %s between %s and %s", gap, cur, next)
				}
				perDay[next.In(ny).Format("2006-01-02")]++
				cur = next
			}
			if len(perDay) != 8 {
				t.Errorf("8 runs over %d local days: %v", len(perDay), perDay)
			}
			for d, n := range perDay {
				if n != 1 {
					t.Errorf("%s: %d runs", d, n)
				}
			}
		})
	}
	// Missed across the spring gap: last success the day before → missed.
	s := DailyAt(2, 30, ny)
	if !s.Missed(at(t, "2026-03-07T02:31:00-05:00"), at(t, "2026-03-08T12:00:00-04:00")) {
		t.Error("gap day: run missed but not reported")
	}
	if s.Missed(at(t, "2026-03-08T04:00:00-04:00"), at(t, "2026-03-08T12:00:00-04:00")) {
		t.Error("gap day: ran after the trigger but reported missed")
	}
}

func TestEvery(t *testing.T) {
	s := Every(time.Hour)
	now := at(t, "2026-11-27T10:00:00Z")
	if got := s.Next(now); !got.Equal(now.Add(time.Hour)) {
		t.Errorf("Next = %s", got)
	}
	if !s.Missed(time.Time{}, now) || !s.Missed(now.Add(-time.Hour), now) || s.Missed(now.Add(-59*time.Minute), now) {
		t.Error("Every.Missed wrong")
	}
	if s.String() != "every 1h0m0s" {
		t.Errorf("String() = %q", s.String())
	}
}

func at(t testing.TB, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
