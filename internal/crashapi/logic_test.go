package crashapi

import (
	"reflect"
	"testing"

	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/pkg/api"
)

// D11 both ways: stored status + substatus → contract, and every contract
// filter → the stored terms (unresolved includes regressed).
func TestStatusMapping(t *testing.T) {
	to := []struct {
		status    string
		regressed bool
		want      api.IssueStatus
	}{
		{"unresolved", false, api.StatusUnresolved},
		{"unresolved", true, api.StatusRegressed},
		{"resolved", false, api.StatusResolved},
		{"ignored", false, api.StatusIgnored},
	}
	for _, c := range to {
		if got := APIStatus(c.status, c.regressed); got != c.want {
			t.Errorf("APIStatus(%s,%v) = %s", c.status, c.regressed, got)
		}
	}
	from := []struct {
		in        string
		status    string
		regressed bool
	}{
		{"", "unresolved", false}, {"unresolved", "unresolved", false}, {"open", "unresolved", false},
		{"regressed", "unresolved", true}, {"resolved", "resolved", false}, {"ignored", "ignored", false},
		{"all", "", false}, {"ALL", "", false},
	}
	for _, c := range from {
		s, r, err := StatusFilter(c.in)
		if err != nil || s != c.status || r != c.regressed {
			t.Errorf("StatusFilter(%q) = %q %v %v", c.in, s, r, err)
		}
	}
	if _, _, err := StatusFilter("closed"); err == nil {
		t.Error("closed accepted")
	}
	// Round trip: what a filter selects maps back to the filter's status.
	for _, st := range []api.IssueStatus{api.StatusResolved, api.StatusIgnored, api.StatusRegressed} {
		s, r, _ := StatusFilter(string(st))
		if APIStatus(s, r) != st {
			t.Errorf("%s does not round-trip", st)
		}
	}
}

