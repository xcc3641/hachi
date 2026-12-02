package widgets

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestNiceTicks(t *testing.T) {
	cases := []struct {
		hi      float64
		integer bool
		want    []float64
	}{
		{7, true, []float64{0, 2, 4, 6, 8}},
		{1234, true, []float64{0, 200, 400, 600, 800, 1000, 1200, 1400}},
		{0.004, false, []float64{0, 0.001, 0.002, 0.003, 0.004}},
		{0, true, []float64{0, 1}},                      // all 0
		{0, false, []float64{0, 0.2, 0.4, 0.6, 0.8, 1}}, // all 0, ratios
		{5, true, []float64{0, 1, 2, 3, 4, 5}},          // a single value
		{3, true, []float64{0, 1, 2, 3}},                // small counts stay whole
		{0.3, true, []float64{0, 1}},                    // counts never step below 1
		{-3, true, []float64{0, 1}},                     // negatives are not drawn below 0
		{85000, true, []float64{0, 20000, 40000, 60000, 80000, 100000}},
		{math.NaN(), true, []float64{0, 1}},
		{0.3, false, []float64{0, 0.1, 0.2, 0.3}}, // no 0.30000000000000004
	}
	for _, c := range cases {
		y := NiceTicks(c.hi, 4, c.integer)
		if !slices.Equal(y.Ticks, c.want) {
			t.Errorf("NiceTicks(%v, int=%v) = %v, want %v", c.hi, c.integer, y.Ticks, c.want)
		}
		if y.Top != c.want[len(c.want)-1] {
			t.Errorf("NiceTicks(%v): top %v", c.hi, y.Top)
		}
	}
	y := NiceTicks(8, 4, true)
	if y.At(-5) != 0 || y.At(4) != 0.5 || !math.IsNaN(float64(y.At(math.NaN()))) {
		t.Errorf("At: %v %v", y.At(-5), y.At(4))
	}
}

func TestFormats(t *testing.T) {
	cases := []struct{ got, want string }{
		{FormatCount(0), "0"},
		{FormatCount(999), "999"},
		{FormatCount(1234), "1.2k"},
		{FormatCount(12345), "12.3k"},
		{FormatCount(123456), "123k"},
		{FormatCount(999950), "1M"},
		{FormatCount(3.4e6), "3.4M"},
		{FormatCount(1.2e9), "1.2B"},
		{FormatCount(-1500), "-1.5k"},
		{FormatCount(2.5), "2.5"},
		{FormatInt(0), "0"},
		{FormatInt(12345), "12,345"},
		{FormatInt(-1234567), "-1,234,567"},
		{FormatInt(999.6), "1,000"},
		{FormatPercent(0.992, 1), "99.2%"},
		{FormatPercent(1, 0), "100%"},
		{FormatPercent(math.NaN(), 1), "—"},
		{FormatDecimal(1.234), "1.23"},
		{FormatDecimal(3), "3"},
		{FormatDecimal(1234.5), "1,235"},
		{Count.Axis(1250, 250), "1.25k"},
		{Count.Axis(1500, 500), "1.5k"},
		{Count.Axis(2e6, 1e6), "2M"},
		{Count.Axis(0, 500), "0"},
		{Count.Axis(600, 200), "600"},
		{Percent.Axis(0.004, 0.001), "0.4%"},
		{Percent.Axis(0.25, 0.25), "25%"},
		{Percent.Axis(0, 0.001), "0"},
		{Decimal.Axis(1.5, 0.5), "1.5"},
		{Count.Full(12345), "12,345"},
		{Percent.Full(0.0025), "0.25%"},
		{Percent.Full(0.98881), "98.9%"},
		{Count.Full(math.NaN()), "—"},
		{RetentionPercent(0.423), "42%"},
		{RetentionPercent(0.045), "4.5%"},
		{RetentionPercent(0), "0%"},
		{StatValue(1.284e6, Count), "1.28M"},
		{StatValue(5210, Count), "5,210"},
		{FormatDuration(41 * time.Second), "41 秒"},
		{FormatDuration(312 * time.Second), "5.2 分钟"},
		{FormatDuration(72 * time.Hour), "3 天"},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("case %d: %q, want %q", i, c.got, c.want)
		}
	}
}

