package query

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
)

// Integration tests on a throwaway ClickHouse database with the real
// migrations and a small hand-computed data set.

func migrated(t *testing.T) driver.Conn {
	t.Helper()
	conn := testutil.CH(t)
	dsn := os.Getenv("HACHI_TEST_CH_DSN")
	if dsn == "" {
		dsn = testutil.DefaultCHDSN
	}
	cred, err := ch.CredentialsFromDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := ch.Migrate(context.Background(), conn, cred); err != nil {
		t.Fatal(err)
	}
	return conn
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

func evID(p int64, n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%06d%06d", p, n) }

type ev struct {
	ts, name, user, platform, version, props string
}

func insert(t *testing.T, conn driver.Conn, project int64, evs []ev) {
	t.Helper()
	rows := make([]ch.EventRow, len(evs))
	for i, e := range evs {
		ts := at(e.ts)
		rows[i] = ch.EventRow{ProjectID: project, EventID: evID(project, i+1), TS: ts, ClientTS: ts, ReceivedAt: ts.Add(time.Second),
			Name: e.name, DistinctID: e.user, Platform: e.platform, AppVersion: e.version, Environment: "production", Props: e.props}
	}
	if err := ch.InsertEvents(context.Background(), conn, rows); err != nil {
		t.Fatal(err)
	}
}

// fixture: project 1. Tokyo days 11-10 … 11-13; a1 is an anonymous id of u1.
var fixture = []ev{
	{"2026-11-10T01:00:00Z", "app_open", "u1", "ios", "1.5.1", `{"plan":"pro","n":5}`},
	{"2026-11-10T10:00:00Z", "app_open", "u2", "android", "1.5.0", `{"plan":"free","n":1}`},
	{"2026-11-10T16:00:00Z", "app_open", "u1", "ios", "1.5.1", `{"plan":"pro"}`},
	{"2026-11-10T20:00:00Z", "export_done", "u3", "ios", "1.12.0", `{"plan":"trial","vip":true,"utm":{"source":"google"}}`},
	{"2026-11-11T02:00:00Z", "app_open", "a1", "ios", "1.5.1", `{}`},
	{"2026-11-11T14:59:59.999Z", "app_open", "u2", "android", "1.5.0", `{"plan":"free","n":2.5}`},
	{"2026-11-11T15:00:00Z", "app_open", "u3", "ios", "1.12.0", `{"plan":"pro"}`},
	{"2026-11-13T05:00:00Z", "app_open", "u2", "", "", `{"plan":"free","q":"it's \"x\" \\ ;--","big":12345678901234567890}`},
}

var (
	fFrom = at("2026-11-10T00:00:00+09:00").UnixMilli()
	fTo   = at("2026-11-14T00:00:00+09:00").UnixMilli()
)

type itEnv struct {
	conn driver.Conn
	h    *Handler
}

func setup(t *testing.T) *itEnv {
	t.Helper()
	conn := migrated(t)
	ctx := context.Background()
	insert(t, conn, 1, fixture)
	insert(t, conn, 2, []ev{{"2026-11-10T01:00:00Z", "app_open", "other", "ios", "9", `{"plan":"pro"}`}}) // another project
	if err := ch.InsertAliases(ctx, conn, []ch.AliasRow{{ProjectID: 1, AnonID: "a1", DistinctID: "u1", UpdatedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if err := ch.ReloadAliases(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if err := ch.InsertProfiles(ctx, conn, []ch.ProfileRow{
		{ProjectID: 1, DistinctID: "u1", Props: `{"locale":"ja"}`, UpdatedAt: time.Now()},
		{ProjectID: 1, DistinctID: "u3", Props: `{"locale":"en"}`, UpdatedAt: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	return &itEnv{conn: conn, h: New(Options{CH: conn, User: "hachi"})}
}

func (e *itEnv) trends(t *testing.T, req api.TrendsRequest) (*api.TrendsResponse, bool) {
	t.Helper()
	if req.Filter.Project == "" {
		req.Filter.Project = "p"
	}
	resp, fast, err := e.h.Trends(context.Background(), 1, req)
	if err != nil {
		t.Fatalf("trends: %v", err)
	}
	return resp, fast
}

func tf(tz string, conds ...api.Condition) api.Filter {
	return api.Filter{Project: "p", FromMs: fFrom, ToMs: fTo, TZ: tz, Where: conds}
}

func vals(s api.TrendSeries) string { return fmt.Sprint(s.Values, " ", s.Total) }

func TestParamsRoundTrip(t *testing.T) {
	conn := testutil.CH(t)
	r := &runner{conn: conn, timeout: 10 * time.Second, maxMemory: DefaultMaxMemory}
	for _, s := range []string{
		"plain", "a'b", `a\b`, `a\'b`, "tab\tnl\nret\r", "nul\x00x", "`; DROP TABLE events; --", `{p:Int64}`,
		"日本語 ✓", `\N`, `\\`, "'", "\b\f",
	} {
		b := newBinder()
		st := b.stmt("SELECT " + b.str(s))
		var got string
		if err := r.each(context.Background(), st, nil, func(rows driver.Rows) error { return rows.Scan(&got) }); err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		if got != s {
			t.Errorf("round trip %q → %q", s, got)
		}
	}
}

func TestTrendsIntegration(t *testing.T) {
	e := setup(t)
	open := []api.TrendSeriesSpec{{Event: "app_open"}}

	// Count per Tokyo day vs per UTC day: same rows, different cut.
	tok, _ := e.trends(t, api.TrendsRequest{Filter: tf("Asia/Tokyo"), Series: open, Measure: api.MeasureCount, Interval: api.IntervalDay})
	if len(tok.BucketsMs) != 4 || tok.BucketsMs[0] != fFrom {
		t.Fatalf("tokyo buckets %v", tok.BucketsMs)
	}
	if got := vals(tok.Series[0]); got != "[2 3 1 1] 7" {
		t.Errorf("tokyo count = %s", got)
	}
	utc, _ := e.trends(t, api.TrendsRequest{Filter: tf("UTC"), Series: open, Measure: api.MeasureCount, Interval: api.IntervalDay})
	if got := vals(utc.Series[0]); got != "[0 3 3 0 1] 7" { // 11-09 (from 15:00) … 11-13, empty buckets zero
		t.Errorf("utc count = %s (buckets %v)", got, utc.BucketsMs)
	}

	// Unique users, aliases merged (a1 = u1): 11-11 has u1 twice.
	uu, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Series: open, Measure: api.MeasureUniqueUsers, Interval: api.IntervalDay})
	if got := vals(uu.Series[0]); got != "[2 2 1 1] 3" {
		t.Errorf("unique users = %s", got)
	}
	pu, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Series: open, Measure: api.MeasurePerUser, Interval: api.IntervalDay})
	if got := pu.Series[0].Values; !reflect.DeepEqual(got, []float64{1, 1.5, 1, 1}) || math.Abs(pu.Series[0].Total-7.0/3) > 1e-9 {
		t.Errorf("per user = %v %v", got, pu.Series[0].Total)
	}

	// Hourly: 96 buckets, zero-filled.
	hr, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Series: open, Measure: api.MeasureCount, Interval: api.IntervalHour})
	if len(hr.BucketsMs) != 96 || len(hr.Series[0].Values) != 96 || hr.Series[0].Total != 7 {
		t.Errorf("hourly: %d buckets, total %v", len(hr.BucketsMs), hr.Series[0].Total)
	}
	// Week and month both start before the range.
	wk, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Series: open, Measure: api.MeasureCount, Interval: api.IntervalWeek})
	if got := vals(wk.Series[0]); got != "[7] 7" || wk.BucketsMs[0] != at("2026-11-09T00:00:00+09:00").UnixMilli() {
		t.Errorf("week = %s %v", got, wk.BucketsMs)
	}

	// Several series, series conditions.
	ms, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Measure: api.MeasureCount, Interval: api.IntervalDay, Series: []api.TrendSeriesSpec{
		{Event: "app_open", Where: []api.Condition{cond(api.PropColumn, "platform", api.OpEq, "android")}},
		{Event: "export_done"},
		{}, // any event
	}})
	if len(ms.Series) != 3 || vals(ms.Series[0]) != "[1 1 0 0] 2" || vals(ms.Series[1]) != "[0 1 0 0] 1" || vals(ms.Series[2]) != "[2 4 1 1] 8" {
		t.Errorf("multi series = %+v", ms.Series)
	}

	// Breakdown top 1: other is a distinct count, not a sum.
	bd, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Series: open, Measure: api.MeasureUniqueUsers, Interval: api.IntervalDay,
		Breakdown: &api.PropRef{Kind: api.PropColumn, Name: "platform"}, Limit: 1})
	if len(bd.Series) != 2 || bd.Series[0].Breakdown != "ios" || vals(bd.Series[0]) != "[1 1 1 0] 2" ||
		bd.Series[1].Breakdown != BreakdownOther || vals(bd.Series[1]) != "[1 1 0 1] 1" {
		t.Errorf("breakdown users = %+v", bd.Series)
	}
	bc, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Series: open, Measure: api.MeasureCount, Interval: api.IntervalDay,
		Breakdown: &api.PropRef{Kind: api.PropColumn, Name: "platform"}})
	var labels []string
	for _, s := range bc.Series {
		labels = append(labels, s.Breakdown+"="+vals(s))
	}
	if got := strings.Join(labels, "; "); got != "ios=[1 2 1 0] 4; android=[1 1 0 0] 2; $not_set=[0 0 0 1] 1" {
		t.Errorf("breakdown count = %s", got)
	}
	bp, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Series: open, Measure: api.MeasureCount, Interval: api.IntervalDay,
		Breakdown: &api.PropRef{Kind: api.PropEvent, Name: "plan"}})
	labels = nil
	for _, s := range bp.Series {
		labels = append(labels, s.Breakdown+"="+itoa(int(s.Total)))
	}
	if got := strings.Join(labels, " "); got != "free=3 pro=3 $not_set=1" {
		t.Errorf("breakdown by plan = %s", got)
	}
	// No data with a breakdown → no series.
	nd, _ := e.trends(t, api.TrendsRequest{Filter: tf(""), Series: []api.TrendSeriesSpec{{Event: "nothing"}}, Measure: api.MeasureCount,
		Interval: api.IntervalDay, Breakdown: &api.PropRef{Kind: api.PropColumn, Name: "platform"}})
	if len(nd.Series) != 0 {
		t.Errorf("no-data breakdown = %+v", nd.Series)
	}
}

