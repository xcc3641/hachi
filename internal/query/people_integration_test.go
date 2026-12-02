package query

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/store/ch"
	"github.com/xcc3641/hachi/internal/store/pg"
	"github.com/xcc3641/hachi/internal/testutil"
	"github.com/xcc3641/hachi/pkg/api"
)

// M4-1 integration tests: small hand-made data sets, expected numbers worked
// out by hand in the comments.

type pev struct {
	ts, name, user string
	platform       string
	version, build string
	props          string
	id             string // "" = generated
}

var pevSeq int

func insertP(t *testing.T, conn driver.Conn, project int64, evs []pev) {
	t.Helper()
	rows := make([]ch.EventRow, len(evs))
	for i, e := range evs {
		ts := at(e.ts)
		id := e.id
		if id == "" {
			pevSeq++
			id = fmt.Sprintf("10000000-0000-4000-8000-%012d", pevSeq)
		}
		plat := e.platform
		if plat == "" {
			plat = "ios"
		}
		rows[i] = ch.EventRow{ProjectID: project, EventID: id, TS: ts, ClientTS: ts, ReceivedAt: ts.Add(time.Second), Name: e.name,
			DistinctID: e.user, Platform: plat, AppVersion: e.version, Build: e.build, Environment: "production", Props: e.props}
	}
	if err := ch.InsertEvents(context.Background(), conn, rows); err != nil {
		t.Fatal(err)
	}
}

func profiles(t *testing.T, conn driver.Conn, project int64, kv map[string]string) {
	t.Helper()
	var rows []ch.ProfileRow
	for id, props := range kv {
		rows = append(rows, ch.ProfileRow{ProjectID: project, DistinctID: id, Props: props, UpdatedAt: time.Now()})
	}
	if err := ch.InsertProfiles(context.Background(), conn, rows); err != nil {
		t.Fatal(err)
	}
}

func aliases(t *testing.T, conn driver.Conn, project int64, anonToReal map[string]string) {
	t.Helper()
	var rows []ch.AliasRow
	for a, d := range anonToReal {
		rows = append(rows, ch.AliasRow{ProjectID: project, AnonID: a, DistinctID: d, UpdatedAt: time.Now()})
	}
	if err := ch.InsertAliases(context.Background(), conn, rows); err != nil {
		t.Fatal(err)
	}
}

func users(g api.FunnelGroup) []int64 {
	out := make([]int64, len(g.Steps))
	for i, s := range g.Steps {
		out[i] = s.Users
	}
	return out
}

const (
	fpFunnel    = 11
	fpRetention = 12
	fpPersons   = 13
	fpCrashFree = 14
)

