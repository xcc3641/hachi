package jobs

import (
	"reflect"
	"testing"
	"time"
)

func TestDayOfBoundaries(t *testing.T) {
	cases := []struct{ ts, want string }{
		{"2026-11-27T23:59:59.999+09:00", "2026-11-27"},
		{"2026-11-28T00:00:00.000+09:00", "2026-11-28"},
		{"2026-11-27T14:59:59.999Z", "2026-11-27"}, // = 23:59:59.999 JST
		{"2026-11-27T15:00:00Z", "2026-11-28"},     // UTC still the 27th, JST already the 28th
		{"2026-11-27T00:30:00Z", "2026-11-27"},
		{"2026-12-31T15:00:00Z", "2027-01-01"},
	}
	for _, c := range cases {
		if got := DayOf(at(t, c.ts)).String(); got != c.want {
			t.Errorf("DayOf(%s) = %s, want %s", c.ts, got, c.want)
		}
	}
}

func TestDayBounds(t *testing.T) {
	d, err := ParseDay("2026-11-27")
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Start().UTC().Format(time.RFC3339); got != "2026-11-26T15:00:00Z" {
		t.Errorf("Start = %s", got)
	}
	if got := d.End().UTC().Format(time.RFC3339); got != "2026-11-27T15:00:00Z" {
		t.Errorf("End = %s", got)
	}
	// [Start, End): 23:59:59.999 in, 00:00 next day out.
	last := at(t, "2026-11-27T23:59:59.999+09:00")
	if last.Before(d.Start()) || !last.Before(d.End()) {
		t.Error("23:59:59.999 not in the day")
	}
	if next := at(t, "2026-11-28T00:00:00+09:00"); next.Before(d.End()) {
		t.Error("00:00 of the next day inside the day")
	}
	if d.FileName() != "raw_2026-11-27.parquet" {
		t.Errorf("FileName = %s", d.FileName())
	}
	if d.Epoch() != int32(time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC).Unix()/86400) || (Day{1970, 1, 2}).Epoch() != 1 {
		t.Errorf("Epoch = %d", d.Epoch())
	}
	if _, err := ParseDay("2026-13-01"); err == nil {
		t.Error("ParseDay accepted month 13")
	}
}

func days(ds []Day) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.String()
	}
	return out
}

func TestRecentDays(t *testing.T) {
	cases := []struct {
		now   string
		n     int
		today bool
		want  []string
	}{
		{"2026-11-27T10:00:00+09:00", 3, false, []string{"2026-11-24", "2026-11-25", "2026-11-26"}},
		{"2026-11-27T10:00:00+09:00", 3, true, []string{"2026-11-24", "2026-11-25", "2026-11-26", "2026-11-27"}},
		{"2026-12-02T00:20:00+09:00", 3, false, []string{"2026-11-29", "2026-11-30", "2026-12-01"}}, // across a month
		{"2027-01-02T00:20:00+09:00", 3, false, []string{"2026-12-30", "2026-12-31", "2027-01-01"}}, // across a year
		{"2028-03-01T00:20:00+09:00", 2, false, []string{"2028-02-28", "2028-02-29"}},               // leap day
		{"2026-11-27T15:30:00Z", 1, false, []string{"2026-11-27"}},                                  // UTC 27th, JST 28th
	}
	for _, c := range cases {
		got := days(RecentDays(at(t, c.now), c.n, c.today))
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("RecentDays(%s, %d, %v) = %v, want %v", c.now, c.n, c.today, got, c.want)
		}
	}
	got := days(DaysEnding(Day{2027, 1, 1}, 3))
	if want := []string{"2026-12-30", "2026-12-31", "2027-01-01"}; !reflect.DeepEqual(got, want) {
		t.Errorf("DaysEnding = %v", got)
	}
}

func TestShards(t *testing.T) {
	if shardCount(0, 1000) != 1 || shardCount(1000, 1000) != 1 || shardCount(1001, 1000) != 2 || shardCount(1<<40, 1000) != 96 {
		t.Error("shardCount")
	}
	d := Day{2026, 11, 27}
	from, to := d.Start().UnixMilli(), d.End().UnixMilli()
	for _, n := range []int{1, 5, 7, 24, 96} {
		step := shardLen(from, to, n)
		if step%1000 != 0 {
			t.Errorf("%d shards: step %d not whole seconds", n, step)
		}
		k := 0
		for lo := from; lo < to; lo += step {
			k++
		}
		if k > n {
			t.Errorf("%d shards: %d slices", n, k)
		}
	}
}