// TestFilterOps: every operator against the fixture (8 events in project 1).
func TestFilterOps(t *testing.T) {
	e := setup(t)
	cases := []struct {
		c    api.Condition
		want float64
	}{
		{cond(api.PropEvent, "plan", api.OpEq, "pro"), 3},
		{cond(api.PropEvent, "plan", api.OpNeq, "pro"), 5},
		{cond(api.PropEvent, "plan", api.OpIn, []string{"free", "trial"}), 4},
		{cond(api.PropEvent, "plan", api.OpNotIn, []string{"free", "trial"}), 4},
		{cond(api.PropEvent, "plan", api.OpContains, "Pr"), 3},
		{cond(api.PropEvent, "plan", api.OpGt, "pro"), 1}, // trial
		{cond(api.PropEvent, "plan", api.OpIsSet, nil), 7},
		{cond(api.PropEvent, "plan", api.OpIsNotSet, nil), 1},
		{cond(api.PropEvent, "n", api.OpEq, 5), 1},
		{cond(api.PropEvent, "n", api.OpGt, 1), 2},
		{cond(api.PropEvent, "n", api.OpGte, 1), 3},
		{cond(api.PropEvent, "n", api.OpLt, 2.5), 1},
		{cond(api.PropEvent, "n", api.OpLte, 2.5), 2},
		{cond(api.PropEvent, "n", api.OpIn, []float64{1, 5}), 2},
		{cond(api.PropEvent, "n", api.OpNeq, 5), 7},
		{cond(api.PropEvent, "vip", api.OpEq, true), 1},
		{cond(api.PropEvent, "vip", api.OpNeq, true), 7},
		{cond(api.PropEvent, "utm.source", api.OpEq, "google"), 1},
		{cond(api.PropEvent, "q", api.OpEq, `it's "x" \ ;--`), 1},
		{cond(api.PropEvent, "plan", api.OpEq, "' OR 1=1 --"), 0},
		{cond(api.PropEvent, "big", api.OpIsSet, nil), 1},
		{cond(api.PropColumn, "platform", api.OpEq, "ios"), 5},
		{cond(api.PropColumn, "platform", api.OpNeq, "ios"), 3},
		{cond(api.PropColumn, "platform", api.OpIn, []string{"android"}), 2},
		{cond(api.PropColumn, "platform", api.OpNotIn, []string{"android"}), 6},
		{cond(api.PropColumn, "platform", api.OpContains, "OS"), 5},
		{cond(api.PropColumn, "platform", api.OpIsNotSet, nil), 1},
		{cond(api.PropColumn, "platform", api.OpIsSet, nil), 7},
		{cond(api.PropColumn, "app_version", api.OpGte, "1.5.1"), 5}, // 1.12.0 counts: numeric per part
		{cond(api.PropColumn, "app_version", api.OpLt, "1.5.1"), 2},  // "" is not smaller
		{cond(api.PropColumn, "app_version", api.OpGt, "1.9"), 2},
		{cond(api.PropColumn, "name", api.OpEq, "export_done"), 1},
		{cond(api.PropColumn, "distinct_id", api.OpEq, "u2"), 3},
		{cond(api.PropPerson, "locale", api.OpEq, "ja"), 3}, // u1 incl. alias a1
		{cond(api.PropPerson, "locale", api.OpNeq, "ja"), 5},
		{cond(api.PropPerson, "locale", api.OpIn, []string{"ja", "en"}), 5},
		{cond(api.PropPerson, "locale", api.OpIsSet, nil), 5},
		{cond(api.PropPerson, "locale", api.OpIsNotSet, nil), 3},
	}
	for _, tc := range cases {
		resp, _ := e.trends(t, api.TrendsRequest{Filter: tf("", tc.c), Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureCount, Interval: api.IntervalDay})
		if got := resp.Series[0].Total; got != tc.want {
			t.Errorf("%s %s %s: %v, want %v", tc.c.Prop.Name, tc.c.Op, tc.c.Value, got, tc.want)
		}
	}
	// Environment filter.
	f := tf("")
	f.Environment = "staging"
	resp, _ := e.trends(t, api.TrendsRequest{Filter: f, Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureCount, Interval: api.IntervalDay})
	if resp.Series[0].Total != 0 {
		t.Errorf("staging = %v", resp.Series[0].Total)
	}
}