func TestParseRef(t *testing.T) {
	cases := map[string]IssueRef{
		"26":           {ID: 26},
		"CLIPAPP-26":   {Prefix: "CLIPAPP", Number: 26},
		"clipapp-26":   {Prefix: "CLIPAPP", Number: 26},
		" Demo2-3 ":    {Prefix: "DEMO2", Number: 3},
		"CRASH-DEMO-7": {Prefix: "CRASH-DEMO", Number: 7},
	}
	for in, want := range cases {
		got, ok := ParseRef(in)
		if !ok || got != want {
			t.Errorf("ParseRef(%q) = %+v %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "CLIPAPP", "CLIPAPP-", "-3", "CLIPAPP-0", "CLIPAPP-x", "0", "-1"} {
		if _, ok := ParseRef(bad); ok {
			t.Errorf("ParseRef(%q) accepted", bad)
		}
	}
}

func TestLevelsAndLimitsAndCursor(t *testing.T) {
	if got, _ := LevelsAtLeast(api.LevelWarning); !reflect.DeepEqual(got, []string{"warning", "error", "fatal"}) {
		t.Errorf("warning+: %v", got)
	}
	if got, _ := LevelsAtLeast(""); got != nil {
		t.Errorf("empty level: %v", got)
	}
	if _, err := LevelsAtLeast("critical"); err == nil {
		t.Error("critical accepted")
	}
	for in, want := range map[int]int{0: 50, 1: 1, 1000: 1000} {
		if got, err := Limit(in); err != nil || got != want {
			t.Errorf("Limit(%d) = %d %v", in, got, err)
		}
	}
	for _, bad := range []int{-1, 1001} {
		if _, err := Limit(bad); err == nil {
			t.Errorf("Limit(%d) accepted", bad)
		}
	}
	c, err := ParseCursor("1795740000000_31")
	if err != nil || !c.Set || c.Key != 1795740000000 || c.ID != "31" || c.String() != "1795740000000_31" {
		t.Errorf("cursor: %+v %v", c, err)
	}
	if c, _ := ParseCursor("1_0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea_dsym"); c.ID != "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea_dsym" {
		t.Errorf("debug file cursor id %q", c.ID)
	}
	for _, bad := range []string{"x_1", "12", "12_"} {
		if _, err := ParseCursor(bad); err == nil {
			t.Errorf("cursor %q accepted", bad)
		}
	}
	if likePattern(`50%_off\`) != `%50\%\_off\\%` {
		t.Errorf("like: %s", likePattern(`50%_off\`))
	}
}

func TestSymbolsFor(t *testing.T) {
	have := map[string]bool{"a": true, "b": true}
	cases := []struct {
		events  int64
		needed  []string
		want    api.SymbolsStatus
		missing []string
	}{
		{0, nil, api.SymbolsUnknown, nil},
		{3, nil, api.SymbolsComplete, nil}, // nothing needed symbols
		{3, []string{"a", "b"}, api.SymbolsComplete, nil},
		{3, []string{"a", "c"}, api.SymbolsPartial, []string{"c"}},
		{3, []string{"d", "c"}, api.SymbolsMissing, []string{"c", "d"}},
	}
	for _, c := range cases {
		got, missing := SymbolsFor(c.events, c.needed, have)
		if got != c.want || !reflect.DeepEqual(missing, c.missing) {
			t.Errorf("%v %v: %s %v", c.events, c.needed, got, missing)
		}
	}
}

func TestSortReleases(t *testing.T) {
	rs := []api.Release{
		{ID: 1, Version: "com.x@1.5.0+24", CreatedMs: 300},
		{ID: 2, Version: "com.x@1.5.1+27", CreatedMs: 100},
		{ID: 3, Version: "com.x@1.5.1+28", CreatedMs: 200},
		{ID: 4, Version: "com.x@1.12.0+40", CreatedMs: 50},
	}
	SortReleases(rs, api.ReleaseSortVersion)
	if got := []int64{rs[0].ID, rs[1].ID, rs[2].ID, rs[3].ID}; !reflect.DeepEqual(got, []int64{4, 3, 2, 1}) {
		t.Errorf("version order %v", got)
	}
	SortReleases(rs, api.ReleaseSortCreated)
	if got := []int64{rs[0].ID, rs[1].ID, rs[2].ID, rs[3].ID}; !reflect.DeepEqual(got, []int64{1, 3, 2, 4}) {
		t.Errorf("created order %v", got)
	}
}

func TestResolveRequestFor(t *testing.T) {
	c, _ := api.IssuePatch{StatusDetails: &api.StatusDetails{InRelease: "a@1.0+1"}}.Normalize()
	rr, err := ResolveRequestFor(c, 5)
	if err != nil || rr.Action != "resolve_in_release" || rr.Release != "a@1.0+1" || rr.NowMs != 5 {
		t.Errorf("%+v %v", rr, err)
	}
	c, _ = api.IssuePatch{Status: api.StatusIgnored, IgnoreCount: 3, IgnoreUntilMs: 9}.Normalize()
	if rr, _ := ResolveRequestFor(c, 5); rr.Action != "ignore" || rr.IgnoreCountLimit != 3 || rr.IgnoreUntilMs != 9 {
		t.Errorf("ignore %+v", rr)
	}
}

// PrimaryFrames is every exception frame (test helper).
func PrimaryFrames(ev api.CrashEvent) []api.Frame {
	var out []api.Frame
	for _, ex := range ev.Exceptions {
		if ex.Stacktrace != nil {
			out = append(out, ex.Stacktrace.Frames...)
		}
	}
	return out
}

func TestMapEventSymbolication(t *testing.T) {
	payload := `{"exception":{"values":[{"type":"E","stacktrace":{"frames":[
		{"function":"a","data":{"symbolicator_status":"symbolicated","debug_id":"AAAAAAAA-0000-0000-0000-000000000001"}},
		{"instruction_addr":"0x10","data":{"symbolicator_status":"missing","debug_id":"aaaaaaaa-0000-0000-0000-000000000002"}},
		{"instruction_addr":"0x20","data":{"symbolicator_status":"missing","debug_id":"aaaaaaaa-0000-0000-0000-000000000003"}},
		{"function":"sys"}]}}]}}`
	ev, err := sentryevent.Parse([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	res := &symbolicate.Result{Images: []symbolicate.ImageResult{{DebugID: "aaaaaaaa-0000-0000-0000-000000000003", Status: symbolicate.ImageSkipped}}}
	got := MapEvent(ev, res)
	fs := got.Exceptions[0].Stacktrace.Frames
	want := []api.SymbolicationStatus{api.SymOK, api.SymMissing, api.SymFailed, ""}
	for i, f := range fs {
		if f.Symbolication != want[i] {
			t.Errorf("frame %d: %s want %s", i, f.Symbolication, want[i])
		}
	}
	if got.Symbolication != api.SymPartial || !reflect.DeepEqual(got.MissingDebugIDs, []string{"aaaaaaaa-0000-0000-0000-000000000002"}) {
		t.Errorf("event: %s %v", got.Symbolication, got.MissingDebugIDs)
	}
	if fs[1].InstructionAddr != "0x10" {
		t.Errorf("addr %q", fs[1].InstructionAddr)
	}
}

func TestPlatformMatches(t *testing.T) {
	if got := PlatformMatches("  "); got != nil {
		t.Errorf("blank: %v", got)
	}
	if got := PlatformMatches("iOS"); !reflect.DeepEqual(got, []string{"ios", "ipados", "iphoneos", "iphone os", "ipad os"}) {
		t.Errorf("ios: %v", got)
	}
	if got := PlatformMatches("Mac OS X"); !reflect.DeepEqual(got, []string{"macos", "mac os", "mac os x", "os x", "darwin"}) {
		t.Errorf("macos: %v", got)
	}
	if got := PlatformMatches("Android"); !reflect.DeepEqual(got, []string{"android", "android os"}) {
		t.Errorf("android: %v", got)
	}
	if got := PlatformMatches("Flutter"); !reflect.DeepEqual(got, []string{"flutter"}) {
		t.Errorf("flutter: %v", got)
	}
}
