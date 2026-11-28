package filterbar

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func cond(kind api.PropKind, name string, op api.Op, v any) api.Condition {
	c := api.Condition{Prop: api.PropRef{Kind: kind, Name: name}, Op: op}
	if v != nil {
		c.Value = api.JSONValue(v)
	}
	return c
}

func TestParseProp(t *testing.T) {
	cases := map[string]api.PropRef{
		"platform":       {Kind: api.PropColumn, Name: "platform"},
		" app_version ":  {Kind: api.PropColumn, Name: "app_version"},
		"person:plan":    {Kind: api.PropPerson, Name: "plan"},
		"event:platform": {Kind: api.PropEvent, Name: "platform"},
		"screen":         {Kind: api.PropEvent, Name: "screen"},
		"utm.source":     {Kind: api.PropEvent, Name: "utm.source"},
		"":               {},
	}
	for in, want := range cases {
		if got := ParseProp(in); got != want {
			t.Errorf("ParseProp(%q) = %+v, want %+v", in, got, want)
		}
		if want.Name != "" {
			if back := ParseProp(PropText(want)); back != want {
				t.Errorf("PropText round trip of %+v: %+v", want, back)
			}
		}
	}
}

func TestParseValue(t *testing.T) {
	num := []api.ValueType{api.ValueNumber}
	str := []api.ValueType{api.ValueString}
	boo := []api.ValueType{api.ValueBool}
	cases := []struct {
		text  string
		kind  api.PropKind
		types []api.ValueType
		want  string // JSON
	}{
		{"5", api.PropEvent, nil, `5`},
		{"5", api.PropEvent, num, `5`},
		{"5", api.PropEvent, str, `"5"`},
		{"5", api.PropColumn, nil, `"5"`},
		{"1.5.1", api.PropEvent, nil, `"1.5.1"`},
		{"true", api.PropEvent, nil, `true`},
		{"true", api.PropPerson, boo, `true`},
		{"true", api.PropEvent, str, `"true"`},
		{`"5"`, api.PropEvent, nil, `"5"`},
		{"pro", api.PropPerson, nil, `"pro"`},
		{"12345678901234567890", api.PropEvent, num, `12345678901234567890`},
		{"abc", api.PropEvent, num, `"abc"`},
		{"1", api.PropEvent, []api.ValueType{api.ValueNumber, api.ValueString}, `"1"`},
	}
	for _, c := range cases {
		got := string(api.JSONValue(ParseValue(c.text, c.kind, c.types)))
		if got != c.want {
			t.Errorf("ParseValue(%q, %s, %v) = %s, want %s", c.text, c.kind, c.types, got, c.want)
		}
	}
}

func TestConditions(t *testing.T) {
	s := State{Rows: []Row{
		{Prop: "platform", Op: api.OpEq, Value: "ios"},
		{Prop: "person:plan", Op: api.OpEq, Value: "pro"},
		{Prop: "duration_ms", Op: api.OpGt, Value: "1000"},
		{Prop: "app_version", Op: api.OpIn, Value: `1.5.1, 1.6.0 ,`},
		{Prop: "tag", Op: api.OpNotIn, Value: `"a,b", c`, Types: []api.ValueType{api.ValueString}},
		{Prop: "screen", Op: api.OpContains, Value: "home"},
		{Prop: "vip", Op: api.OpIsSet, Value: "ignored"},
		{Prop: "", Op: api.OpEq, Value: "x"},         // no property yet
		{Prop: "country", Op: api.OpEq, Value: "  "}, // no value yet
		{Prop: "person:$internal", Op: api.OpIsNotSet},
	}}
	want := []api.Condition{
		cond(api.PropColumn, "platform", api.OpEq, "ios"),
		cond(api.PropPerson, "plan", api.OpEq, "pro"),
		cond(api.PropEvent, "duration_ms", api.OpGt, json.Number("1000")),
		cond(api.PropColumn, "app_version", api.OpIn, []string{"1.5.1", "1.6.0"}),
		cond(api.PropEvent, "tag", api.OpNotIn, []string{"a,b", "c"}),
		cond(api.PropEvent, "screen", api.OpContains, "home"),
		cond(api.PropEvent, "vip", api.OpIsSet, nil),
		cond(api.PropPerson, "$internal", api.OpIsNotSet, nil),
	}
	got := s.Conditions()
	if !reflect.DeepEqual(got, want) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		t.Errorf("Conditions\n got %s\nwant %s", gb, wb)
	}
	f := s.Filter("demo", 1, 2, "Asia/Tokyo")
	if f.Project != "demo" || f.FromMs != 1 || f.ToMs != 2 || f.TZ != "Asia/Tokyo" || len(f.Where) != len(want) {
		t.Errorf("Filter %+v", f)
	}
	for i, c := range f.Where {
		if err := (api.Filter{Project: "p", FromMs: 1, ToMs: 2, Where: []api.Condition{c}}).Validate(); err != nil {
			t.Errorf("where[%d] does not validate: %v", i, err)
		}
	}
}