// TestTZAgreement: ClickHouse's bucket labels match the Go-generated list in
// zones with DST and with half-hour offsets (assemble fails otherwise).
func TestTZAgreement(t *testing.T) {
	conn := migrated(t)
	insert(t, conn, 3, []ev{
		{"2026-10-31T12:00:00Z", "e", "x", "", "", `{}`},
		{"2026-11-01T04:30:00Z", "e", "x", "", "", `{}`}, // 00:30 EDT
		{"2026-11-01T05:30:00Z", "e", "x", "", "", `{}`}, // 01:30 EDT
		{"2026-11-01T06:30:00Z", "e", "x", "", "", `{}`}, // 01:30 EST (repeated hour)
		{"2026-11-02T04:30:00Z", "e", "x", "", "", `{}`}, // 23:30 EST, still Nov 1
		{"2026-11-02T05:30:00Z", "e", "x", "", "", `{}`}, // Nov 2
	})
	h := New(Options{CH: conn})
	from := at("2026-10-31T00:00:00-04:00").UnixMilli()
	to := at("2026-11-03T00:00:00-05:00").UnixMilli()
	for _, tz := range []string{"America/New_York", "Asia/Kolkata", "UTC", "Asia/Tokyo", "Australia/Lord_Howe"} {
		for _, iv := range []api.Interval{api.IntervalHour, api.IntervalDay, api.IntervalWeek, api.IntervalMonth} {
			resp, _, err := h.Trends(context.Background(), 3, api.TrendsRequest{Filter: api.Filter{Project: "p", FromMs: from, ToMs: to, TZ: tz},
				Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureCount, Interval: iv})
			if err != nil {
				t.Fatalf("%s %s: %v", tz, iv, err)
			}
			sum := 0.0
			for _, v := range resp.Series[0].Values {
				sum += v
			}
			if sum != 6 || resp.Series[0].Total != 6 {
				t.Errorf("%s %s: sum %v total %v", tz, iv, sum, resp.Series[0].Total)
			}
		}
	}
	resp, _, _ := h.Trends(context.Background(), 3, api.TrendsRequest{Filter: api.Filter{Project: "p", FromMs: from, ToMs: to, TZ: "America/New_York"},
		Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureCount, Interval: api.IntervalDay})
	if got := vals(resp.Series[0]); got != "[1 4 1] 6" {
		t.Errorf("new york days = %s", got)
	}
}

