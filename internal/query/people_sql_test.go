package query

import (
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

// Golden SQL of the M4-1 queries: main parameter combinations plus the
// injection attempts that must stay parameters.

const injection = "x'); DROP TABLE events; --\\t`"

func TestFunnelGolden(t *testing.T) {
	var out section
	base := api.FunnelRequest{Filter: flt(), Steps: []api.FunnelStep{{Event: "app_open"}, {Event: "export_start"}, {Event: "export_done"}}}
	pl, err := planFunnel(base, 7)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := pl.mainStmt(nil)
	out.add("3 steps, default window", st)

	r := base
	r.Filter = flt(cond(api.PropColumn, "platform", api.OpEq, "ios"), cond(api.PropPerson, "plan", api.OpEq, injection))
	r.Filter.Environment = "production"
	r.Steps = []api.FunnelStep{{Event: injection}, {Event: "export_done", Where: []api.Condition{cond(api.PropEvent, "duration_ms", api.OpLt, 60000)}}}
	r.WindowMs = 86400000
	r.Breakdown = &api.PropRef{Kind: api.PropEvent, Name: "plan"}
	r.Limit = 3
	pl, err = planFunnel(r, 7)
	if err != nil {
		t.Fatal(err)
	}
	pl.noInternal = true
	top, _ := pl.topStmt()
	out.add("breakdown/top (filters, step where, injection, internal excluded)", top)
	main, _ := pl.mainStmt([]string{"pro", injection})
	out.add("breakdown/main", main)

	r.Breakdown = &api.PropRef{Kind: api.PropPerson, Name: "plan"}
	pl, _ = planFunnel(r, 7)
	main, _ = pl.mainStmt([]string{"pro"})
	out.add("person breakdown", main)
	golden(t, "funnel", out.b.String())

	bad := map[string]api.FunnelRequest{
		"one step":   {Filter: flt(), Steps: []api.FunnelStep{{Event: "a"}}},
		"11 steps":   {Filter: flt(), Steps: make([]api.FunnelStep, 11)},
		"empty step": {Filter: flt(), Steps: []api.FunnelStep{{Event: "a"}, {}}},
		"window":     {Filter: flt(), Steps: base.Steps, WindowMs: -1},
		"limit":      {Filter: flt(), Steps: base.Steps, Limit: 51},
		"bad prop":   {Filter: flt(), Steps: base.Steps, Breakdown: &api.PropRef{Kind: api.PropPerson, Name: "a`b"}},
		"bad where":  {Filter: flt(), Steps: []api.FunnelStep{{Event: "a", Where: []api.Condition{cond(api.PropEvent, "x;y", api.OpEq, 1)}}, {Event: "b"}}},
	}
	for name, req := range bad {
		if _, err := planFunnel(req, 7); err == nil || err.Code != api.CodeInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRetentionGolden(t *testing.T) {
	var out section
	now := time.UnixMilli(tTo)
	for _, iv := range []api.Interval{api.IntervalDay, api.IntervalWeek} {
		pl, err := planRetention(api.RetentionRequest{Filter: flt(), StartEvent: "app_open", Interval: iv}, 7, now)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := pl.stmt()
		out.add(string(iv)+", return = any event", st)
	}
	f := flt(cond(api.PropPerson, "plan", api.OpIn, []string{"pro", injection}))
	f.TZ, f.Environment = "UTC", "staging"
	pl, err := planRetention(api.RetentionRequest{Filter: f, StartEvent: injection, ReturnEvent: "export_done", Interval: api.IntervalDay, Periods: 3}, 7, now)
	if err != nil {
		t.Fatal(err)
	}
	pl.noInternal = true
	st, _ := pl.stmt()
	out.add("return event, filters, injection, internal excluded", st)
	golden(t, "retention", out.b.String())

	for name, req := range map[string]api.RetentionRequest{
		"no start":  {Filter: flt(), Interval: api.IntervalDay},
		"month":     {Filter: flt(), StartEvent: "a", Interval: api.IntervalMonth},
		"periods":   {Filter: flt(), StartEvent: "a", Interval: api.IntervalDay, Periods: 61},
		"bad tz":    {Filter: api.Filter{Project: "p", FromMs: tFrom, ToMs: tTo, TZ: "Mars/Base"}, StartEvent: "a", Interval: api.IntervalDay},
		"long name": {Filter: flt(), StartEvent: strings.Repeat("a", 201), Interval: api.IntervalDay},
	} {
		if _, err := planRetention(req, 7, now); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestRetentionAssemble(t *testing.T) {
	// Days 0..6 of the Tokyo week; now is in day 4, so cohorts 0–4 exist and
	// cohort i has min(periods + 1, 5 − i) cells.
	day := int64(24 * time.Hour / time.Millisecond)
	now := time.UnixMilli(tFrom + 4*day + 3600_000)
	pl, err := planRetention(api.RetentionRequest{Filter: flt(), StartEvent: "a", Interval: api.IntervalDay, Periods: 2}, 7, now)
	if err != nil {
		t.Fatal(err)
	}
	b := func(i int) int64 { return tFrom + int64(i)*day }
	resp, aerr := pl.assemble([]retentionRow{
		{Kind: 0, C: b(0), N: 10}, {Kind: 1, C: b(0), RB: b(0), N: 10}, {Kind: 1, C: b(0), RB: b(1), N: 4}, {Kind: 1, C: b(0), RB: b(2), N: 3}, {Kind: 1, C: b(0), RB: b(5), N: 9}, // b(5) is past periods: dropped
		{Kind: 0, C: b(3), N: 2}, {Kind: 1, C: b(3), RB: b(4), N: 1},
	})
	if aerr != nil {
		t.Fatal(aerr)
	}
	got := ""
	for _, c := range resp.Cohorts {
		got += itoa(int((c.StartMs-tFrom)/day)) + ":" + itoa(int(c.Users)) + "/" + strings.Trim(strings.Join(strings.Fields(strings.Trim(fmtInts(c.Retained), "[]")), ","), ",") + " "
	}
	if want := "0:10/10,4,3 1:0/0,0,0 2:0/0,0,0 3:2/0,1 4:0/0 "; got != want {
		t.Errorf("cohorts %q, want %q", got, want)
	}
	if _, aerr := pl.assemble([]retentionRow{{Kind: 0, C: 12345, N: 1}}); aerr == nil {
		t.Error("foreign bucket accepted")
	}
}

func fmtInts(v []int64) string {
	s := make([]string, len(v))
	for i, x := range v {
		s[i] = itoa(int(x))
	}
	return "[" + strings.Join(s, " ") + "]"
}

func TestPersonsGolden(t *testing.T) {
	var out section
	pl, err := planPersons(api.PersonsRequest{Filter: flt()}, 7)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := pl.listStmt()
	out.add("list, defaults", st)
	pl, err = planPersons(api.PersonsRequest{Filter: flt(cond(api.PropPerson, "plan", api.OpEq, "pro")), Search: injection, Event: injection,
		Cursor: "1794200000000_u_1'x", Limit: 2}, 7)
	if err != nil {
		t.Fatal(err)
	}
	pl.noInternal = true
	st, _ = pl.listStmt()
	out.add("list, person filter + search + event + cursor + injection", st)
	out.add("profiles", profilesStmt(7, []string{"u1", injection}))
	out.add("aliases of", aliasesOfStmt(7, []string{"u1"}))
	out.add("resolve", resolveStmt(7, injection))
	out.add("stats", statsStmt(7, []string{"u1", "a1"}))
	golden(t, "persons", out.b.String())
	for _, req := range []api.PersonsRequest{{Filter: flt(), Cursor: "nope"}, {Filter: flt(), Limit: 1001}, {Filter: flt(), Search: strings.Repeat("x", 1025)}} {
		if _, err := planPersons(req, 7); err == nil {
			t.Errorf("accepted %+v", req)
		}
	}
}

func TestCrashFreeGolden(t *testing.T) {
	var out section
	pl, err := planCrashFree(api.CrashFreeRequest{Filter: flt()}, 7)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := pl.stmt()
	out.add("defaults", st)
	f := flt(cond(api.PropColumn, "platform", api.OpEq, injection))
	f.Environment = "production"
	pl, _ = planCrashFree(api.CrashFreeRequest{Filter: f, UnhandledOnly: true, Limit: 3}, 7)
	pl.noInternal, pl.versionOnly = true, true
	st, _ = pl.stmt()
	out.add("unhandled only, filter, internal excluded, by version only", st)
	ps, _ := pl.periodStmt()
	out.add("periods (unhandled, internal excluded)", ps)
	ss, _ := pl.seriesStmt()
	out.add("series day (unhandled, internal excluded)", ss)
	plw, err := planCrashFree(api.CrashFreeRequest{Filter: flt(), Interval: api.IntervalWeek}, 7)
	if err != nil {
		t.Fatal(err)
	}
	ssw, _ := plw.seriesStmt()
	out.add("series week", ssw)
	golden(t, "crash_free", out.b.String())
	if _, err := planCrashFree(api.CrashFreeRequest{Filter: flt(), Limit: 1001}, 7); err == nil {
		t.Error("limit 1001 accepted")
	}
	if _, err := planCrashFree(api.CrashFreeRequest{Filter: flt(), Interval: api.IntervalHour}, 7); err == nil {
		t.Error("interval hour accepted")
	}
	// Default interval switches from day to week past 60 days.
	longF := api.Filter{Project: "p", FromMs: tFrom, ToMs: tFrom + 90*24*3600_000}
	if plLong, err := planCrashFree(api.CrashFreeRequest{Filter: longF}, 7); err != nil || plLong.interval != api.IntervalWeek {
		t.Errorf("90d default interval = %v, %v", plLong, err)
	}
}

func TestTrendsPersonBreakdownGolden(t *testing.T) {
	var out section
	req := api.TrendsRequest{Filter: flt(), Series: []api.TrendSeriesSpec{{Event: "app_open"}}, Measure: api.MeasureUniqueUsers,
		Interval: api.IntervalDay, Breakdown: &api.PropRef{Kind: api.PropPerson, Name: "plan"}}
	pl, err := planTrends(req, 7)
	if err != nil {
		t.Fatal(err)
	}
	if pl.fastEligible() {
		t.Error("person breakdown on the fast path")
	}
	pl.noInternal = true
	top, _ := pl.topStmt()
	out.add("person breakdown/top, internal excluded", top)
	main, _ := pl.mainStmt([][]string{{"pro"}})
	out.add("person breakdown/main", main)
	ev, err := planEvents(api.EventsRequest{Filter: flt()}, 7)
	if err != nil {
		t.Fatal(err)
	}
	ev.noInternal = true
	st, _ := ev.pageStmt(tFrom, tTo, 10, nil)
	out.add("events, internal excluded", st)
	out.add("has internal", hasInternalStmt(7))
	golden(t, "people_filters", out.b.String())
}

func TestReleaseKey(t *testing.T) {
	for in, want := range map[string]string{
		"com.demo@1.2.0+12": "1.2.0+12", "com.demo@1.2.0": "1.2.0", "1.2.0+12": "1.2.0+12", "": "", "com.demo@": "",
	} {
		if got := ReleaseKey(in); got != want {
			t.Errorf("ReleaseKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCrashFreeAssemble(t *testing.T) {
	pl := &crashFreePlan{limit: 2}
	resp := pl.assemble([]crashFreeRow{
		{Version: "1.2.0", Build: "12", Users: 4, Crashed: 1},
		{Version: "1.10.0", Build: "3", Users: 2, Crashed: 0},
		{Version: "1.1.0", Users: 1},
		{Version: "1.3.0", Users: 0, CrashCount: 2},
	})
	var got []string
	for _, r := range resp.Rows {
		got = append(got, r.AppVersion)
	}
	if strings.Join(got, ",") != "1.10.0,1.2.0" {
		t.Errorf("rows %v (top 2 by users, newest version first)", got)
	}
	if r := resp.Rows[1]; r.CrashFreeRate == nil || *r.CrashFreeRate != 0.75 {
		t.Errorf("rate %+v", r)
	}
	if r := (crashFreeRow{Version: "1"}).api(); r.CrashFreeRate != nil {
		t.Error("users = 0 must give a null rate")
	}
}

func TestTimelineRange(t *testing.T) {
	now := time.UnixMilli(1795000000000)
	from, to, err := timelineRange(api.TimelineRequest{}, now)
	if err != nil || to != now.UnixMilli()+600_000 || to-from != 7*86400000 {
		t.Errorf("defaults: %d %d %v", from, to, err)
	}
	if _, _, err := timelineRange(api.TimelineRequest{FromMs: 5, ToMs: 5}, now); err == nil {
		t.Error("empty range accepted")
	}
}
