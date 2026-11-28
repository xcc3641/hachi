package query

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

var update = flag.Bool("update", false, "rewrite testdata/*.golden")

// golden compares got with testdata/<name>.golden (go test -update rewrites).
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs from golden (go test -update to accept):\n%s", path, firstDiff(string(want), got))
	}
}

func firstDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(al) || i < len(bl); i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x != y {
			return "line " + itoa(i+1) + ":\n want " + x + "\n  got " + y
		}
	}
	return ""
}

// Tokyo week of 2026-11-09 (Mon) … 11-16.
const (
	tFrom = int64(1794150000000) // 2026-11-09T00:00+09:00
	tTo   = int64(1794754800000) // 2026-11-16T00:00+09:00
)

func flt(conds ...api.Condition) api.Filter {
	return api.Filter{Project: "p", FromMs: tFrom, ToMs: tTo, Where: conds}
}

func cond(kind api.PropKind, name string, op api.Op, v any) api.Condition {
	c := api.Condition{Prop: api.PropRef{Kind: kind, Name: name}, Op: op}
	if v != nil {
		c.Value = api.JSONValue(v)
	}
	return c
}

type section struct {
	b strings.Builder
}

func (s *section) add(name string, st Stmt) {
	s.b.WriteString("=== " + name + " ===\n")
	s.b.WriteString(st.String())
	s.b.WriteString("\n")
}

