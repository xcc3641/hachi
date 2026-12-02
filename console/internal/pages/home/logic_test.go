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

func TestPlatformSharesAndSummary(t *testing.T) {
	r := &api.TrendsResponse{
		Series: []api.TrendSeries{
			{Breakdown: "web", Total: 900}, // excluded from App
			{Breakdown: "android", Total: 360},
			{Breakdown: "ios", Total: 640},
			{Breakdown: "macos", Total: 4},
		},
	}
	got := PlatformShares(r, 1000)
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(got), got)
	}
	if got[0].Label != "iOS" || math.Abs(got[0].Share-0.64) > 1e-9 {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1].Label != "Android" || math.Abs(got[1].Share-0.36) > 1e-9 {
		t.Errorf("got[1] = %+v", got[1])
	}
	if got[2].Label != "macOS" || math.Abs(got[2].Share-0.004) > 1e-9 {
		t.Errorf("got[2] = %+v", got[2])
	}

	line, tip := PlatformSummary(got, 2)
	if line != "iOS 64% · Android 36% · 等 3 个平台" {
		t.Errorf("line = %q", line)
	}
	if !strings.Contains(tip, "iOS 640 人（64.0%）") || !strings.Contains(tip, "macOS 4 人（0.4%）") {
		t.Errorf("tip = %q", tip)
	}

	// Merge sibling project shares.
	a := StatOf(api.SourceApp, daily(10, 10, 1), 100)
	a.Platforms = PlatformShares(&api.TrendsResponse{Series: []api.TrendSeries{
		{Breakdown: "ios", Total: 70}, {Breakdown: "android", Total: 30},
	}}, 100)
	b := StatOf(api.SourceApp, daily(10, 10, 1), 100)
	b.Platforms = PlatformShares(&api.TrendsResponse{Series: []api.TrendSeries{
		{Breakdown: "ios", Total: 30}, {Breakdown: "android", Total: 70},
	}}, 100)
	a.Add(b, "notepad-en")
	if len(a.Platforms) != 2 || a.Platforms[0].Users != 100 || math.Abs(a.Platforms[0].Share-0.5) > 1e-9 {
		t.Fatalf("merged platforms = %+v", a.Platforms)
	}
}

func TestHomeSummaryMapping(t *testing.T) {
	all := []api.Project{
		{Slug: "notepad", Sources: []api.Source{api.SourceApp, api.SourceWeb}},
		{Slug: "notepad-en", Sources: []api.Source{api.SourceApp}},
		{Slug: "clipapp", Sources: []api.Source{api.SourceApp}},
	}
	starred := []api.Project{all[0], all[2]}
	if got := strings.Join(HomeQuerySlugs(starred, all), ","); got != "notepad,notepad-en,clipapp" {
		t.Fatalf("HomeQuerySlugs = %q", got)
	}

	rate := 0.996
	daily := make([]int64, Days)
	for i := range daily {
		daily[i] = 100
	}
	daily[Days-2], daily[Days-1] = 110, 120
	bySlug := map[string]api.HomeProjectSummary{
		"notepad": {
			Project: "notepad",
			Sources: []api.HomeSourceSummary{
				{
					Source: api.SourceApp, DAU: 120, WAU: 500, MAU: 1500, Daily: daily,
					Platforms: []api.HomePlatformActive{
						{Platform: "ios", DAU: 80, WAU: 320, MAU: 950},
						{Platform: "android", DAU: 40, WAU: 180, MAU: 550},
					},
				},
				{Source: api.SourceWeb, DAU: 30, WAU: 140, MAU: 400, Daily: daily},
			},
			Crash: &api.HomeCrashSummary{New7: 4, New24: 1, Regressed7: 1, Regressed24: 0, LatestVersion: "2.1.0 (12)", CrashFreeRate: &rate},
		},
		"notepad-en": {
			Project: "notepad-en",
			Sources: []api.HomeSourceSummary{
				{
					Source: api.SourceApp, DAU: 20, WAU: 100, MAU: 300, Daily: daily,
					Platforms: []api.HomePlatformActive{
						{Platform: "ios", DAU: 20, WAU: 100, MAU: 300},
					},
				},
			},
		},
	}
	cs := CardSummaryFromHome(all[0], []string{"notepad-en"}, bySlug)
	if cs == nil || len(cs.Sources) != 2 || cs.Crash == nil {
		t.Fatalf("CardSummaryFromHome = %+v", cs)
	}
	app := cs.Sources[0]
	if app.Today != 140 || app.Week != 600 || app.Month != 1800 || len(app.Merged) != 1 || app.Merged[0] != "notepad-en" {
		t.Errorf("app merged = %+v", app)
	}
	if !HasPlatformBreakdownMetrics(app.Platforms) || len(app.Platforms) != 2 || app.Platforms[0].Label != "iOS" ||
		app.Platforms[0].DAU != 100 || app.Platforms[0].WAU != 420 || app.Platforms[0].MAU != 1250 {
		t.Errorf("app platforms = %+v", app.Platforms)
	}
	if cs.Crash.Version != "2.1.0 (12)" || math.Abs(cs.Crash.Rate-0.996) > 1e-9 || cs.Crash.NewBase != 0.5 {
		t.Errorf("crash = %+v", cs.Crash)
	}
}

func TestCardGridColumns(t *testing.T) {
	cases := map[int]int{0: 1, 1: 1, 2: 2, 3: 3, 4: 2, 5: 2, 6: 2}
	for n, want := range cases {
		if got := CardGridColumns(n); got != want {
			t.Errorf("CardGridColumns(%d) = %d, want %d", n, got, want)
		}
	}
}

func TestBuildBriefing(t *testing.T) {
	projects := []api.Project{
		{Slug: "demo", Name: "Demo Studio"},
		{Slug: "clipapp", Name: "ClipApp"},
	}
	// All clear
	clearCards := map[string]*CardSummary{
		"demo":    {Sources: []SourceStat{{Source: api.SourceApp, Today: 500}}},
		"clipapp": {Sources: []SourceStat{{Source: api.SourceApp, Today: 900}, {Source: api.SourceWeb, Today: 300}}},
	}
	b := BuildBriefing(projects, clearCards, []string{"demo", "clipapp"})
	if b.Level != Fine || b.Target != TargetAllIssues || !strings.Contains(b.Summary, "1,400 DAU") || !strings.Contains(b.Summary, "一切平稳") {
		t.Errorf("clear briefing = %+v", b)
	}
	// With regression and bad crash rate
	alertCards := map[string]*CardSummary{
		"demo": {
			Sources: []SourceStat{{Source: api.SourceApp, Today: 500}},
			Crash:   &Crash{New24: 3, NewBase: 0.5, Rate: 0.985, Version: "1.9.1 (19)"},
			Alerts:  []Alert{{Level: Bad, Text: "无崩溃用户率 98.5%（1.9.1 (19)）"}},
		},
		"clipapp": {
			Sources: []SourceStat{{Source: api.SourceApp, Today: 900}},
			Crash:   &Crash{Regressed24: 1, Rate: 0.997, Version: "2.7.2 (42)"},
			Alerts:  []Alert{{Level: Warn, Text: "24 小时内 1 个 issue 回归"}},
		},
	}
	b2 := BuildBriefing(projects, alertCards, []string{"demo", "clipapp"})
	if b2.Level != Bad || b2.TargetSlug != "demo" || b2.Target != TargetProjectIssues || !strings.Contains(b2.Summary, "2 个需关注") {
		t.Errorf("alert briefing = %+v", b2)
	}
}