// A filter shown in the bar gives the same filter back.
func TestFilterRoundTrip(t *testing.T) {
	f := api.Filter{
		Project: "demo", FromMs: 10, ToMs: 20, TZ: "UTC", Environment: "staging", IncludeInternal: true,
		Where: []api.Condition{
			cond(api.PropColumn, "platform", api.OpEq, "ios"),
			cond(api.PropColumn, "app_version", api.OpGte, "1.5.1"),
			cond(api.PropPerson, "plan", api.OpNeq, "pro"),
			cond(api.PropEvent, "count", api.OpLt, json.Number("12.5")),
			cond(api.PropEvent, "code", api.OpEq, "404"), // a string that reads as a number
			cond(api.PropEvent, "flag", api.OpEq, "true"),
			cond(api.PropEvent, "ok", api.OpEq, false),
			cond(api.PropEvent, "tags", api.OpIn, []any{"a,b", "c", json.Number("3")}),
			cond(api.PropEvent, "platform", api.OpContains, "o,s"),
			cond(api.PropPerson, "email", api.OpIsSet, nil),
			cond(api.PropEvent, "quoted", api.OpEq, `"x"`),
		},
	}
	s := FromFilter(f)
	back := s.Filter(f.Project, f.FromMs, f.ToMs, f.TZ)
	gb, _ := json.Marshal(back)
	wb, _ := json.Marshal(f)
	if string(gb) != string(wb) {
		t.Errorf("round trip\n got %s\nwant %s\nrows %+v", gb, wb, s.Rows)
	}
	if s.Rows[3].Prop != "count" || s.Rows[4].Value != `"404"` || s.Rows[8].Prop != "event:platform" {
		t.Errorf("rows as shown: %+v", s.Rows)
	}
}

func TestKeyAndClone(t *testing.T) {
	a := State{Rows: []Row{{Prop: "platform", Op: api.OpEq, Value: "ios"}}}
	b := a.Clone()
	b.Rows[0].Value = "android"
	if a.Rows[0].Value != "ios" {
		t.Error("Clone shares rows")
	}
	if a.Key() == b.Key() {
		t.Error("Key does not change with a value")
	}
	// A row still being typed does not change the query.
	c := a.Clone()
	c.Rows = append(c.Rows, Row{Prop: "country", Op: api.OpEq})
	if c.Key() != a.Key() {
		t.Error("an incomplete row changed the key")
	}
}

func TestDebounced(t *testing.T) {
	d := Debounced[string]{Delay: 400 * time.Millisecond}
	t0 := time.Unix(1000, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	if v, w := d.Set(at(0), "a", "A"); v != "A" || w != 0 {
		t.Fatalf("first value lands at once: %q %v", v, w)
	}
	if v, w := d.Set(at(10), "b", "B"); v != "A" || w != 400*time.Millisecond {
		t.Fatalf("new value waits: %q %v", v, w)
	}
	if !d.Pending() {
		t.Error("not pending")
	}
	// Typing again restarts the wait.
	if v, w := d.Set(at(300), "bc", "BC"); v != "A" || w != 400*time.Millisecond {
		t.Fatalf("typing again: %q %v", v, w)
	}
	if v, w := d.Set(at(650), "bc", "BC"); v != "A" || w != 50*time.Millisecond {
		t.Fatalf("still waiting: %q %v", v, w)
	}
	if v, w := d.Set(at(700), "bc", "BC"); v != "BC" || w != 0 || d.Key() != "bc" || d.Pending() {
		t.Fatalf("landed: %q %v", v, w)
	}
	// Back to what landed: nothing waits.
	d.Set(at(800), "x", "X")
	if v, w := d.Set(at(900), "bc", "BC"); v != "BC" || w != 0 || d.Pending() {
		t.Fatalf("back to the landed value: %q %v pending %v", v, w, d.Pending())
	}
}