// TestFastPathMatchesEvents: daily_users and events give the same unique
// users when the project has no aliases.
func TestFastPathMatchesEvents(t *testing.T) {
	conn := migrated(t)
	var evs []ev
	plats := []string{"ios", "android", ""}
	vers := []string{"1.5.0", "1.5.1", "1.12.0", ""}
	start := at("2026-11-01T00:00:00Z")
	for i := range 400 {
		ts := start.Add(time.Duration(i*97) * time.Minute)
		evs = append(evs, ev{ts.Format(time.RFC3339), []string{"a", "b", "c"}[i%3], fmt.Sprintf("user%d", i%37),
			plats[i%37%3], vers[(i%37)%4], `{}`})
	}
	insert(t, conn, 5, evs)
	fast := New(Options{CH: conn})
	slow := New(Options{CH: conn, DisableFastPath: true})
	from, to := at("2026-11-02T00:00:00+09:00").UnixMilli(), at("2026-11-26T00:00:00+09:00").UnixMilli()
	reqs := []api.TrendsRequest{}
	for _, tz := range []string{"Asia/Tokyo", "UTC", "America/New_York"} {
		for _, iv := range []api.Interval{api.IntervalHour, api.IntervalDay, api.IntervalWeek, api.IntervalMonth} {
			reqs = append(reqs, api.TrendsRequest{Filter: api.Filter{Project: "p", FromMs: from, ToMs: to, TZ: tz},
				Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureUniqueUsers, Interval: iv})
		}
	}
	f := api.Filter{Project: "p", FromMs: from, ToMs: to, Environment: "production",
		Where: []api.Condition{cond(api.PropColumn, "platform", api.OpIn, []string{"ios", "android"})}}
	reqs = append(reqs,
		api.TrendsRequest{Filter: f, Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureUniqueUsers, Interval: api.IntervalDay,
			Breakdown: &api.PropRef{Kind: api.PropColumn, Name: "app_version"}, Limit: 2},
		api.TrendsRequest{Filter: f, Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureUniqueUsers, Interval: api.IntervalWeek,
			Breakdown: &api.PropRef{Kind: api.PropColumn, Name: "platform"}},
	)
	for i, r := range reqs {
		a, af, err := fast.Trends(context.Background(), 5, r)
		if err != nil {
			t.Fatal(err)
		}
		b, bf, err := slow.Trends(context.Background(), 5, r)
		if err != nil {
			t.Fatal(err)
		}
		if !af || bf {
			t.Fatalf("case %d: fast=%v slow=%v", i, af, bf)
		}
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		if string(ja) != string(jb) {
			t.Errorf("case %d (%s %s) differs:\n fast %s\n slow %s", i, r.Filter.TZ, r.Interval, ja, jb)
		}
	}
	// A project with aliases never takes the fast path.
	e := setup(t)
	_, used, err := e.h.Trends(context.Background(), 1, api.TrendsRequest{Filter: tf(""), Series: []api.TrendSeriesSpec{{}},
		Measure: api.MeasureUniqueUsers, Interval: api.IntervalDay})
	if err != nil || used {
		t.Errorf("project with aliases: fast=%v err=%v", used, err)
	}
}