func TestDelta(t *testing.T) {
	if d, ok := Delta(110, 100); !ok || math.Abs(d-0.1) > 1e-9 {
		t.Errorf("Delta(110,100) = %v %v", d, ok)
	}
	for _, prev := range []float64{0, -1, math.NaN()} {
		if _, ok := Delta(5, prev); ok {
			t.Errorf("Delta from %v has a change", prev)
		}
	}
	if s, sg := DeltaText(7, 3, Count); s != "▲ 133.3%" || sg != 1 {
		t.Errorf("DeltaText up: %q %d", s, sg)
	}
	if s, sg := DeltaText(0.9921, 0.9887, Percent); s != "▲ 0.3 个百分点" || sg != 1 {
		t.Errorf("DeltaText points: %q %d", s, sg)
	}
	if s, sg := DeltaText(100, 100, Count); s != "— 0.0%" || sg != 0 {
		t.Errorf("DeltaText flat: %q %d", s, sg)
	}
}

func TestHitIndex(t *testing.T) {
	for _, c := range []struct {
		fx      float32
		n, want int
	}{
		{0, 30, 0}, {1, 30, 29}, {0.5, 3, 1}, {0.24, 3, 0}, {0.26, 3, 1},
		{-0.2, 5, 0}, {1.3, 5, 4}, {0.7, 1, 0}, {0.5, 0, -1},
	} {
		if got := HitIndex(c.fx, c.n); got != c.want {
			t.Errorf("HitIndex(%v, %d) = %d, want %d", c.fx, c.n, got, c.want)
		}
	}
	// Every point's own position hits it.
	for n := 1; n < 400; n += 37 {
		for i := range n {
			if got := HitIndex(PointX(i, n), n); got != i {
				t.Fatalf("n=%d: PointX(%d) hits %d", n, i, got)
			}
		}
	}
}

func TestBands(t *testing.T) {
	b := Bands{N: 4, Inner: 0.2, Outer: 0.1}
	if got := b.Lo(0) + 4*b.Width() + 3*(b.Lo(1)-b.Lo(0)-b.Width()) + b.Lo(0); math.Abs(float64(got)-1) > 1e-5 {
		t.Errorf("bands and padding sum to %v", got)
	}
	for i := range 4 {
		if got := b.Index(b.Mid(i)); got != i {
			t.Errorf("Index(Mid(%d)) = %d", i, got)
		}
	}
	if b.Index(0) != 0 || b.Index(1) != 3 || (Bands{}).Index(0.5) != -1 {
		t.Error("Index at the ends")
	}
	// Few bars: none wider than 44 DIPs per bar.
	for _, c := range []struct {
		n, groups int
		w         float32
	}{{3, 1, 900}, {3, 2, 900}, {1, 1, 600}, {30, 1, 900}} {
		bb := BandsFor(c.n, c.w, c.groups)
		if got := bb.Width() * c.w; got > 44*float32(c.groups)+0.01 {
			t.Errorf("BandsFor(%d, %v, %d): bar %v DIPs", c.n, c.w, c.groups, got)
		}
	}
	if BandsFor(365, 900, 1).Inner >= BandsFor(10, 900, 1).Inner {
		t.Error("many bars should have thinner gaps")
	}
}

func TestTipPos(t *testing.T) {
	const w, h, tw, th = 800, 240, 180, 100
	for _, c := range []struct{ px, py float32 }{{10, 10}, {790, 230}, {400, 120}, {700, 0}, {0, 240}} {
		x, y := TipPos(c.px, c.py, w, h, tw, th)
		if x < 0 || x+tw > w || y < 0 || y+th > h {
			t.Errorf("pointer (%v,%v): tooltip at (%v,%v) leaves the plot", c.px, c.py, x, y)
		}
		if x <= c.px && x+tw >= c.px {
			t.Errorf("pointer (%v,%v): tooltip covers the pointer's x", c.px, c.py)
		}
	}
	if x, _ := TipPos(100, 100, w, h, tw, th); x != 112 {
		t.Errorf("room on the right: x %v", x)
	}
	if x, _ := TipPos(750, 100, w, h, tw, th); x != 750-12-tw {
		t.Errorf("no room on the right: x %v", x)
	}
	// Taller than the plot: pinned to the top.
	if _, y := TipPos(100, 100, w, 80, tw, th); y != 0 {
		t.Errorf("tall tooltip y %v", y)
	}
}

func dayMs(loc *time.Location, y int, m time.Month, d, n int) []int64 {
	out := make([]int64, n)
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	for i := range out {
		out[i] = t.UnixMilli()
		t = NextBucket(t, api.IntervalDay, loc)
	}
	return out
}

func labels(ts []XTick) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Label
	}
	return out
}

