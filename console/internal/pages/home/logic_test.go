package home

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestDayStartsAndValues(t *testing.T) {
	tz, _ := time.LoadLocation("Asia/Tokyo")
	now := time.Date(2026, 11, 28, 14, 30, 0, 0, tz)
	days := DayStarts(now, tz)
	if len(days) != Days || time.UnixMilli(days[Days-1]).In(tz).Format("01-02 15:04") != "11-28 00:00" ||
		time.UnixMilli(days[0]).In(tz).Format("01-02") != "11-14" {
		t.Fatalf("days %v", days)
	}
	// Sparse buckets: only 11-26 and 11-28; another source ignored.
	r := &api.TrendsResponse{BucketsMs: []int64{days[12], days[14]}, Series: []api.TrendSeries{
		{Breakdown: "app", Values: []float64{5, 7}, Total: 11},
		{Breakdown: "web", Values: []float64{100, 200}, Total: 250},
	}}
	v := DayValues(r, api.SourceApp, days)
	if v[12] != 5 || v[14] != 7 || v[13] != 0 || len(v) != Days {
		t.Fatalf("values %v", v)
	}
	if Total(r, api.SourceWeb) != 250 || Total(&api.TrendsResponse{}, api.SourceWeb) != 0 || !math.IsNaN(Total(nil, api.SourceWeb)) {
		t.Fatal("total")
	}
}

func daily(base, yesterday, today float64) []float64 {
	d := make([]float64, Days)
	for i := range d {
		d[i] = base
	}
	d[Days-2], d[Days-1] = yesterday, today
	return d
}

func TestStatAndChange(t *testing.T) {
	d := daily(100, 50, 10)
	d[Days-9] = 80 // same weekday a week before yesterday
	s := StatOf(api.SourceApp, d, 700)
	if s.Today != 10 || s.Yesterday != 50 || s.LastWeek != 80 || len(s.Daily) != 14 {
		t.Fatalf("stat %+v", s)
	}
	if want := (80 + 6*100) / 7.0; math.Abs(s.Base-want) > 1e-9 {
		t.Fatalf("base %v want %v", s.Base, want)
	}
	if c, ok := Change(s); !ok || math.Abs(c-(-0.375)) > 1e-9 {
		t.Fatalf("change %v %v", c, ok)
	}
	short := StatOf(api.SourceWeb, []float64{3, 4}, math.NaN())
	if short.Yesterday != 3 || !math.IsNaN(short.Base) {
		t.Fatalf("short %+v", short)
	}
	if _, ok := Change(short); ok {
		t.Fatal("change without a week")
	}
}

func TestSiblingsAndAdd(t *testing.T) {
	ps := []api.Project{
		{Slug: "notepad"}, {Slug: "notepad-ja"}, {Slug: "notepad-en", Sources: []api.Source{api.SourceApp}},
		{Slug: "notepad-web", Disabled: true}, {Slug: "notepadz"}, {Slug: "notepad-site", Sources: []api.Source{api.SourceWeb}},
	}
	if got := strings.Join(Siblings("notepad", ps), ","); got != "notepad-en,notepad-ja" {
		t.Fatalf("siblings %s", got)
	}
	a := StatOf(api.SourceApp, daily(10, 10, 1), 50)
	b := StatOf(api.SourceApp, daily(5, 5, 2), math.NaN())
	a.Add(b, "notepad-ja")
	if a.Today != 3 || a.Week != 50 || a.Base != 15 || a.Daily[0] != 15 || a.Merged[0] != "notepad-ja" {
		t.Fatalf("add %+v", a)
	}
}

func TestCountIssues(t *testing.T) {
	now := time.UnixMilli(10 * 24 * 3600 * 1000)
	h := func(hoursAgo float64) int64 {
		return now.Add(-time.Duration(hoursAgo * float64(time.Hour))).UnixMilli()
	}
	var c Crash
	CountIssues(&c, []api.Issue{
		{FirstSeenMs: h(1)}, {FirstSeenMs: h(23)}, {FirstSeenMs: h(30)}, {FirstSeenMs: h(100)},
		{FirstSeenMs: h(24 * 8)}, {FirstSeenMs: h(24 * 20), RegressedAtMs: h(2)}, {FirstSeenMs: h(24 * 20), RegressedAtMs: h(48)},
	}, now)
	if c.New7 != 4 || c.New24 != 2 || c.Regressed7 != 2 || c.Regressed24 != 1 || c.NewBase != 2.0/6 {
		t.Fatalf("%+v", c)
	}
}

func TestAlerts(t *testing.T) {
	ok := StatOf(api.SourceApp, daily(100, 90, 5), 600)
	drop := StatOf(api.SourceWeb, daily(100, 50, 5), 600)
	crash := StatOf(api.SourceApp, daily(100, 30, 5), 600)
	tiny := StatOf(api.SourceWeb, daily(10, 0, 0), 60) // under MinBase: noise
	if a := Alerts([]SourceStat{ok, tiny}, &Crash{Rate: 0.999}); len(a) != 0 {
		t.Fatalf("calm: %v", a)
	}
	a := Alerts([]SourceStat{drop}, nil)
	if len(a) != 1 || a[0].Level != Warn || !strings.Contains(a[0].Text, "Web 活跃骤降") || !strings.Contains(a[0].Text, "50%") {
		t.Fatalf("drop: %v", a)
	}
	a = Alerts([]SourceStat{drop, crash}, &Crash{New24: 6, NewBase: 1, Regressed24: 1, Rate: 0.985, Version: "1.5.0 (27)"})
	if Worst(a) != Bad || a[0].Level != Bad || a[len(a)-1].Level != Warn || len(a) != 5 {
		t.Fatalf("worst first: %v", a)
	}
	// A spike needs both the ratio and the floor.
	if a := Alerts(nil, &Crash{New24: 2, NewBase: 0, Rate: math.NaN()}); len(a) != 0 {
		t.Fatalf("floor: %v", a)
	}
	if a := Alerts(nil, &Crash{New24: 5, NewBase: 2, Rate: math.NaN()}); len(a) != 0 {
		t.Fatalf("ratio: %v", a)
	}
}

func TestOrder(t *testing.T) {
	lv := map[string]Level{"yak": Warn, "notepad": Bad}
	got := Order([]string{"clipapp", "yak", "notepad", "ivory"}, func(s string) Level { return lv[s] })
	if strings.Join(got, ",") != "notepad,yak,clipapp,ivory" {
		t.Fatalf("order %v", got)
	}
	if count(1234567) != "1,234,567" || count(12) != "12" || count(math.NaN()) != "—" {
		t.Fatal("count")
	}
}