func TestEventsIntegration(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	base := api.EventsRequest{Filter: tf("")}

	all, _, err := e.h.Events(ctx, 1, base)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Events) != 8 || all.NextCursor != "" {
		t.Fatalf("all: %d events, cursor %q", len(all.Events), all.NextCursor)
	}
	if all.Events[0].ID != evID(1, 8) || all.Events[7].ID != evID(1, 1) {
		t.Errorf("order: first %s last %s", all.Events[0].ID, all.Events[7].ID)
	}
	last := all.Events[0]
	if string(last.Props["big"]) != "12345678901234567890" || string(last.Props["q"]) != `"it's \"x\" \\ ;--"` {
		t.Errorf("props = %v", last.Props)
	}
	if last.ClientTS != 0 || last.ReceivedAtMs != last.TS+1000 || last.Environment != "production" {
		t.Errorf("event = %+v", last)
	}
	nested := all.Events[4] // export_done
	if string(nested.Props["utm"]) != `{"source":"google"}` {
		t.Errorf("nested props = %s", nested.Props["utm"])
	}

	// Person with merged anonymous id, event-name and property filters.
	p := base
	p.DistinctID = "u1"
	got, _, err := e.h.Events(ctx, 1, p)
	if err != nil || len(got.Events) != 3 {
		t.Fatalf("u1: %v %v", got, err)
	}
	p = base
	p.Events = []string{"export_done"}
	p.Filter.Where = []api.Condition{cond(api.PropEvent, "vip", api.OpEq, true)}
	if got, _, _ := e.h.Events(ctx, 1, p); len(got.Events) != 1 || got.Events[0].Name != "export_done" {
		t.Errorf("filtered = %+v", got)
	}
}