func noOverlap(t *testing.T, name string, ts []XTick, slot float32) {
	t.Helper()
	for i := 1; i < len(ts); i++ {
		room := float32(ts[i].Index-ts[i-1].Index) * slot
		need := (labelWidth(ts[i].Label, tickFont) + labelWidth(ts[i-1].Label, tickFont)) / 2
		if room < need {
			t.Errorf("%s: %q and %q overlap (%v < %v)", name, ts[i-1].Label, ts[i].Label, room, need)
		}
	}
}

func TestTimeTicks(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	ny, _ := time.LoadLocation("America/New_York")

	// 7 days with room: every day.
	ms := dayMs(tokyo, 2026, 11, 21, 7)
	got := labels(TimeTicks(ms, api.IntervalDay, tokyo, 120))
	if want := []string{"11/21", "11/22", "11/23", "11/24", "11/25", "11/26", "11/27"}; !slices.Equal(got, want) {
		t.Errorf("7 days: %v", got)
	}
	// The same instants in UTC are the day before, 15:00.
	if got := TimeTicks(ms, api.IntervalHour, time.UTC, 120)[0].Label; got != "15:00" {
		t.Errorf("Tokyo midnight in UTC: %q", got)
	}

	// 30 days in 900 DIPs: thinned, never overlapping, on even civil days.
	ms = dayMs(tokyo, 2026, 10, 29, 30)
	ts := TimeTicks(ms, api.IntervalDay, tokyo, 900.0/29)
	noOverlap(t, "30 days", ts, 900.0/29)
	if len(ts) < 7 || len(ts) > 16 {
		t.Errorf("30 days: %d ticks %v", len(ts), labels(ts))
	}

	// A year across New Year: month starts, January as the year.
	ms = dayMs(tokyo, 2025, 11, 28, 365)
	ts = TimeTicks(ms, api.IntervalDay, tokyo, 900.0/364)
	noOverlap(t, "365 days", ts, 900.0/364)
	got = labels(ts)
	if !slices.Contains(got, "2026年") || !slices.Contains(got, "12月") || slices.Contains(got, "1月") {
		t.Errorf("365 days: %v", got)
	}

	// Days crossing a year at day level write the year.
	ms = dayMs(tokyo, 2026, 12, 29, 6)
	got = labels(TimeTicks(ms, api.IntervalDay, tokyo, 120))
	if want := []string{"12/29", "12/30", "12/31", "2027/1/1", "1/2", "1/3"}; !slices.Equal(got, want) {
		t.Errorf("across New Year: %v", got)
	}

	// Hours: 48 in 900 DIPs is every 3 hours, midnight as the date.
	start := time.Date(2026, 11, 26, 0, 0, 0, 0, tokyo)
	var hs []int64
	for i := range 48 {
		hs = append(hs, start.Add(time.Duration(i)*time.Hour).UnixMilli())
	}
	got = labels(TimeTicks(hs, api.IntervalHour, tokyo, 900.0/47))
	if got[0] != "11/26" || got[1] != "03:00" || !slices.Contains(got, "11/27") {
		t.Errorf("48 hours: %v", got)
	}

	// DST in New York (Nov 1, 2026: 01:00 twice): 25 hourly buckets that
	// day, one slot each, and 01:00 is labeled both times at every hour.
	start = time.Date(2026, 11, 1, 0, 0, 0, 0, ny)
	hs = hs[:0]
	for i := range 25 {
		hs = append(hs, start.Add(time.Duration(i)*time.Hour).UnixMilli())
	}
	got = labels(TimeTicks(hs, api.IntervalHour, ny, 60))
	if len(got) != 25 || got[1] != "01:00" || got[2] != "01:00" || got[24] != "23:00" {
		t.Errorf("DST fall back: %v", got)
	}
	// Days across DST stay one per bucket.
	ms = dayMs(ny, 2026, 10, 30, 5)
	if d := time.UnixMilli(ms[3]).Sub(time.UnixMilli(ms[2])); d != 25*time.Hour {
		t.Errorf("Nov 1 in New York is %v long", d)
	}
	got = labels(TimeTicks(ms, api.IntervalDay, ny, 120))
	if want := []string{"10/30", "10/31", "11/1", "11/2", "11/3"}; !slices.Equal(got, want) {
		t.Errorf("days across DST: %v", got)
	}

	// Months across a year.
	var mo []int64
	for m := range 18 {
		mo = append(mo, time.Date(2025, time.June+time.Month(m), 1, 0, 0, 0, 0, tokyo).UnixMilli())
	}
	got = labels(TimeTicks(mo, api.IntervalMonth, tokyo, 100))
	if got[0] != "6月" || got[7] != "2026年" || got[8] != "2月" {
		t.Errorf("months: %v", got)
	}
	ts = TimeTicks(mo, api.IntervalMonth, tokyo, 20)
	noOverlap(t, "18 months narrow", ts, 20)

	// Weeks: Mondays, then first Mondays of months.
	var wk []int64
	for i := range 52 {
		wk = append(wk, time.Date(2025, 12, 1+7*i, 0, 0, 0, 0, tokyo).UnixMilli())
	}
	ts = TimeTicks(wk, api.IntervalWeek, tokyo, 900.0/51)
	noOverlap(t, "52 weeks", ts, 900.0/51)
	if labels(ts)[0] != "12月" {
		t.Errorf("52 weeks: %v", labels(ts))
	}

	if TimeTicks(nil, api.IntervalDay, tokyo, 10) != nil {
		t.Error("no buckets, ticks")
	}
	if got := TimeTicks(ms[:1], api.IntervalDay, ny, 0); len(got) != 1 {
		t.Errorf("one bucket: %v", got)
	}
}