func TestTrendsGolden(t *testing.T) {
	var out section
	for _, m := range []api.Measure{api.MeasureCount, api.MeasureUniqueUsers, api.MeasurePerUser} {
		for _, iv := range []api.Interval{api.IntervalHour, api.IntervalDay, api.IntervalWeek, api.IntervalMonth} {
			req := api.TrendsRequest{Filter: flt(), Series: []api.TrendSeriesSpec{{Event: "app_open"}}, Measure: m, Interval: iv}
			pl, err := planTrends(req, 7)
			if err != nil {
				t.Fatal(err)
			}
			st, err := pl.mainStmt(make([][]string, 1))
			if err != nil {
				t.Fatal(err)
			}
			out.add(string(m)+"/"+string(iv), st)
		}
	}
	// Two series, environment, filter + series conditions, breakdown on an event property.
	req := api.TrendsRequest{
		Filter: func() api.Filter {
			f := flt(cond(api.PropColumn, "platform", api.OpEq, "ios"), cond(api.PropEvent, "plan", api.OpIn, []string{"pro", "trial"}))
			f.Environment, f.TZ = "production", "America/New_York"
			return f
		}(),
		Series: []api.TrendSeriesSpec{
			{Event: "export_done"},
			{Event: "app_open", Where: []api.Condition{cond(api.PropColumn, "app_version", api.OpGte, "1.5.0")}},
		},
		Measure: api.MeasureUniqueUsers, Interval: api.IntervalDay,
		Breakdown: &api.PropRef{Kind: api.PropEvent, Name: "utm.source"}, Limit: 3,
	}
	pl, err := planTrends(req, 7)
	if err != nil {
		t.Fatal(err)
	}
	top, err := pl.topStmt()
	if err != nil {
		t.Fatal(err)
	}
	out.add("breakdown/top", top)
	main, err := pl.mainStmt([][]string{{"google", "$not_set"}, {}})
	if err != nil {
		t.Fatal(err)
	}
	out.add("breakdown/main (series 1 has no data)", main)

	// Fast path: unique users of any event from daily_users.
	fr := api.TrendsRequest{
		Filter:    flt(cond(api.PropColumn, "platform", api.OpEq, "ios")),
		Series:    []api.TrendSeriesSpec{{}},
		Measure:   api.MeasureUniqueUsers,
		Interval:  api.IntervalDay,
		Breakdown: &api.PropRef{Kind: api.PropColumn, Name: "app_version"},
	}
	pl, err = planTrends(fr, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !pl.fastEligible() {
		t.Fatal("fast path not eligible")
	}
	pl.fast = true
	top, _ = pl.topStmt()
	out.add("fast/top", top)
	main, _ = pl.mainStmt([][]string{{"1.5.1"}})
	out.add("fast/main", main)
	golden(t, "trends", out.b.String())
}

// TestFilterGolden: every operator on every property kind.
func TestFilterGolden(t *testing.T) {
	cases := []struct {
		name string
		c    api.Condition
	}{
		{"event eq string", cond(api.PropEvent, "plan", api.OpEq, "pro")},
		{"event eq number", cond(api.PropEvent, "n", api.OpEq, 5)},
		{"event eq bool", cond(api.PropEvent, "vip", api.OpEq, true)},
		{"event neq string", cond(api.PropEvent, "plan", api.OpNeq, "pro")},
		{"event neq bool", cond(api.PropEvent, "vip", api.OpNeq, false)},
		{"event in strings", cond(api.PropEvent, "plan", api.OpIn, []string{"a", "b"})},
		{"event in numbers", cond(api.PropEvent, "n", api.OpIn, []float64{1, 2.5})},
		{"event not_in", cond(api.PropEvent, "plan", api.OpNotIn, []string{"a"})},
		{"event contains", cond(api.PropEvent, "plan", api.OpContains, "Pr")},
		{"event gt number", cond(api.PropEvent, "n", api.OpGt, 1)},
		{"event gte string", cond(api.PropEvent, "d", api.OpGte, "2026-01-01")},
		{"event lt", cond(api.PropEvent, "n", api.OpLt, 1e20)},
		{"event lte", cond(api.PropEvent, "n", api.OpLte, -3)},
		{"event is_set nested", cond(api.PropEvent, "utm.source", api.OpIsSet, nil)},
		{"event is_not_set", cond(api.PropEvent, "coupon", api.OpIsNotSet, nil)},
		{"column eq", cond(api.PropColumn, "platform", api.OpEq, "ios")},
		{"column eq number", cond(api.PropColumn, "build", api.OpEq, 27)},
		{"column neq", cond(api.PropColumn, "platform", api.OpNeq, "ios")},
		{"column in", cond(api.PropColumn, "country", api.OpIn, []string{"JP", "US"})},
		{"column not_in", cond(api.PropColumn, "locale", api.OpNotIn, []string{"ja_JP"})},
		{"column contains", cond(api.PropColumn, "device_model", api.OpContains, "iphone")},
		{"column gte version", cond(api.PropColumn, "app_version", api.OpGte, "1.5.0")},
		{"column lt text", cond(api.PropColumn, "sdk", api.OpLt, "hachi_flutter/1")},
		{"column is_set", cond(api.PropColumn, "environment", api.OpIsSet, nil)},
		{"column is_not_set", cond(api.PropColumn, "session_id", api.OpIsNotSet, nil)},
		{"source eq", cond(api.PropColumn, "source", api.OpEq, "web")},
		{"person eq", cond(api.PropPerson, "locale", api.OpEq, "ja")},
		{"person neq", cond(api.PropPerson, "locale", api.OpNeq, "ja")},
		{"person not_in", cond(api.PropPerson, "plan", api.OpNotIn, []string{"pro"})},
		{"person is_not_set", cond(api.PropPerson, "email", api.OpIsNotSet, nil)},
		{"person gt", cond(api.PropPerson, "age", api.OpGt, 30)},
	}
	var out strings.Builder
	for _, tc := range cases {
		b := newBinder()
		s, err := (&compiler{b: b}).cond(tc.c)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		out.WriteString("=== " + tc.name + " ===\n" + b.stmt(s).String() + "\n")
	}
	golden(t, "filters", out.String())
}

func TestFilterRejects(t *testing.T) {
	bad := []api.Condition{
		cond(api.PropEvent, "a`b", api.OpEq, "x"),
		cond(api.PropEvent, "a\\b", api.OpEq, "x"),
		cond(api.PropEvent, "a'b", api.OpEq, "x"),
		cond(api.PropEvent, "a;b", api.OpEq, "x"),
		cond(api.PropEvent, "a\x00b", api.OpEq, "x"),
		cond(api.PropEvent, "a\nb", api.OpEq, "x"),
		cond(api.PropEvent, ".a", api.OpEq, "x"),
		cond(api.PropEvent, "a..b", api.OpEq, "x"),
		cond(api.PropEvent, strings.Repeat("a", 201), api.OpEq, "x"),
		cond(api.PropEvent, string([]byte{0xff, 0xfe}), api.OpEq, "x"),
		cond(api.PropEvent, "vip", api.OpGt, true),
		cond(api.PropEvent, "vip", api.OpIn, []bool{true}),
		cond(api.PropEvent, "a", api.OpIn, []any{"x", 1}),
		cond(api.PropEvent, "a", api.OpIn, []string{}),
		cond(api.PropEvent, "a", api.OpContains, ""),
		cond(api.PropEvent, "a", api.OpEq, map[string]int{"x": 1}),
		cond(api.PropEvent, "a", api.OpIsSet, "x"),
		cond(api.PropColumn, "props", api.OpEq, "x"),
		cond(api.PropColumn, "name) OR (1", api.OpEq, "x"),
		{Prop: api.PropRef{Kind: api.PropEvent, Name: "a"}, Op: "eq; DROP"},
		{Prop: api.PropRef{Kind: "sql", Name: "a"}, Op: api.OpEq, Value: api.JSONValue("x")},
	}
	for _, c := range bad {
		if s, err := (&compiler{b: newBinder()}).cond(c); err == nil {
			t.Errorf("%+v accepted: %s", c, s)
		} else if err.Code != api.CodeInvalidRequest {
			t.Errorf("%+v: code %s", c, err.Code)
		}
	}
	// The rollup compiler only knows its four columns.
	if _, err := (&compiler{b: newBinder(), rollup: true}).cond(cond(api.PropColumn, "country", api.OpEq, "JP")); err == nil {
		t.Error("rollup accepted country")
	}
}

// TestInjection: hostile event names, values and breakdown names end up in
// parameters (never in SQL text) or are refused.
func TestInjection(t *testing.T) {
	hostile := []string{
		"x' OR 1=1 --", "x\"; DROP TABLE events; --", "x`) FROM system.users --", "x\\' OR 1", "x\x00y",
		"x /* c */ y", "x\nUNION ALL SELECT 1",
	}
	for _, h := range hostile {
		req := api.TrendsRequest{
			Filter:  flt(cond(api.PropEvent, "plan", api.OpEq, h), cond(api.PropColumn, "platform", api.OpIn, []string{h})),
			Series:  []api.TrendSeriesSpec{{Event: h, Where: []api.Condition{cond(api.PropEvent, "k", api.OpContains, h)}}},
			Measure: api.MeasureCount, Interval: api.IntervalDay,
		}
		req.Filter.Environment = h
		pl, err := planTrends(req, 1)
		if err != nil {
			t.Fatalf("%q: %v", h, err)
		}
		st, _ := pl.mainStmt(make([][]string, 1))
		if strings.Contains(st.SQL, h) {
			t.Errorf("%q leaked into SQL:\n%s", h, st.SQL)
		}
		found := 0
		for _, v := range st.Params {
			if v == escapeParam(h) {
				found++
			}
		}
		if found != 5 {
			t.Errorf("%q bound %d times, want 5", h, found)
		}
		ev := api.EventsRequest{Filter: req.Filter, Events: []string{h}, DistinctID: h}
		ep, err := planEvents(ev, 1)
		if err != nil {
			t.Fatal(err)
		}
		es, _ := ep.pageStmt(tFrom, tTo, 10, []string{h})
		if strings.Contains(es.SQL, h) || strings.Contains(ep.aliasStmt().SQL, h) {
			t.Errorf("%q leaked into events SQL", h)
		}
	}
	// Breakdown property names are checked like filter names.
	req := api.TrendsRequest{Filter: flt(), Series: []api.TrendSeriesSpec{{Event: "e"}}, Measure: api.MeasureCount,
		Interval: api.IntervalDay, Breakdown: &api.PropRef{Kind: api.PropEvent, Name: "a`), 1) --"}}
	if _, err := planTrends(req, 1); err == nil {
		t.Error("hostile breakdown name accepted")
	}
	if got := quoteIdent("a`b\\c"); got != "`a\\`b\\\\c`" {
		t.Errorf("quoteIdent = %s", got)
	}
	if got := escapeParam("a\\b\tc\x00'"); got != `a\\b\tc\0'` {
		t.Errorf("escapeParam = %q", got)
	}
}

func TestTrendsValidate(t *testing.T) {
	ok := api.TrendsRequest{Filter: flt(), Series: []api.TrendSeriesSpec{{Event: "e"}}, Measure: api.MeasureCount, Interval: api.IntervalDay}
	if _, err := planTrends(ok, 1); err != nil {
		t.Fatal(err)
	}
	mut := []func(r *api.TrendsRequest){
		func(r *api.TrendsRequest) { r.Measure = "sum" },
		func(r *api.TrendsRequest) { r.Interval = "minute" },
		func(r *api.TrendsRequest) { r.Series = nil },
		func(r *api.TrendsRequest) { r.Series = make([]api.TrendSeriesSpec, 11) },
		func(r *api.TrendsRequest) { r.Limit = 51 },
		func(r *api.TrendsRequest) { r.Filter.TZ = "Mars/Olympus" },
		func(r *api.TrendsRequest) { r.Filter.TZ = "Local" },
		func(r *api.TrendsRequest) { r.Filter.ToMs = r.Filter.FromMs + 401*24*3600*1000 },
		func(r *api.TrendsRequest) { r.Filter.FromMs = 1000 },
		func(r *api.TrendsRequest) {
			r.Interval = api.IntervalHour
			r.Filter.ToMs = r.Filter.FromMs + 60*24*3600*1000
		},
		func(r *api.TrendsRequest) { r.Breakdown = &api.PropRef{Kind: api.PropPerson, Name: "a`b"} }, // M4-1: person breakdown is supported; bad names are not
		func(r *api.TrendsRequest) { r.Filter.Project = "" },
	}
	for i, m := range mut {
		r := ok
		r.Filter = ok.Filter
		m(&r)
		if _, err := planTrends(r, 1); err == nil || err.Code != api.CodeInvalidRequest {
			t.Errorf("case %d: err = %v", i, err)
		}
	}
}

func TestFastEligible(t *testing.T) {
	base := func() api.TrendsRequest {
		return api.TrendsRequest{Filter: flt(), Series: []api.TrendSeriesSpec{{}}, Measure: api.MeasureUniqueUsers, Interval: api.IntervalDay}
	}
	check := func(name string, r api.TrendsRequest, want bool) {
		t.Helper()
		pl, err := planTrends(r, 1)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := pl.fastEligible(); got != want {
			t.Errorf("%s: eligible = %v, want %v", name, got, want)
		}
	}
	check("base", base(), true)
	r := base()
	r.Measure = api.MeasureCount
	check("count", r, false)
	r = base()
	r.Series[0].Event = "app_open"
	check("one event", r, false)
	r = base()
	r.Filter.Where = []api.Condition{cond(api.PropEvent, "plan", api.OpEq, "pro")}
	check("event prop", r, false)
	r = base()
	r.Filter.Where = []api.Condition{cond(api.PropColumn, "build", api.OpIn, []string{"1"})}
	r.Breakdown = &api.PropRef{Kind: api.PropColumn, Name: "app_version"}
	check("build filter + version breakdown", r, true)
	r = base()
	r.Breakdown = &api.PropRef{Kind: api.PropColumn, Name: "country"}
	check("country breakdown", r, false)
	r = base()
	r.Filter.Source = api.SourceWeb
	r.Breakdown = &api.PropRef{Kind: api.PropColumn, Name: api.ColumnSource}
	check("source filter + source breakdown", r, true)
	r = base()
	r.Filter.TZ = "Asia/Kolkata"
	r.Filter.FromMs, r.Filter.ToMs = tFrom-1800000, tTo-1800000
	check("half-hour tz", r, false)
	r = base()
	r.Filter.FromMs++
	check("unaligned from", r, false)
	r = base()
	r.Filter.TZ = "America/New_York"
	r.Filter.FromMs, r.Filter.ToMs = 1793678400000, 1794200400000 // 2026-10-31..11-06 across DST
	check("whole-hour DST tz", r, true)
}

func TestBuckets(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	kol, _ := time.LoadLocation("Asia/Kolkata")
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	ms := func(s string) int64 {
		tm, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return tm.UnixMilli()
	}
	cases := []struct {
		name     string
		from, to string
		iv       api.Interval
		loc      *time.Location
		want     []string
	}{
		{"ny days across DST end", "2026-10-31T00:00:00-04:00", "2026-11-03T00:00:00-05:00", api.IntervalDay, ny,
			[]string{"2026-10-31T04:00:00Z", "2026-11-01T04:00:00Z", "2026-11-02T05:00:00Z"}},
		{"ny hours over the repeated 1am", "2026-11-01T00:00:00-04:00", "2026-11-01T03:00:00-05:00", api.IntervalHour, ny,
			[]string{"2026-11-01T04:00:00Z", "2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z", "2026-11-01T07:00:00Z"}},
		{"kolkata hours start at :30 UTC", "2026-11-10T00:10:00Z", "2026-11-10T02:00:00Z", api.IntervalHour, kol,
			[]string{"2026-11-09T23:30:00Z", "2026-11-10T00:30:00Z", "2026-11-10T01:30:00Z"}},
		{"tokyo weeks start Monday", "2026-11-11T00:00:00+09:00", "2026-11-24T00:00:00+09:00", api.IntervalWeek, tokyo,
			[]string{"2026-11-08T15:00:00Z", "2026-11-15T15:00:00Z", "2026-11-22T15:00:00Z"}},
		{"tokyo months", "2026-10-15T00:00:00+09:00", "2026-12-01T00:00:00+09:00", api.IntervalMonth, tokyo,
			[]string{"2026-09-30T15:00:00Z", "2026-10-31T15:00:00Z"}},
		{"utc day", "2026-11-10T12:00:00Z", "2026-11-11T00:00:01Z", api.IntervalDay, time.UTC,
			[]string{"2026-11-10T00:00:00Z", "2026-11-11T00:00:00Z"}},
	}
	for _, tc := range cases {
		got, err := buckets(ms(tc.from), ms(tc.to), tc.iv, tc.loc)
		if err != nil {
			t.Fatal(err)
		}
		var gs []string
		for _, g := range got {
			gs = append(gs, time.UnixMilli(g).UTC().Format(time.RFC3339))
		}
		if strings.Join(gs, " ") != strings.Join(tc.want, " ") {
			t.Errorf("%s:\n got %v\nwant %v", tc.name, gs, tc.want)
		}
	}
}

func TestEventsSegmentsAndGolden(t *testing.T) {
	day := int64(24 * 3600 * 1000)
	req := api.EventsRequest{Filter: api.Filter{Project: "p", FromMs: tTo - 30*day, ToMs: tTo}}
	pl, err := planEvents(req, 3)
	if err != nil {
		t.Fatal(err)
	}
	segs := pl.segments()
	want := [][2]int64{{tTo - day, tTo}, {tTo - 5*day, tTo - day}, {tTo - 21*day, tTo - 5*day}, {tTo - 30*day, tTo - 21*day}}
	if len(segs) != len(want) {
		t.Fatalf("segments = %v", segs)
	}
	for i := range want {
		if segs[i] != want[i] {
			t.Errorf("segment %d = %v, want %v", i, segs[i], want[i])
		}
	}
	// A cursor moves the upper bound to just after the cursor's ms.
	req.Cursor = api.EncodeCursor(tTo-3*day, "0f8fad5b-d9cb-469f-a165-70867728950e")
	req.Events = []string{"app_open", "export_done"}
	req.DistinctID = "u1"
	req.Filter.Environment = "production"
	req.Filter.Where = []api.Condition{cond(api.PropEvent, "plan", api.OpEq, "pro")}
	req.Limit = 100
	pl, err = planEvents(req, 3)
	if err != nil {
		t.Fatal(err)
	}
	if s := pl.segments(); s[0] != [2]int64{tTo - 4*day + 1, tTo - 3*day + 1} {
		t.Errorf("cursor segment = %v", s[0])
	}
	var out section
	st, _ := pl.pageStmt(tTo-4*day, tTo-3*day+1, 100, []string{"$anon:1"})
	out.add("page with cursor, names, person, filter", st)
	out.add("aliases of the person", pl.aliasStmt())
	ns, _ := eventNamesStmt(3, api.EventNamesRequest{Project: "p", Search: "open", Limit: 20})
	out.add("event names", ns)
	ks, _ := propertyKeysStmt(3, api.PropertyKeysRequest{Project: "p", Kind: api.PropEvent, Event: "export_done", Search: "utm"})
	out.add("property keys", ks)
	ks, _ = propertyKeysStmt(3, api.PropertyKeysRequest{Project: "p"})
	out.add("property keys, both kinds", ks)
	golden(t, "events", out.b.String())

	for _, c := range []string{"nope", "12_notauuid", "x_0f8fad5b-d9cb-469f-a165-70867728950e"} {
		r := api.EventsRequest{Filter: req.Filter, Cursor: c}
		if _, err := planEvents(r, 3); err == nil {
			t.Errorf("cursor %q accepted", c)
		}
	}
	if _, err := planEvents(api.EventsRequest{Filter: req.Filter, Limit: 1001}, 3); err == nil {
		t.Error("limit 1001 accepted")
	}
}

func TestCheckSQL(t *testing.T) {
	ok := map[string]string{
		"SELECT 1":                             "SELECT 1",
		"  select 1 ;  ":                       "select 1",
		"WITH x AS (SELECT 1) SELECT * FROM x": "WITH x AS (SELECT 1) SELECT * FROM x",
		"(SELECT 1) UNION ALL (SELECT 2)":      "(SELECT 1) UNION ALL (SELECT 2)",
		"-- hi\nSELECT ';' AS a -- ;\n":        "-- hi\nSELECT ';' AS a -- ;",
		"/* a /* nested */ ; */ SHOW TABLES":   "/* a /* nested */ ; */ SHOW TABLES",
		"DESCRIBE events":                      "DESCRIBE events",
		"desc events":                          "desc events",
		"EXPLAIN SELECT 1":                     "EXPLAIN SELECT 1",
		"EXISTS TABLE events":                  "EXISTS TABLE events",
		"SELECT 'it''s; \\' ;' ; -- tail":      "SELECT 'it''s; \\' ;'",
		"SELECT `a;b` FROM t":                  "SELECT `a;b` FROM t",
	}
	for in, want := range ok {
		got, err := checkSQL(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
	forbidden := []string{
		"INSERT INTO events VALUES (1)", "DROP TABLE events", "SELECT 1; DROP TABLE events", "SELECT 1;SELECT 2",
		"ALTER TABLE events DELETE WHERE 1", "SYSTEM RELOAD DICTIONARIES", "SET readonly = 0", "OPTIMIZE TABLE events",
		"TRUNCATE events", "CREATE TABLE x (a Int8) ENGINE = Memory", "GRANT ALL ON *.* TO x", "KILL QUERY WHERE 1",
		"/* SELECT */ DELETE FROM events WHERE 1", "SELECT 1; 'x'", "USE system", "RENAME TABLE a TO b",
		"; SELECT 1", "1",
	}
	for _, in := range forbidden {
		if _, err := checkSQL(in); err == nil || err.Code != api.CodeForbidden {
			t.Errorf("%q: err = %v, want forbidden", in, err)
		}
	}
	for _, in := range []string{"", "  ", "-- only a comment", "SELECT 'open"} {
		if _, err := checkSQL(in); err == nil || err.Code == api.CodeForbidden {
			t.Errorf("%q: err = %v", in, err)
		}
	}
}