// TestEventsPaging: pages never repeat or skip, also with many events in one
// millisecond, a re-delivered copy, and events spread over several segments.
func TestEventsPaging(t *testing.T) {
	conn := migrated(t)
	var evs []ev
	same := "2026-11-20T10:00:00.123Z"
	for i := range 12 {
		evs = append(evs, ev{same, "e", "u", "", "", `{"i":` + itoa(i) + `}`})
	}
	for _, d := range []int{0, 1, 2, 3, 6, 9, 20, 25, 33} {
		evs = append(evs, ev{at("2026-11-25T23:00:00Z").Add(-time.Duration(d) * 24 * time.Hour).Format(time.RFC3339Nano), "e", "u", "", "", `{}`})
	}
	insert(t, conn, 4, evs)
	// Re-deliver the first event in a separate part.
	dup := ch.EventRow{ProjectID: 4, EventID: evID(4, 1), TS: at(same), ClientTS: at(same), ReceivedAt: at(same).Add(time.Hour), Name: "e", DistinctID: "u", Props: `{"i":0}`}
	if err := ch.InsertEvents(context.Background(), conn, []ch.EventRow{dup}); err != nil {
		t.Fatal(err)
	}
	h := New(Options{CH: conn})
	req := api.EventsRequest{Filter: api.Filter{Project: "p", FromMs: at("2026-10-20T00:00:00Z").UnixMilli(), ToMs: at("2026-11-27T00:00:00Z").UnixMilli()}, Limit: 5}
	seen := map[string]bool{}
	var order []api.Event
	maxSegs := 0
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("too many pages")
		}
		resp, segs, err := h.Events(context.Background(), 4, req)
		if err != nil {
			t.Fatal(err)
		}
		maxSegs = max(maxSegs, segs)
		for _, e := range resp.Events {
			if seen[e.ID] {
				t.Errorf("repeated %s", e.ID)
			}
			seen[e.ID] = true
			order = append(order, e)
		}
		if resp.NextCursor == "" {
			break
		}
		req.Cursor = resp.NextCursor
	}
	if len(seen) != len(evs) {
		t.Errorf("saw %d of %d events", len(seen), len(evs))
	}
	for i := 1; i < len(order); i++ {
		a, b := order[i-1], order[i]
		if a.TS < b.TS || a.TS == b.TS && a.ID < b.ID {
			t.Errorf("not newest first at %d", i)
		}
	}
	if maxSegs < 3 {
		t.Errorf("expected the scan to widen over several segments, max %d", maxSegs)
	}
}

