package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestFormatDuration(t *testing.T) {
	for ms, want := range map[int64]string{
		-5: "0s", 0: "0s", 999: "0s", 45_000: "45s", 59_999: "59s", 60_000: "1m 0s",
		83_000: "1m 23s", 3_599_000: "59m 59s", 3_600_000: "1h 00m", 7_500_000: "2h 05m",
	} {
		if got := FormatDuration(ms); got != want {
			t.Errorf("FormatDuration(%d) = %q, want %q", ms, got, want)
		}
	}
}

func TestIntervalFor(t *testing.T) {
	cases := []struct {
		span time.Duration
		want api.Interval
	}{
		{time.Hour, api.IntervalHour}, {24 * time.Hour, api.IntervalHour}, {48 * time.Hour, api.IntervalHour},
		{48*time.Hour + time.Minute, api.IntervalDay}, {7 * 24 * time.Hour, api.IntervalDay}, {365 * 24 * time.Hour, api.IntervalDay},
	}
	for _, c := range cases {
		if got := IntervalFor(c.span); got != c.want {
			t.Errorf("IntervalFor(%v) = %s, want %s", c.span, got, c.want)
		}
	}
}

func TestStats(t *testing.T) {
	cur := api.WebSummary{Pageviews: 1_234_567, Visitors: 110, Visits: 120, BounceRate: 0.25, AvgVisitMs: 83_000}
	prev := api.WebSummary{Pageviews: 1_000_000, Visitors: 100, Visits: 100, BounceRate: 0.3, AvgVisitMs: 83_000}
	got := Stats(cur, prev)
	want := []Stat{
		{Title: "浏览量", Value: "1.23M", Delta: "▲ 23.5%", Sign: 1},
		{Title: "访客", Value: "110", Delta: "▲ 10.0%", Sign: 1},
		{Title: "访问次数", Value: "120", Delta: "▲ 20.0%", Sign: 1},
		{Title: "跳出率", Value: "25.0%", Delta: "▼ 5 个百分点", Sign: -1, LowerBetter: true},
		{Title: "平均访问时长", Value: "1m 23s", Delta: "— 0.0%", Sign: 0},
	}
	if len(got) != len(want) {
		t.Fatalf("%d stats", len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("stat %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if !got[3].Good() || got[0].Good() == false {
		t.Error("a lower bounce rate and more pageviews are good news")
	}

	// A previous period of nothing: no change, no division by zero.
	for _, s := range Stats(cur, api.WebSummary{}) {
		if s.Delta != "" || s.Sign != 0 {
			t.Errorf("%s against nothing: %q", s.Title, s.Delta)
		}
	}
	// Nothing now: the bounce rate is not 0%.
	if s := Stats(api.WebSummary{}, prev)[3]; s.Value != "—" || s.Delta != "" {
		t.Errorf("bounce without visits = %+v", s)
	}
	// Fewer visitors is bad news.
	if s := Stats(api.WebSummary{Visitors: 50}, prev)[1]; s.Delta != "▼ 50.0%" || s.Good() {
		t.Errorf("visitors halved = %+v", s)
	}
}

func TestSplitCharts(t *testing.T) {
	if SplitCharts([]int64{10, 20}, []int64{5, 8}) {
		t.Error("2.5x apart share an axis")
	}
	if !SplitCharts([]int64{100, 2000}, []int64{3, 150}) {
		t.Error("13x apart are split")
	}
	if SplitCharts([]int64{0, 0}, []int64{0}) || SplitCharts(nil, []int64{5}) {
		t.Error("an empty series is not split")
	}
}

func TestCountryAndLabels(t *testing.T) {
	for code, want := range map[string]string{"JP": "日本", "jp": "日本", "US": "美国", "CN": "中国", "XK": "XK", "XX": "未知", "unknown": "未知", "": "未知", " ": "未知"} {
		if got := CountryName(code); got != want {
			t.Errorf("CountryName(%q) = %q, want %q", code, got, want)
		}
	}
	cases := []struct {
		kind  api.WebRanking
		value string
		want  string
	}{
		{api.WebReferrers, "", "直接访问"},
		{api.WebReferrers, "google.com", "google.com"},
		{api.WebCountries, "JP", "🇯🇵 日本"},
		{api.WebCountries, "XK", "🇽🇰 XK"},
		{api.WebCountries, "XX", "🌐 未知"},
		{api.WebCountries, "unknown", "🌐 未知"},
		{api.WebCountries, "", "🌐 未知"},
		{api.WebBrowsers, "", "未知"},
		{api.WebDevices, "mobile", "手机"},
		{api.WebDevices, "laptop", "笔记本"},
		{api.WebDevices, "tv", "tv"},
		{api.WebPages, "/pricing", "/pricing"},
	}
	for _, c := range cases {
		if got := Label(c.kind, c.value); got != c.want {
			t.Errorf("Label(%s, %q) = %q, want %q", c.kind, c.value, got, c.want)
		}
	}
}

func condJSON(t *testing.T, c api.Condition) string {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestChipCondition(t *testing.T) {
	cases := []struct {
		chip Chip
		want string
	}{
		{Chip{api.WebPages, "/pricing", ""}, `{"prop":{"kind":"event","name":"path"},"op":"eq","value":"/pricing"}`},
		{Chip{api.WebReferrers, "", ""}, `{"prop":{"kind":"event","name":"referrer_domain"},"op":"eq","value":""}`},
		{Chip{api.WebUTMCampaign, "launch", ""}, `{"prop":{"kind":"event","name":"utm_campaign"},"op":"eq","value":"launch"}`},
		{Chip{api.WebCountries, "JP", ""}, `{"prop":{"kind":"column","name":"country"},"op":"eq","value":"JP"}`},
		{Chip{api.WebCountries, "", ""}, `{"prop":{"kind":"column","name":"country"},"op":"eq","value":""}`},
		{Chip{api.WebBrowsers, "", ""}, `{"prop":{"kind":"event","name":"browser"},"op":"is_not_set"}`},
		{Chip{api.WebOS, "iOS", ""}, `{"prop":{"kind":"event","name":"os"},"op":"eq","value":"iOS"}`},
		{Chip{api.WebDevices, "mobile", ""}, `{"prop":{"kind":"event","name":"device"},"op":"eq","value":"mobile"}`},
		{Chip{api.WebEvents, "signup-click", ""}, `{"prop":{"kind":"column","name":"name"},"op":"eq","value":"signup-click"}`},
	}
	for _, c := range cases {
		if got := condJSON(t, c.chip.Condition()); got != c.want {
			t.Errorf("%+v → %s, want %s", c.chip, got, c.want)
		}
	}
	if got := (Chip{api.WebReferrers, "", ""}).Text(); got != "来源 = 直接访问" {
		t.Errorf("text %q", got)
	}
}

func TestChips(t *testing.T) {
	var cs Chips
	cs = cs.Add(Chip{api.WebPages, "/a", ""})
	cs = cs.Add(Chip{api.WebCountries, "JP", ""})
	cs = cs.Add(Chip{api.WebUTMSource, "x", ""})
	cs = cs.Add(Chip{api.WebPages, "/b", ""}) // replaces /a in place
	want := Chips{{api.WebPages, "/b", ""}, {api.WebCountries, "JP", ""}, {api.WebUTMSource, "x", ""}}
	if len(cs) != len(want) {
		t.Fatalf("chips %v", cs)
	}
	for i := range want {
		if cs[i] != want[i] {
			t.Fatalf("chips %v, want %v", cs, want)
		}
	}
	if !cs.Has(Chip{api.WebCountries, "JP", ""}) || cs.Has(Chip{api.WebPages, "/a", ""}) {
		t.Error("Has")
	}
	cs = cs.Add(Chip{api.WebUTMMedium, "email", ""}) // another property: kept apart
	if len(cs) != 4 {
		t.Errorf("utm medium next to utm source: %v", cs)
	}
	before := cs.Key()
	cs2 := cs.Remove(1)
	if len(cs2) != 3 || cs2.Has(Chip{api.WebCountries, "JP", ""}) || len(cs) != 4 {
		t.Errorf("remove: %v (from %v)", cs2, cs)
	}
	if cs2.Key() == before || cs.Key() != before {
		t.Error("the key follows the chips, and Remove does not touch the old slice")
	}
	if got := cs2.Remove(7); len(got) != 3 {
		t.Error("remove out of range")
	}
	if len(Chips(nil).Where()) != 0 || Chips(nil).Key() != "null" {
		t.Errorf("no chips: %q", Chips(nil).Key())
	}
}

func TestRequest(t *testing.T) {
	r := Request("site", 1, 2, "Asia/Tokyo", api.IntervalHour, Chips{{api.WebPages, "/p", ""}}, 50)
	if r.Filter.Project != "site" || r.Filter.FromMs != 1 || r.Filter.ToMs != 2 || r.Filter.TZ != "Asia/Tokyo" || r.Interval != api.IntervalHour {
		t.Errorf("request %+v", r)
	}
	if len(r.Filter.Where) != 1 || len(r.Top) != len(api.WebRankings) {
		t.Fatalf("where %v top %v", r.Filter.Where, r.Top)
	}
	for _, tp := range r.Top {
		want := 50
		if merges(tp.Kind) {
			want = api.WebMaxLimit
		}
		if tp.Limit != want {
			t.Errorf("%s limit %d", tp.Kind, tp.Limit)
		}
	}
}

func TestRankingHelpers(t *testing.T) {
	r := &api.WebResponse{Rankings: []api.WebRankingResult{
		{Kind: api.WebPages, Rows: []api.WebRow{{Value: "/", Pageviews: 10, Visitors: 4}, {Value: "/p", Pageviews: 5, Visitors: 5}}},
		{Kind: api.WebEvents, Rows: []api.WebRow{{Value: "a", Visitors: 3, Events: 8}}},
	}}
	if len(Ranking(r, api.WebPages)) != 2 || Ranking(r, api.WebOS) != nil || Ranking(nil, api.WebPages) != nil {
		t.Error("Ranking")
	}
	if s := Share(api.WebPages, Grouped(api.WebPages, Ranking(r, api.WebPages))); s[0] != 1 || s[1] != 0.5 {
		t.Errorf("pages share by pageviews: %v", s)
	}
	if s := Share(api.WebReferrers, Grouped(api.WebReferrers, []api.WebRow{{Visitors: 0}})); s[0] != 0 {
		t.Errorf("all zero: %v", s)
	}
	if NoCountry(nil) || !NoCountry([]api.WebRow{{Value: ""}}) || NoCountry([]api.WebRow{{Value: ""}, {Value: "JP"}}) {
		t.Error("NoCountry")
	}
	if !Empty(nil) || !Empty(&api.WebResponse{}) || Empty(&api.WebResponse{Summary: api.WebSummary{Events: 1}}) {
		t.Error("Empty")
	}
}

func TestCSV(t *testing.T) {
	got := CSV(api.WebReferrers, Grouped(api.WebReferrers, []api.WebRow{{Value: "", Pageviews: 170, Visitors: 96}, {Value: `a,"b"`, Pageviews: 1, Visitors: 1}}))
	want := "来源,浏览量,访客\n直接访问,170,96\n\"a,\"\"b\"\"\",1,1\n"
	if got != want {
		t.Errorf("CSV\n%s\nwant\n%s", got, want)
	}
	got = CSV(api.WebEvents, Grouped(api.WebEvents, []api.WebRow{{Value: "store-click", Visitors: 31, Events: 35}}))
	if got != "自定义事件,次数,访客\nstore-click,35,31\n" {
		t.Errorf("events CSV %q", got)
	}
	if got := CSV(api.WebCountries, nil); got != "国家/地区,浏览量,访客\n" {
		t.Errorf("empty CSV %q", got)
	}
}

func TestBuildWebInsight(t *testing.T) {
	r := &api.WebResponse{
		Summary:  api.WebSummary{Pageviews: 12480, Visitors: 2890, Visits: 4120},
		Previous: api.WebSummary{Visitors: 2610},
		Rankings: []api.WebRankingResult{
			{Kind: api.WebReferrers, Rows: []api.WebRow{{Value: "google.com", Visitors: 1240}}},
			{Kind: api.WebPages, Rows: []api.WebRow{{Value: "/download", Pageviews: 2890, Visitors: 1480}}},
		},
	}
	got := BuildWebInsight("近 7 天", r)
	if !strings.Contains(got, "2,890 位访客") || !strings.Contains(got, "第一来源 Google") || !strings.Contains(got, "热门页 /download") {
		t.Fatalf("unexpected web insight: %q", got)
	}
}