func TestPeopleIntegration(t *testing.T) {
	conn := migrated(t)
	ctx := context.Background()

	// --- funnel data (project 11). Steps A = app_open, B = export_start,
	// C = export_done; window 1 h; range = Tokyo 2026-11-10
	// [2026-11-09T15:00Z, 2026-11-10T15:00Z).
	insertP(t, conn, fpFunnel, []pev{
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "p1"}, // p1: A B C → 3
		{ts: "2026-11-10T01:10:00Z", name: "export_start", user: "p1"},
		{ts: "2026-11-10T01:20:00Z", name: "export_done", user: "p1"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "p2"}, // p2: A B → 2
		{ts: "2026-11-10T01:10:00Z", name: "export_start", user: "p2"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "p3"},     // p3: A → 1 (internal user)
		{ts: "2026-11-10T01:00:00Z", name: "export_start", user: "p4"}, // p4: B before A, then C → 1
		{ts: "2026-11-10T01:05:00Z", name: "app_open", user: "p4"},
		{ts: "2026-11-10T01:10:00Z", name: "export_done", user: "p4"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "p5"}, // p5: C 90 min after A → 2
		{ts: "2026-11-10T01:30:00Z", name: "export_start", user: "p5"},
		{ts: "2026-11-10T02:30:00Z", name: "export_done", user: "p5"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "p6"}, // p6: expired entry, then A B C → 3, once
		{ts: "2026-11-10T05:00:00Z", name: "app_open", user: "p6"},
		{ts: "2026-11-10T05:10:00Z", name: "export_start", user: "p6"},
		{ts: "2026-11-10T05:20:00Z", name: "export_done", user: "p6"},
		{ts: "2026-11-10T02:00:00Z", name: "app_open", user: "a7"}, // a7 → p7 (identify): A as anon, B C as p7 → 3
		{ts: "2026-11-10T02:10:00Z", name: "export_start", user: "p7"},
		{ts: "2026-11-10T02:20:00Z", name: "export_done", user: "p7"},
		{ts: "2026-11-10T16:00:00Z", name: "app_open", user: "p8"}, // p8: A after the range → not in the funnel
		{ts: "2026-11-10T16:05:00Z", name: "export_start", user: "p8"},
		{ts: "2026-11-10T14:50:00Z", name: "app_open", user: "p9"}, // p9: A in range, B after it (within window) → 2
		{ts: "2026-11-10T15:10:00Z", name: "export_start", user: "p9"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "p10"}, // p10: B exactly 1 h after A (in), C 1 ms later (out) → 2
		{ts: "2026-11-10T02:00:00Z", name: "export_start", user: "p10"},
		{ts: "2026-11-10T02:00:00.001Z", name: "export_done", user: "p10"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "p11", platform: "android"}, // p11 (android): 3
		{ts: "2026-11-10T01:10:00Z", name: "export_start", user: "p11"},
		{ts: "2026-11-10T01:20:00Z", name: "export_done", user: "p11"},
	})
	aliases(t, conn, fpFunnel, map[string]string{"a7": "p7"})
	profiles(t, conn, fpFunnel, map[string]string{"p1": `{"plan":"pro"}`, "p2": `{"plan":"pro"}`, "p3": `{"$internal":true}`})

	// --- retention data (project 12): app_open → app_open by day.
	insertP(t, conn, fpRetention, []pev{
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "r1", platform: "ios"}, // UTC 10, 11, 13 / Tokyo 10, 11, 13
		{ts: "2026-11-11T01:00:00Z", name: "app_open", user: "r1", platform: "ios"},
		{ts: "2026-11-13T01:00:00Z", name: "app_open", user: "r1", platform: "ios"},
		{ts: "2026-11-10T20:00:00Z", name: "app_open", user: "r2", platform: "android"}, // UTC 10, 11 / Tokyo 11, 12
		{ts: "2026-11-11T20:00:00Z", name: "app_open", user: "r2", platform: "android"},
		{ts: "2026-11-11T16:00:00Z", name: "app_open", user: "r3", platform: "android"}, // UTC 11, 12 / Tokyo 12, 12
		{ts: "2026-11-12T10:00:00Z", name: "app_open", user: "r3", platform: "android"},
	})

	// --- crash-free data (project 14).
	exc := func(rel string, handled bool) string {
		return fmt.Sprintf(`{"event_id":"0123456789abcdef0123456789abcdef","level":"error","release":%q,"handled":%v}`, rel, handled)
	}
	insertP(t, conn, fpCrashFree, []pev{
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "c1", version: "1.2.0", build: "12"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "c2", version: "1.2.0", build: "12"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "c3", version: "1.2.0", build: "12"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "c4", version: "1.2.0", build: "12"},
		{ts: "2026-11-10T02:00:00Z", name: "app_open", user: "c2", version: "1.2.0", build: "13"},
		{ts: "2026-11-10T02:00:00Z", name: "app_open", user: "c5", version: "1.2.0", build: "13"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "c6", version: "1.1.0", build: "9"},
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "c7", version: "1.1.0", build: "9"},
		{ts: "2026-11-10T03:00:00Z", name: "$exception", user: "c1", version: "1.2.0", build: "12", props: exc("com.demo@1.2.0+12", false)},
		{ts: "2026-11-10T03:00:00Z", name: "$exception", user: "", version: "1.2.0", build: "12", props: exc("com.demo@1.2.0+12", false)},
		{ts: "2026-11-10T03:00:00Z", name: "$exception", user: "c2", version: "1.2.0", build: "", props: exc("com.demo@1.2.0", true)},
		{ts: "2026-11-10T03:00:00Z", name: "$exception", user: "c6", version: "1.1.0", build: "9", props: exc("com.demo@1.1.0+9", true)},
		// Previous period (2026-11-09 JST): 4 users, 1 crashed → 0.75.
		{ts: "2026-11-09T01:00:00Z", name: "app_open", user: "p1", version: "1.1.0", build: "9"},
		{ts: "2026-11-09T01:00:00Z", name: "app_open", user: "p2", version: "1.1.0", build: "9"},
		{ts: "2026-11-09T01:00:00Z", name: "app_open", user: "p3", version: "1.1.0", build: "9"},
		{ts: "2026-11-09T01:00:00Z", name: "app_open", user: "p4", version: "1.1.0", build: "9"},
		{ts: "2026-11-09T02:00:00Z", name: "$exception", user: "p1", version: "1.1.0", build: "9", props: exc("com.demo@1.1.0+9", false)},
	})
	if err := ch.ReloadAliases(ctx, conn); err != nil {
		t.Fatal(err)
	}

	tokyoDay := api.Filter{Project: "p", FromMs: at("2026-11-10T00:00:00+09:00").UnixMilli(), ToMs: at("2026-11-11T00:00:00+09:00").UnixMilli()}
	h := New(Options{CH: conn, User: "hachi", Now: func() time.Time { return at("2026-11-13T12:00:00+09:00") }})

	t.Run("funnel", func(t *testing.T) {
		steps := []api.FunnelStep{{Event: "app_open"}, {Event: "export_start"}, {Event: "export_done"}}
		run := func(req api.FunnelRequest) *api.FunnelResponse {
			t.Helper()
			resp, err := h.Funnel(ctx, fpFunnel, req)
			if err != nil {
				t.Fatal(err)
			}
			return resp
		}
		// Step 1: p1 p2 p4 p5 p6 p7 p9 p10 p11 (p3 internal, p8 out of range) = 9;
		// step 2: p1 p2 p5 p6 p7 p9 p10 p11 = 8; step 3: p1 p6 p7 p11 = 4.
		r := run(api.FunnelRequest{Filter: tokyoDay, Steps: steps, WindowMs: 3600_000})
		if got := users(r.Overall); !reflect.DeepEqual(got, []int64{9, 8, 4}) {
			t.Errorf("overall %v, want [9 8 4]", got)
		}
		// Gaps A→B: 10,10,30,10,10,20,60,10 min → median 10 min; B→C all 10 min.
		if m := r.Overall.Steps[1].MedianMsFromPrev; m != 600_000 {
			t.Errorf("median A→B %d", m)
		}
		if m := r.Overall.Steps[2].MedianMsFromPrev; m != 600_000 {
			t.Errorf("median B→C %d", m)
		}
		inc := tokyoDay
		inc.IncludeInternal = true
		if got := users(run(api.FunnelRequest{Filter: inc, Steps: steps, WindowMs: 3600_000}).Overall); !reflect.DeepEqual(got, []int64{10, 8, 4}) {
			t.Errorf("include_internal %v, want [10 8 4]", got)
		}
		// Breakdown by platform of step 1: android = p11; ios = the other 8.
		r = run(api.FunnelRequest{Filter: tokyoDay, Steps: steps, WindowMs: 3600_000, Breakdown: &api.PropRef{Kind: api.PropColumn, Name: "platform"}})
		var bds []string
		for _, g := range r.Breakdowns {
			bds = append(bds, fmt.Sprintf("%s=%v", g.Breakdown, users(g)))
		}
		if got := strings.Join(bds, " "); got != "ios=[8 7 3] android=[1 1 1]" {
			t.Errorf("by platform: %s", got)
		}
		// limit 1: ios, then $other (android).
		r = run(api.FunnelRequest{Filter: tokyoDay, Steps: steps, WindowMs: 3600_000, Limit: 1, Breakdown: &api.PropRef{Kind: api.PropColumn, Name: "platform"}})
		if len(r.Breakdowns) != 2 || r.Breakdowns[1].Breakdown != BreakdownOther || users(r.Breakdowns[1])[0] != 1 {
			t.Errorf("limit 1: %+v", r.Breakdowns)
		}
		// Person property: filter plan = pro → p1, p2; breakdown by plan.
		pro := tokyoDay
		pro.Where = []api.Condition{cond(api.PropPerson, "plan", api.OpEq, "pro")}
		if got := users(run(api.FunnelRequest{Filter: pro, Steps: steps, WindowMs: 3600_000}).Overall); !reflect.DeepEqual(got, []int64{2, 2, 1}) {
			t.Errorf("plan = pro %v", got)
		}
		r = run(api.FunnelRequest{Filter: tokyoDay, Steps: steps, WindowMs: 3600_000, Breakdown: &api.PropRef{Kind: api.PropPerson, Name: "plan"}})
		bds = nil
		for _, g := range r.Breakdowns {
			bds = append(bds, fmt.Sprintf("%s=%v", g.Breakdown, users(g)))
		}
		if got := strings.Join(bds, " "); got != "$not_set=[7 6 3] pro=[2 2 1]" {
			t.Errorf("by person plan: %s", got)
		}
		// One event is never two steps: A → A needs two app_opens within the
		// window. 1 h: nobody (p6's are 4 h apart); 1 day: p6.
		aa := []api.FunnelStep{{Event: "app_open"}, {Event: "app_open"}}
		if got := users(run(api.FunnelRequest{Filter: tokyoDay, Steps: aa, WindowMs: 3600_000}).Overall); !reflect.DeepEqual(got, []int64{9, 0}) {
			t.Errorf("A→A 1h %v", got)
		}
		if got := users(run(api.FunnelRequest{Filter: tokyoDay, Steps: aa, WindowMs: 86400_000}).Overall); !reflect.DeepEqual(got, []int64{9, 1}) {
			t.Errorf("A→A 1d %v", got)
		}
	})

	t.Run("trends by person property", func(t *testing.T) {
		// app_open people on the Tokyo day: p1 p2 p4 p5 p6 p7 p9 p10 p11 = 9
		// (p3 internal); pro = p1 p2.
		resp, _, err := h.Trends(ctx, fpFunnel, api.TrendsRequest{Filter: tokyoDay, Series: []api.TrendSeriesSpec{{Event: "app_open"}},
			Measure: api.MeasureUniqueUsers, Interval: api.IntervalDay, Breakdown: &api.PropRef{Kind: api.PropPerson, Name: "plan"}})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range resp.Series {
			got = append(got, fmt.Sprintf("%s=%v", s.Breakdown, s.Total))
		}
		if strings.Join(got, " ") != "$not_set=7 pro=2" {
			t.Errorf("trends by plan: %v", got)
		}
		pro := tokyoDay
		pro.Where = []api.Condition{cond(api.PropPerson, "plan", api.OpEq, "pro")}
		resp, _, err = h.Trends(ctx, fpFunnel, api.TrendsRequest{Filter: pro, Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureUniqueUsers, Interval: api.IntervalDay})
		if err != nil || resp.Series[0].Total != 2 {
			t.Errorf("trends plan = pro: %+v %v", resp, err)
		}
		// Events stream: internal p3's app_open is hidden unless asked for.
		ev, _, err := h.Events(ctx, fpFunnel, api.EventsRequest{Filter: tokyoDay, Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ev.Events {
			if e.DistinctID == "p3" {
				t.Error("internal user in the event stream")
			}
		}
	})

	t.Run("retention", func(t *testing.T) {
		// now = Tokyo 11-13 12:00 (03:00Z): buckets 10–13 have started in both
		// zones; cells after that do not exist.
		run := func(tz string) string {
			t.Helper()
			loc, _ := time.LoadLocation(tz)
			f := api.Filter{Project: "p", TZ: tz, FromMs: time.Date(2026, 11, 10, 0, 0, 0, 0, loc).UnixMilli(), ToMs: time.Date(2026, 11, 15, 0, 0, 0, 0, loc).UnixMilli()}
			resp, err := h.Retention(ctx, fpRetention, api.RetentionRequest{Filter: f, StartEvent: "app_open", ReturnEvent: "app_open", Interval: api.IntervalDay, Periods: 4})
			if err != nil {
				t.Fatal(err)
			}
			var parts []string
			for _, c := range resp.Cohorts {
				parts = append(parts, fmt.Sprintf("%s:%d%v", time.UnixMilli(c.StartMs).In(loc).Format("01-02"), c.Users, c.Retained))
			}
			return strings.Join(parts, " ")
		}
		// UTC: 10 = {r1 r2}: d0 2, d1 2 (r1, r2), d2 0, d3 1 (r1); 11 = {r1 r2 r3}:
		// d1 r3, d2 r1; 12 = {r3}; 13 = {r1}.
		if got, want := run("UTC"), "11-10:2[2 2 0 1] 11-11:3[3 1 1] 11-12:1[1 0] 11-13:1[1]"; got != want {
			t.Errorf("UTC\n got %s\nwant %s", got, want)
		}
		// Tokyo: 10 = {r1}: d1 r1, d3 r1; 11 = {r1 r2}: d1 r2, d2 r1; 12 = {r2 r3}; 13 = {r1}.
		if got, want := run("Asia/Tokyo"), "11-10:1[1 1 0 1] 11-11:2[2 1 1] 11-12:2[2 0] 11-13:1[1]"; got != want {
			t.Errorf("Tokyo\n got %s\nwant %s", got, want)
		}

		// Breakdown by platform (UTC): android has 2 distinct starters (r2, r3), ios has 1 (r1).
		utc, _ := time.LoadLocation("UTC")
		fUTC := api.Filter{Project: "p", TZ: "UTC", FromMs: time.Date(2026, 11, 10, 0, 0, 0, 0, utc).UnixMilli(), ToMs: time.Date(2026, 11, 15, 0, 0, 0, 0, utc).UnixMilli()}
		bd := &api.PropRef{Kind: api.PropColumn, Name: api.ColumnPlatform}
		resp, err := h.Retention(ctx, fpRetention, api.RetentionRequest{Filter: fUTC, StartEvent: "app_open", ReturnEvent: "app_open", Interval: api.IntervalDay, Periods: 4, Breakdown: bd})
		if err != nil {
			t.Fatal(err)
		}
		fmtCohorts := func(cs []api.RetentionCohort) string {
			var parts []string
			for _, c := range cs {
				parts = append(parts, fmt.Sprintf("%s:%d%v", time.UnixMilli(c.StartMs).In(utc).Format("01-02"), c.Users, c.Retained))
			}
			return strings.Join(parts, " ")
		}
		if got, want := fmtCohorts(resp.Cohorts), "11-10:2[2 2 0 1] 11-11:3[3 1 1] 11-12:1[1 0] 11-13:1[1]"; got != want {
			t.Errorf("breakdown overall\n got %s\nwant %s", got, want)
		}
		if len(resp.Breakdowns) != 2 || resp.Breakdowns[0].Breakdown != "android" || resp.Breakdowns[1].Breakdown != "ios" {
			t.Fatalf("breakdown groups: %+v", resp.Breakdowns)
		}
		if got, want := fmtCohorts(resp.Breakdowns[0].Cohorts), "11-10:1[1 1 0 0] 11-11:2[2 1 0] 11-12:1[1 0] 11-13:0[0]"; got != want {
			t.Errorf("android\n got %s\nwant %s", got, want)
		}
		if got, want := fmtCohorts(resp.Breakdowns[1].Cohorts), "11-10:1[1 1 0 1] 11-11:1[1 0 1] 11-12:0[0 0] 11-13:1[1]"; got != want {
			t.Errorf("ios\n got %s\nwant %s", got, want)
		}
		// Limit 1 folds ios into $other.
		lim, err := h.Retention(ctx, fpRetention, api.RetentionRequest{Filter: fUTC, StartEvent: "app_open", ReturnEvent: "app_open", Interval: api.IntervalDay, Periods: 4, Breakdown: bd, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(lim.Breakdowns) != 2 || lim.Breakdowns[0].Breakdown != "android" || lim.Breakdowns[1].Breakdown != "$other" {
			t.Errorf("limit 1 breakdowns: %+v", lim.Breakdowns)
		}
		// Unsupported breakdown rejected with invalid_request.
		if _, err := h.Retention(ctx, fpRetention, api.RetentionRequest{Filter: fUTC, StartEvent: "app_open", Interval: api.IntervalDay, Breakdown: &api.PropRef{Kind: api.PropColumn, Name: api.ColumnCountry}}); err == nil {
			t.Error("expected error for unsupported retention breakdown")
		}
	})

	t.Run("crash-free", func(t *testing.T) {
		f := tokyoDay
		resp, err := h.CrashFree(ctx, fpCrashFree, api.CrashFreeRequest{Filter: f})
		if err != nil {
			t.Fatal(err)
		}
		// (1.2.0, 13): c2 c5; c2 crashed on 1.2.0 without build → 1/2.
		// (1.2.0, 12): c1–c4 (the crash without user.id is not a person);
		//   c1 (build match) + c2 (version match) → 2/4; crash events 2.
		// (1.2.0, ""): c2's own crash row → 1/1.
		// (1.1.0, 9): c6 c7, c6 crashed → 1/2.
		var got []string
		for _, r := range resp.Rows {
			got = append(got, fmt.Sprintf("%s+%s %s %d/%d %.2f %d", r.AppVersion, r.Build, r.Release, r.CrashedUsers, r.Users, *r.CrashFreeRate, r.CrashEvents))
		}
		want := []string{
			"1.2.0+13  1/2 0.50 0",
			"1.2.0+12 com.demo@1.2.0+12 2/4 0.50 2",
			"1.2.0+ com.demo@1.2.0 1/1 0.00 1",
			"1.1.0+9 com.demo@1.1.0+9 1/2 0.50 1",
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("crash-free\n got %q\nwant %q", got, want)
		}
		// Current period (11-10): 7 distinct users (c1..c7), 3 crashed (c1, c2, c6), 4 crash events → 4/7.
		// Previous period (11-09): 4 distinct users (p1..p4), 1 crashed (p1), 1 crash event → 0.75.
		if resp.Current == nil || resp.Current.Users != 7 || resp.Current.CrashedUsers != 3 || resp.Current.CrashEvents != 4 || resp.Current.CrashFreeRate == nil {
			t.Fatalf("current period: %+v", resp.Current)
		}
		if resp.Previous == nil || resp.Previous.Users != 4 || resp.Previous.CrashedUsers != 1 || resp.Previous.CrashFreeRate == nil || *resp.Previous.CrashFreeRate != 0.75 {
			t.Fatalf("previous period: %+v", resp.Previous)
		}
		if resp.Interval != api.IntervalDay || len(resp.BucketsMs) != 1 || len(resp.Rates) != 1 || resp.Rates[0] == nil || *resp.Rates[0] != *resp.Current.CrashFreeRate {
			t.Errorf("series: iv=%s buckets=%v rates=%v", resp.Interval, resp.BucketsMs, resp.Rates)
		}
		// Two-day range (11-09 .. 11-11): bucket 0 = 0.75, bucket 1 = 4/7.
		twoDays := api.Filter{Project: "p", FromMs: at("2026-11-09T00:00:00+09:00").UnixMilli(), ToMs: at("2026-11-11T00:00:00+09:00").UnixMilli()}
		r2, err := h.CrashFree(ctx, fpCrashFree, api.CrashFreeRequest{Filter: twoDays, Interval: api.IntervalDay})
		if err != nil {
			t.Fatal(err)
		}
		if len(r2.Rates) != 2 || r2.Rates[0] == nil || *r2.Rates[0] != 0.75 || r2.Rates[1] == nil || *r2.Rates[1] != 4.0/7.0 {
			t.Errorf("2-day rates: %+v", r2.Rates)
		}
		// Weekly bucket covers both days (2026-11-09 is Monday): 11 users, 4 crashed → 7/11.
		rw, err := h.CrashFree(ctx, fpCrashFree, api.CrashFreeRequest{Filter: twoDays, Interval: api.IntervalWeek})
		if err != nil {
			t.Fatal(err)
		}
		if rw.Interval != api.IntervalWeek || len(rw.Rates) != 1 || rw.Rates[0] == nil || *rw.Rates[0] != 7.0/11.0 {
			t.Errorf("weekly rates: iv=%s rates=%+v", rw.Interval, rw.Rates)
		}
		resp, err = h.CrashFree(ctx, fpCrashFree, api.CrashFreeRequest{Filter: f, UnhandledOnly: true, Limit: 1})
		if err != nil || len(resp.Rows) != 1 || resp.Rows[0].Build != "12" || resp.Rows[0].CrashedUsers != 1 {
			t.Errorf("unhandled only, limit 1: %+v %v", resp, err)
		}
		if resp.Current == nil || resp.Current.CrashedUsers != 1 || resp.Current.CrashEvents != 2 {
			t.Errorf("unhandled current: %+v", resp.Current)
		}
		m, err := CrashFreeByRelease(ctx, conn, fpCrashFree, f.FromMs, f.ToMs)
		if err != nil {
			t.Fatal(err)
		}
		// "1.2.0" aggregates all builds: c1–c5, crashed c1 c2 → 3/5 crash-free.
		if r := m[ReleaseKey("com.demo@1.2.0")]; r.Users != 5 || r.CrashedUsers != 2 || *r.CrashFreeRate != 0.6 {
			t.Errorf("1.2.0: %+v", r)
		}
		if r := m[ReleaseKey("com.demo@1.2.0+12")]; r.Users != 4 || r.CrashedUsers != 2 {
			t.Errorf("1.2.0+12: %+v", r)
		}
	})
}

// pgProject makes a project in a fresh Postgres and returns its id.
func pgProject(t *testing.T) (*pgxpool.Pool, *auth.Service, int64) {
	t.Helper()
	ctx := context.Background()
	pool := testutil.PG(t)
	if err := pg.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(pool, auth.Options{})
	if err := svc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := svc.CreateProject(ctx, auth.ServerActor, api.ProjectCreate{Slug: "demo", Name: "Demo", ShortPrefix: "DEMO"})
	if err != nil {
		t.Fatal(err)
	}
	return pool, svc, p.ID
}

const crashEventID = "fc6d8c0c43fc4630ad850ee518f1b9d0"

func insertCrash(t *testing.T, pool *pgxpool.Pool, project int64, ts time.Time, user string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `SELECT hachi_ensure_crash_event_partitions($1, $1)`, ts); err != nil {
		t.Fatal(err)
	}
	var issue int64
	if err := pool.QueryRow(ctx, `INSERT INTO issues (project_id, short_number, title, first_seen, last_seen) VALUES ($1, 26, 'StateError: closed', $2, $2) RETURNING id`,
		project, ts).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO crash_events (project_id, event_id, ts, issue_id, release, environment, level, distinct_id, payload)
		VALUES ($1, $2, $3, $4, 'com.demo@1.2.0+12', 'production', 'fatal', $5, '{}')`, project, crashEventID, ts, issue, user); err != nil {
		t.Fatal(err)
	}
}

func TestPersonsAndTimeline(t *testing.T) {
	ctx := context.Background()
	pool, _, pid := pgProject(t)
	conn := migrated(t)
	crashTS := at("2026-11-10T03:00:00Z")
	insertCrash(t, pool, pid, crashTS, "u1")
	excID := crash.ExceptionID(crashEventID)
	insertP(t, conn, pid, []pev{
		{ts: "2026-11-10T01:00:00Z", name: "app_open", user: "a1"},
		{ts: "2026-11-10T02:00:00Z", name: "app_open", user: "u1"},
		{ts: "2026-11-10T03:00:00Z", name: "$exception", user: "u1", id: excID,
			props: `{"event_id":"` + crashEventID + `","issue_id":26,"short_id":"DEMO-26","level":"fatal","release":"com.demo@1.2.0+12"}`},
		{ts: "2026-11-10T03:00:00Z", name: "export_done", user: "u1", id: "00000000-0000-4000-8000-000000000001"},
		{ts: "2026-11-10T04:00:00Z", name: "app_open", user: "u3"},
		{ts: "2026-11-10T05:00:00Z", name: "app_open", user: "anon2"},
		{ts: "2026-11-11T05:00:00Z", name: "app_open", user: "u9"}, // outside the range
	})
	aliases(t, conn, pid, map[string]string{"a1": "u1"})
	profiles(t, conn, pid, map[string]string{"u1": `{"plan":"pro"}`, "a1": `{"source":"ad"}`, "u3": `{"plan":"free"}`})
	if err := ch.ReloadAliases(ctx, conn); err != nil {
		t.Fatal(err)
	}
	h := New(Options{CH: conn, PG: pool, User: "hachi"})
	f := api.Filter{Project: "demo", FromMs: at("2026-11-10T00:00:00Z").UnixMilli(), ToMs: at("2026-11-11T00:00:00Z").UnixMilli()}

	t.Run("persons", func(t *testing.T) {
		list := func(req api.PersonsRequest) (string, *api.PersonsResponse) {
			t.Helper()
			req.Filter = f
			resp, err := h.Persons(ctx, pid, req)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, p := range resp.Persons {
				ids = append(ids, fmt.Sprintf("%s/%v/%d/%s", p.DistinctID, p.Identified, p.EventCount, strings.Join(p.Aliases, ",")))
			}
			return strings.Join(ids, " "), resp
		}
		// a1 is u1; anon2 is anonymous (no profile); u1 has 3 events (no $exception).
		got, resp := list(api.PersonsRequest{})
		if got != "anon2/false/1/ u3/true/1/ u1/true/3/a1" {
			t.Errorf("list: %s", got)
		}
		if p := resp.Persons[2]; p.FirstSeenMs != at("2026-11-10T01:00:00Z").UnixMilli() || p.LastSeenMs != crashTS.UnixMilli() || string(p.Props["plan"]) != `"pro"` {
			t.Errorf("u1: %+v", p)
		}
		if got, _ := list(api.PersonsRequest{Search: "a1"}); got != "u1/true/3/a1" {
			t.Errorf("search alias: %s", got)
		}
		if got, _ := list(api.PersonsRequest{Search: "u"}); got != "u3/true/1/ u1/true/3/a1" {
			t.Errorf("search prefix: %s", got)
		}
		if got, _ := list(api.PersonsRequest{Event: "export_done"}); got != "u1/true/3/a1" {
			t.Errorf("did event: %s", got)
		}
		ff := f
		ff.Where = []api.Condition{cond(api.PropPerson, "plan", api.OpEq, "pro")}
		resp, err := h.Persons(ctx, pid, api.PersonsRequest{Filter: ff})
		if err != nil || len(resp.Persons) != 1 || resp.Persons[0].DistinctID != "u1" {
			t.Errorf("plan = pro: %+v %v", resp, err)
		}
		// Paging, 2 per page.
		got, resp = list(api.PersonsRequest{Limit: 2})
		if got != "anon2/false/1/ u3/true/1/" || resp.NextCursor == "" {
			t.Fatalf("page 1: %s %q", got, resp.NextCursor)
		}
		if got, resp = list(api.PersonsRequest{Limit: 2, Cursor: resp.NextCursor}); got != "u1/true/3/a1" || resp.NextCursor != "" {
			t.Errorf("page 2: %s %q", got, resp.NextCursor)
		}
	})

	t.Run("person", func(t *testing.T) {
		p, err := h.Person(ctx, pid, "a1") // an alias resolves to the person
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(p)
		want := fmt.Sprintf(`{"distinct_id":"u1","aliases":["a1"],"identified":true,"props":{"plan":"pro"},"first_seen_ms":%d,"last_seen_ms":%d,"event_count":3,"crash_count":1,"alias_props":{"a1":{"source":"ad"}}}`,
			at("2026-11-10T01:00:00Z").UnixMilli(), crashTS.UnixMilli())
		if string(b) != want {
			t.Errorf("person\n got %s\nwant %s", b, want)
		}
		if p, err := h.Person(ctx, pid, "anon2"); err != nil || p.Identified || p.EventCount != 1 {
			t.Errorf("anonymous: %+v %v", p, err)
		}
		if _, err := h.Person(ctx, pid, "nobody"); !isCode(err, api.CodeNotFound) {
			t.Errorf("unknown: %v", err)
		}
	})

	t.Run("timeline", func(t *testing.T) {
		req := api.TimelineRequest{Project: "demo", FromMs: f.FromMs, ToMs: f.ToMs}
		resp, err := h.Timeline(ctx, pid, "u1", req)
		if err != nil {
			t.Fatal(err)
		}
		// 03:00 crash and export_done share the millisecond: event_id desc puts
		// the crash mirror (excID) first only if it sorts higher; check the
		// order against ClickHouse's UUID order instead of assuming.
		var kinds []string
		for _, it := range resp.Items {
			k := string(it.Kind)
			if it.Crash != nil {
				k += ":" + it.Crash.ShortID + ":" + it.Crash.Title + ":" + string(it.Crash.Level)
			} else {
				k += ":" + it.Event.Name + ":" + it.Event.DistinctID
			}
			kinds = append(kinds, k)
		}
		got := strings.Join(kinds, " ")
		crashItem := "crash:DEMO-26:StateError: closed:fatal"
		if !strings.Contains(got, crashItem) || !strings.HasSuffix(got, "event:app_open:u1 event:app_open:a1") || len(kinds) != 4 || resp.Partial {
			t.Errorf("timeline: %s (partial %v)", got, resp.Partial)
		}
		// One item per page walks the same 4 items, same order, across the
		// shared millisecond.
		var walked []string
		req.Limit = 1
		for i := 0; i < 6; i++ {
			page, err := h.Timeline(ctx, pid, "u1", req)
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range page.Items {
				walked = append(walked, string(it.Kind))
			}
			if page.NextCursor == "" {
				break
			}
			req.Cursor = page.NextCursor
		}
		if len(walked) != 4 {
			t.Errorf("paged %v", walked)
		}
		if resp.Person.DistinctID != "u1" || resp.Person.CrashCount != 1 {
			t.Errorf("person %+v", resp.Person)
		}
	})

	t.Run("partial without clickhouse", func(t *testing.T) {
		down, err := clickhouse.Open(&clickhouse.Options{Addr: []string{"127.0.0.1:1"}, DialTimeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		hd := New(Options{CH: down, PG: pool})
		resp, err := hd.Timeline(ctx, pid, "u1", api.TimelineRequest{Project: "demo", FromMs: f.FromMs, ToMs: f.ToMs})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.Partial || len(resp.Items) != 1 || resp.Items[0].Crash.ShortID != "DEMO-26" || resp.Items[0].TS != crashTS.UnixMilli() {
			t.Fatalf("partial: %+v", resp)
		}
		// Page 2 after the only crash is empty.
		resp, err = hd.Timeline(ctx, pid, "u1", api.TimelineRequest{Project: "demo", FromMs: f.FromMs, ToMs: f.ToMs, Limit: 1})
		if err != nil || resp.NextCursor != api.EncodeCursor(crashTS.UnixMilli(), excID) {
			t.Fatalf("cursor: %+v %v", resp, err)
		}
		resp, err = hd.Timeline(ctx, pid, "u1", api.TimelineRequest{Project: "demo", FromMs: f.FromMs, ToMs: f.ToMs, Limit: 1, Cursor: resp.NextCursor})
		if err != nil || len(resp.Items) != 0 {
			t.Errorf("after cursor: %+v %v", resp, err)
		}
		if _, err := hd.Funnel(ctx, pid, api.FunnelRequest{Filter: f, Steps: []api.FunnelStep{{Event: "a"}, {Event: "b"}}}); !isCode(err, api.CodeUnavailable) {
			t.Errorf("funnel without clickhouse: %v", err)
		}
	})
}

func isCode(err error, c api.ErrorCode) bool {
	ae, ok := err.(*api.Error)
	return ok && ae.Code == c
}