func TestBucketTitle(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	at := time.Date(2026, 11, 27, 14, 0, 0, 0, tokyo).UnixMilli()
	for _, c := range []struct {
		iv   api.Interval
		want string
	}{
		{api.IntervalHour, "2026/11/27 14:00"},
		{api.IntervalDay, "2026/11/27 周五"},
		{api.IntervalMonth, "2026年11月"},
	} {
		if got := BucketTitle(at, c.iv, tokyo); got != c.want {
			t.Errorf("%s: %q", c.iv, got)
		}
	}
	mon := time.Date(2026, 11, 23, 0, 0, 0, 0, tokyo).UnixMilli()
	if got := BucketTitle(mon, api.IntervalWeek, tokyo); got != "2026/11/23 – 11/29" {
		t.Errorf("week: %q", got)
	}
}

func TestFillBuckets(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	full := dayMs(tokyo, 2026, 11, 1, 10)
	holes := []int64{full[0], full[3], full[4], full[9]}
	if got := FillBuckets(holes, api.IntervalDay, tokyo); !slices.Equal(got, full) {
		t.Errorf("days: %d buckets", len(got))
	}
	// Months of different lengths, across a year.
	var mo []int64
	for m := range 5 {
		mo = append(mo, time.Date(2026, 11+time.Month(m), 1, 0, 0, 0, 0, tokyo).UnixMilli())
	}
	if got := FillBuckets([]int64{mo[0], mo[4]}, api.IntervalMonth, tokyo); !slices.Equal(got, mo) {
		t.Errorf("months: %v", got)
	}
	// An off-grid bucket is kept in order.
	odd := full[2] + 3600_000
	got := FillBuckets([]int64{full[0], odd, full[4]}, api.IntervalDay, tokyo)
	if len(got) != 6 || got[3] != odd {
		t.Errorf("off grid: %v", got)
	}
}