func TestMetaIntegration(t *testing.T) {
	conn := migrated(t)
	now := time.Now().UTC().Truncate(time.Second)
	insert(t, conn, 1, []ev{
		{now.Add(-time.Hour).Format(time.RFC3339), "app_open", "u", "", "", `{"plan":"pro","n":1}`},
		{now.Add(-2 * time.Hour).Format(time.RFC3339), "app_open", "u", "", "", `{"plan":"free","n":"x"}`},
		{now.Add(-3 * time.Hour).Format(time.RFC3339), "studio_open", "u", "", "", `{"utm":{"source":"g"}}`},
		{now.Add(-3 * time.Hour).Format(time.RFC3339), "export_done", "u", "", "", `{}`},
	})
	if err := ch.InsertProfiles(context.Background(), conn, []ch.ProfileRow{{ProjectID: 1, DistinctID: "u", Props: `{"email":"x"}`, UpdatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	h := New(Options{CH: conn})
	names, err := h.EventNames(context.Background(), 1, api.EventNamesRequest{Project: "p", Search: "OPEN"})
	if err != nil {
		t.Fatal(err)
	}
	if len(names.Names) != 2 || names.Names[0].Name != "app_open" || names.Names[0].Count30d != 2 || names.Names[0].LastSeenMs != now.Add(-time.Hour).UnixMilli() {
		t.Errorf("names = %+v", names.Names)
	}
	keys, err := h.PropertyKeys(context.Background(), 1, api.PropertyKeysRequest{Project: "p", Kind: api.PropEvent, Event: "app_open"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, k := range keys.Keys {
		got = append(got, fmt.Sprint(k.Name, k.Types))
	}
	if strings.Join(got, " ") != "n[number string] plan[string]" {
		t.Errorf("keys = %v", got)
	}
	keys, _ = h.PropertyKeys(context.Background(), 1, api.PropertyKeysRequest{Project: "p", Search: "e"})
	got = nil
	for _, k := range keys.Keys {
		got = append(got, string(k.Kind)+":"+k.Name)
	}
	if strings.Join(got, " ") != "event:utm.source person:email" {
		t.Errorf("both kinds = %v", got)
	}
}

func TestSQLIntegration(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	resp, err := e.h.SQL(ctx, api.SQLRequest{SQL: "SELECT name, count() AS n, toInt8(-1) AS i8, toUInt64(18446744073709551615) AS u64, 1.5 AS f, " +
		"toDateTime64('2026-11-27 10:00:00.123', 3, 'UTC') AS t, [1, 2] AS a, map('k', 1) AS m, CAST(NULL AS Nullable(Int32)) AS z, true AS b, toUUID('" + evID(1, 1) + "') AS id " +
		"FROM events WHERE project_id = 1 GROUP BY name ORDER BY name;"})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Rows) != 2 || len(resp.Columns) != 11 || resp.Columns[1].Type != "UInt64" || resp.Truncated || resp.RowsRead == 0 {
		t.Fatalf("resp = %+v", resp)
	}
	row, _ := json.Marshal(resp.Rows[0])
	want := `["app_open","7",-1,"18446744073709551615",1.5,"2026-11-27T10:00:00.123Z",[1,2],{"k":1},null,true,"` + evID(1, 1) + `"]`
	if string(row) != want {
		t.Errorf("row\n got %s\nwant %s", row, want)
	}

	// Truncation: more rows than max_rows.
	tr, err := e.h.SQL(ctx, api.SQLRequest{SQL: "SELECT number FROM numbers(1000000)", MaxRows: 1000})
	if err != nil || len(tr.Rows) != 1000 || !tr.Truncated {
		t.Fatalf("truncated: %d rows, %v, %v", len(tr.Rows), tr.Truncated, err)
	}
	ex, err := e.h.SQL(ctx, api.SQLRequest{SQL: "SELECT number FROM numbers(1000)", MaxRows: 1000})
	if err != nil || len(ex.Rows) != 1000 || ex.Truncated {
		t.Fatalf("exact: %d rows, %v, %v", len(ex.Rows), ex.Truncated, err)
	}
	capped, err := e.h.SQL(ctx, api.SQLRequest{SQL: "SELECT number FROM numbers(200000)", MaxRows: 5_000_000})
	if err != nil || len(capped.Rows) != api.SQLMaxRows || !capped.Truncated {
		t.Fatalf("capped: %d rows, %v", len(capped.Rows), err)
	}

	code := func(sql string) api.ErrorCode {
		_, err := e.h.SQL(ctx, api.SQLRequest{SQL: sql})
		if err == nil {
			return ""
		}
		return err.(*api.Error).Code
	}
	for sql, want := range map[string]api.ErrorCode{
		"INSERT INTO events (project_id) VALUES (1)":                           api.CodeForbidden,
		"DROP TABLE events":                                                    api.CodeForbidden,
		"SELECT 1; DROP TABLE events":                                          api.CodeForbidden,
		"SELECT * FROM url('http://127.0.0.1:1/', CSV, 'a Int8')":              api.CodeForbidden,
		"SELECT * FROM file('x.csv', CSV, 'a Int8')":                           api.CodeForbidden,
		"SELECT 1 SETTINGS max_execution_time = 1000":                          api.CodeForbidden,
		"SELECT nope FROM events":                                              api.CodeQueryFailed,
		"SELEC 1":                                                              api.CodeForbidden,
		"SELECT groupArray(toString(number)) FROM numbers(100000000)":          api.CodeQueryTooLarge,
		"WITH 1 AS x SELECT x":                                                 "",
		"SHOW TABLES":                                                          "",
		"DESCRIBE TABLE events":                                                "",
		"EXPLAIN SELECT count() FROM events":                                   "",
		"SELECT count() FROM system.tables WHERE database = currentDatabase()": "",
	} {
		if got := code(sql); got != want {
			t.Errorf("%s: %q, want %q", sql, got, want)
		}
	}
	if count := func() uint64 {
		var n uint64
		_ = e.conn.QueryRow(ctx, "SELECT count() FROM events").Scan(&n)
		return n
	}(); count != 9 {
		t.Errorf("events changed: %d rows", count)
	}

	// Timeout, with the limit lowered to 2 s.
	short := New(Options{CH: e.conn, Timeout: 2 * time.Second})
	start := time.Now()
	_, err = short.SQL(ctx, api.SQLRequest{SQL: "SELECT count() FROM numbers(100000000000) WHERE sleepEachRow(0) = 0 AND number % 7 = 3"})
	if ae, ok := err.(*api.Error); !ok || ae.Code != api.CodeQueryTimeout {
		t.Fatalf("timeout: %v", err)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("timeout took %s", d)
	}
	// Messages do not carry the user name or version.
	_, err = e.h.SQL(ctx, api.SQLRequest{SQL: "SELECT * FROM remote('127.0.0.1:9000', system.one)"})
	if err == nil || strings.Contains(err.Error(), "hachi:") || strings.Contains(err.Error(), "version") {
		t.Errorf("message = %v", err)
	}
}