func load[T any](t *testing.T, name string) T {
	t.Helper()
	b, err := os.ReadFile("../../../pkg/api/testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Response T `json:"response"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s.Response
}

func TestFromTrends(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	r := load[api.TrendsResponse](t, "trends")
	d := FromTrends(r, tokyo)
	if d.X.Len() != 7 || d.X.Interval != api.IntervalDay || d.Kind != Count {
		t.Fatalf("axis %+v", d.X)
	}
	names := []string{d.Series[0].Name, d.Series[1].Name, d.Series[2].Name}
	if want := []string{"export_done · 1.5.1", "export_done · （未设置）", "app_open · 1.5.1"}; !slices.Equal(names, want) {
		t.Errorf("names %v", names)
	}
	if d.Series[2].Values[6] != 300 || d.Series[0].Total != 611 {
		t.Errorf("values %v total %v", d.Series[2].Values, d.Series[0].Total)
	}

	// Missing buckets come back as 0; values follow their bucket.
	r2 := r
	r2.BucketsMs = []int64{r.BucketsMs[0], r.BucketsMs[3], r.BucketsMs[6]}
	r2.Series = []api.TrendSeries{{Event: "x", Values: []float64{1, 4, 7}}}
	d = FromTrends(r2, tokyo)
	if want := []float64{1, 0, 0, 4, 0, 0, 7}; !slices.Equal(d.Series[0].Values, want) {
		t.Errorf("filled %v", d.Series[0].Values)
	}
	if d.Series[0].Name != "x" {
		t.Errorf("one event, no breakdown: %q", d.Series[0].Name)
	}
	// One event with a breakdown is named by value; "" is every event.
	r2.Series = []api.TrendSeries{{Breakdown: "$other", Values: []float64{1, 2, 3}}}
	if n := FromTrends(r2, tokyo).Series[0].Name; n != "其他" {
		t.Errorf("$other: %q", n)
	}
	r2.Series = []api.TrendSeries{{Values: []float64{1, 2, 3}}}
	if n := FromTrends(r2, tokyo).Series[0].Name; n != "所有事件" {
		t.Errorf("all events: %q", n)
	}
	// Values shorter than buckets: the rest are 0.
	r2.Series = []api.TrendSeries{{Event: "x", Values: []float64{1}}}
	if v := FromTrends(r2, tokyo).Series[0].Values; len(v) != 7 || v[6] != 0 {
		t.Errorf("short values %v", v)
	}
}

func TestTopN(t *testing.T) {
	var ss []Series
	for i, tot := range []float64{5, 50, 1, 40, 30, 2, 20, 10, 3, 4} {
		ss = append(ss, Series{Name: string(rune('a' + i)), Values: []float64{tot, 1}, Total: tot})
	}
	ss = append(ss, Series{Name: "其他", Values: []float64{100, math.NaN(), 9}, Total: 100})
	got := TopN(ss, 8)
	var names []string
	for _, s := range got {
		names = append(names, s.Name)
	}
	// The 7 largest (b d e g h a j) stay in their order; c, f, i and the
	// 其他 already there fold.
	if want := []string{"a", "b", "d", "e", "g", "h", "j", "其他"}; !slices.Equal(names, want) {
		t.Errorf("names %v", names)
	}
	o := got[7]
	if o.Total != 1+2+3+100 || !slices.Equal(o.Values, []float64{106, 3, 9}) {
		t.Errorf("其他 %+v", o)
	}
	if len(TopN(ss[:8], 8)) != 8 {
		t.Error("8 series should stay as they are")
	}
}

func TestWithCompare(t *testing.T) {
	cur := LineData{X: Axis{Labels: []string{"a", "b", "c"}}, Series: []Series{{Name: "x"}, {Name: "y"}}}
	prev := LineData{Series: []Series{{Name: "y", Values: []float64{7, 8}}, {Name: "x", Values: []float64{1, 2, 3, 4}}}}
	d := cur.WithCompare(prev)
	if !slices.Equal(d.Compare[0].Values, []float64{1, 2, 3}) {
		t.Errorf("x by name: %v", d.Compare[0].Values)
	}
	if v := d.Compare[1].Values; v[0] != 7 || v[1] != 8 || !math.IsNaN(v[2]) {
		t.Errorf("y padded with NaN: %v", v)
	}
}

func TestFromFunnel(t *testing.T) {
	d := FromFunnel(load[api.FunnelResponse](t, "funnel"))
	if len(d.Steps) != 3 || d.Steps[2].Name != "export_done" || d.Steps[1].MedianMsFromPrev != 41000 {
		t.Fatalf("steps %+v", d.Steps)
	}
	if len(d.Groups) != 2 || d.Groups[0].Name != "ios" {
		t.Errorf("groups %+v", d.Groups)
	}
	st := FunnelStats(d.Steps)
	if st[0].FromPrev != 1 || st[0].FromFirst != 1 || st[0].Dropped != 0 {
		t.Errorf("step 1 %+v", st[0])
	}
	if math.Abs(st[2].FromPrev-611.0/902) > 1e-12 || math.Abs(st[2].FromFirst-611.0/1520) > 1e-12 || st[2].Dropped != 291 {
		t.Errorf("step 3 %+v", st[2])
	}
	// Steps of 0 people: no division by zero.
	st = FunnelStats([]FunnelStep{{Users: 0}, {Users: 0}})
	if !math.IsNaN(st[0].FromFirst) || !math.IsNaN(st[1].FromPrev) || st[1].Dropped != 0 {
		t.Errorf("zero %+v", st)
	}
	st = FunnelStats([]FunnelStep{{Users: 10}, {Users: 0}, {Users: 0}})
	if st[1].FromPrev != 0 || st[1].Dropped != 10 || !math.IsNaN(st[2].FromPrev) || st[2].FromFirst != 0 {
		t.Errorf("mid zero %+v", st)
	}
	if len(FunnelStats(nil)) != 0 {
		t.Error("no steps")
	}
}

func TestFromRetention(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	d := FromRetention(load[api.RetentionResponse](t, "retention"), tokyo)
	if d.Periods != 4 || len(d.Rows) != 3 || d.Rows[0].Label != "11/21" {
		t.Fatalf("%+v", d)
	}
	// Period 1: (64+60+70) / (300+280+310); period 3: only the first.
	if want := 194.0 / 890; math.Abs(d.Average[1]-want) > 1e-12 {
		t.Errorf("average 1 = %v, want %v", d.Average[1], want)
	}
	if want := 40.0 / 300; math.Abs(d.Average[3]-want) > 1e-12 {
		t.Errorf("average 3 = %v", d.Average[3])
	}
	if _, due := d.Rows[2].Rate(2); due {
		t.Error("period 2 of the newest cohort has not come")
	}
	if v, due := d.Rows[2].Rate(1); !due || v != 70.0/310 {
		t.Errorf("rate %v %v", v, due)
	}
	// Cohorts of 0 people do not weigh, and do not divide by zero.
	avg := WeightedAverage([]RetentionRow{{Users: 0, Retained: []int64{0, 0}}, {Users: 10, Retained: []int64{5}}}, 2)
	if avg[0] != 0.5 || !math.IsNaN(avg[1]) {
		t.Errorf("avg %v", avg)
	}
	if s := RetentionScale(d); math.Abs(s-70.0/310) > 1e-12 {
		t.Errorf("scale %v", s)
	}
	if s := RetentionScale(RetentionData{}); s != 0.05 {
		t.Errorf("empty scale %v", s)
	}
	w := FromRetention(api.RetentionResponse{Interval: api.IntervalWeek, Cohorts: []api.RetentionCohort{{StartMs: d.Rows[0].StartMs}}}, tokyo)
	if w.Rows[0].Label != "11/21 周" || w.Periods != 0 {
		t.Errorf("week %+v", w)
	}
}

func TestFromCrashFree(t *testing.T) {
	d := FromCrashFree(load[api.CrashFreeResponse](t, "crash_free"))
	if len(d.Rows) != 3 || d.Rows[0].Version != "1.5.1 (27)" || !math.IsNaN(d.Rows[2].Rate) {
		t.Fatalf("%+v", d.Rows)
	}
	if d.Users != 1730 || d.Crashed != 22 || math.Abs(d.Overall-(1-22.0/1730)) > 1e-12 {
		t.Errorf("overall %+v", d)
	}
	r := d.Ranking()
	if r.Items[0].Label != "1.5.1 (27)" || r.Items[0].Value != 17 || r.Items[2].Note != "无崩溃 —" {
		t.Errorf("ranking %+v", r.Items)
	}
	if e := FromCrashFree(api.CrashFreeResponse{}); !math.IsNaN(e.Overall) {
		t.Error("no rows: overall should be unknown")
	}
}

// Every cell of the retention ramp has text of at least 4.5:1 (WCAG AA).
func TestRampContrast(t *testing.T) {
	th := ui.LightTheme()
	p := PaletteFor(th)
	for i, bg := range p.Seq {
		if r := Contrast(bg, p.SeqText[i]); r < 4.5 {
			t.Errorf("step %d: contrast %.2f", i, r)
		}
	}
	// Low values are near the page, high ones far from it.
	if Contrast(p.Seq[0], th.Background) > Contrast(p.Seq[len(p.Seq)-1], th.Background) {
		t.Error("ramp runs the wrong way")
	}
	if len(p.Series) != MaxSeries {
		t.Errorf("%d series colors", len(p.Series))
	}
	if p.ColorFor(3, "其他") != p.Muted || p.ColorFor(3, "app_open · 其他") != p.Muted || p.ColorFor(3, "x") != p.Series[3] {
		t.Error("ColorFor")
	}
	if p.SeriesColor(0, Series{Name: "Android", Color: p.Series[2]}) != p.Series[2] ||
		p.SeriesColor(0, Series{Name: "Android"}) != p.Series[0] ||
		p.SeriesColor(0, Series{Name: "其他"}) != p.Muted {
		t.Error("SeriesColor")
	}
	if seqIndex(math.NaN(), 9) != 0 || seqIndex(2, 9) != 8 || seqIndex(0.5, 9) != 4 {
		t.Error("seqIndex")
	}
}
