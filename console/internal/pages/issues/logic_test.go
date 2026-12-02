package issues

import (
	"reflect"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestRelTime(t *testing.T) {
	tz := time.FixedZone("JST", 9*3600)
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, tz)
	ago := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	for _, c := range []struct {
		ms   int64
		want string
	}{
		{0, "—"},
		{ago(10 * time.Second), "刚刚"},
		{ago(-5 * time.Minute), "刚刚"}, // ahead of the clock
		{ago(59 * time.Second), "刚刚"},
		{ago(time.Minute), "1 分钟前"},
		{ago(59 * time.Minute), "59 分钟前"},
		{ago(3 * time.Hour), "3 小时前"},
		{ago(25 * time.Hour), "1 天前"},
		{ago(29 * 24 * time.Hour), "29 天前"},
		{time.Date(2026, 3, 5, 8, 0, 0, 0, tz).UnixMilli(), "3月5日"},
		{time.Date(2025, 12, 31, 8, 0, 0, 0, tz).UnixMilli(), "2025-12-31"},
	} {
		if got := RelTime(now, c.ms, tz); got != c.want {
			t.Errorf("RelTime(%d) = %q, want %q", c.ms, got, c.want)
		}
	}
}

func TestBadge(t *testing.T) {
	for _, c := range []struct {
		is   api.Issue
		want string
		tone Tone
	}{
		{api.Issue{Status: api.StatusUnresolved}, "未解决", ToneWarning},
		{api.Issue{Status: api.StatusRegressed}, "回归", ToneDanger},
		{api.Issue{Status: api.StatusResolved}, "已解决", ToneSuccess},
		{api.Issue{Status: api.StatusResolved, ResolvedInRelease: "com.a@1.5.0+24"}, "已解决（1.5.0+24）", ToneSuccess},
		{api.Issue{Status: api.StatusResolved, ResolvedInRelease: "com.a@1.5.0+24", ResolvedInNextRelease: true}, "已解决（下个版本）", ToneSuccess},
		{api.Issue{Status: api.StatusIgnored}, "已忽略", ToneMuted},
	} {
		got, tone := Badge(c.is)
		if got != c.want || tone != c.tone {
			t.Errorf("Badge(%+v) = %q %v, want %q %v", c.is.Status, got, tone, c.want, c.tone)
		}
	}
	if LevelTone(api.LevelFatal) != ToneDanger || LevelTone(api.LevelWarning) != ToneWarning || LevelTone(api.LevelInfo) != ToneMuted {
		t.Error("LevelTone")
	}
}

func TestReleaseSpan(t *testing.T) {
	for _, c := range [][3]string{
		{"", "", "—"},
		{"com.a@1.0.0+1", "com.a@1.0.0+1", "1.0.0+1"},
		{"com.a@1.0.0+1", "com.a@1.0.1+2", "1.0.0+1 → 1.0.1+2"},
		{"", "com.a@1.0.1+2", "1.0.1+2"},
		{"com.a@1.0.0+1", "", "1.0.0+1"},
		{"no-package", "", "no-package"},
	} {
		if got := ReleaseSpan(c[0], c[1]); got != c[2] {
			t.Errorf("ReleaseSpan(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestFilterRequest(t *testing.T) {
	// The default: unresolved (regressions included), last seen order.
	got := Filter{}.Request("demo", 100, 200, "")
	want := api.IssueListRequest{Project: "demo", Status: "unresolved", FromMs: 100, ToMs: 200, Limit: PageSize}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("default: %+v, want %+v", got, want)
	}
	f := Filter{Status: 2, Level: 2, Platform: 1, Sort: 2, UnhandledOnly: true, Environment: " production ", Release: "com.a@1.0.0+1", Query: "  StateError "}
	got = f.Request("demo", 1, 2, "c_1")
	want = api.IssueListRequest{Project: "demo", Status: "resolved", Level: api.LevelError, Platform: "ios", Sort: api.SortCount, UnhandledOnly: true,
		Environment: "production", Release: "com.a@1.0.0+1", Query: "StateError", FromMs: 1, ToMs: 2, Cursor: "c_1", Limit: PageSize}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("filtered: %+v, want %+v", got, want)
	}
	if r := (Filter{Status: 4}).Request("demo", 0, 0, ""); r.Status != api.IssueStatusAll {
		t.Errorf("all: %q", r.Status)
	}
	if r := (Filter{Status: 1}).Request("demo", 0, 0, ""); r.Status != string(api.StatusRegressed) {
		t.Errorf("regressed: %q", r.Status)
	}
	if (Filter{}).Key() == (Filter{Query: "x"}).Key() {
		t.Error("Key ignores the query")
	}
	if (Filter{}).Key() == (Filter{Platform: 1}).Key() || (Filter{}).Key() == (Filter{UnhandledOnly: true}).Key() {
		t.Error("Key ignores platform or unhandled_only")
	}
}

func TestDebounce(t *testing.T) {
	t0 := time.Unix(1000, 0)
	if due, wait := Debounce(t0.Add(100*time.Millisecond), t0, SearchDelay); due || wait != SearchDelay-100*time.Millisecond {
		t.Errorf("early: %v %v", due, wait)
	}
	if due, _ := Debounce(t0.Add(SearchDelay), t0, SearchDelay); !due {
		t.Error("not due at the delay")
	}
}

func TestPatch(t *testing.T) {
	for _, c := range []struct {
		a       Action
		release string
		want    api.IssuePatch
	}{
		{Resolve, "", api.IssuePatch{Status: api.StatusResolved}},
		{ResolveInLatest, "com.a@1.5.1+27", api.IssuePatch{Status: api.StatusResolved, ResolvedInRelease: "com.a@1.5.1+27"}},
		{ResolveInLatest, "", api.IssuePatch{Status: api.StatusResolved}},
		{ResolveInNext, "x", api.IssuePatch{Status: api.StatusResolved, InNextRelease: true}},
		{Ignore, "", api.IssuePatch{Status: api.StatusIgnored}},
		{Unresolve, "", api.IssuePatch{Status: api.StatusUnresolved}},
	} {
		got := Patch(c.a, c.release)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Patch(%s) = %+v, want %+v", c.a.Label(), got, c.want)
		}
		if _, err := got.Normalize(); err != nil {
			t.Errorf("Patch(%s) does not normalize: %v", c.a.Label(), err)
		}
	}
}

func TestLatestRelease(t *testing.T) {
	rels := []api.Release{ // newest version first
		{Version: "com.b@9.0.0+1", Package: "com.b"},
		{Version: "com.a@1.5.1+27", Package: "com.a"},
		{Version: "com.a@1.5.0+24"},
	}
	if got := LatestRelease(rels, "com.a@1.5.0+24"); got != "com.a@1.5.1+27" {
		t.Errorf("same package: %q", got)
	}
	if got := LatestRelease(rels, "com.c@1.0"); got != "com.c@1.0" {
		t.Errorf("no release of the package: %q", got)
	}
	if got := LatestRelease(nil, ""); got != "" {
		t.Errorf("nothing: %q", got)
	}
}

func TestOpenWithRelease(t *testing.T) {
	var went string
	OpenWithRelease(func(p string) { went = p }, "com.a@1.0.0+1")
	if went != "/issues" {
		t.Errorf("went %q", went)
	}
	if f, ok := takePendingFilter(); !ok || f.Release != "com.a@1.0.0+1" {
		t.Errorf("pending %+v %v", f, ok)
	}
	if _, ok := takePendingFilter(); ok {
		t.Error("taken twice")
	}
	OpenWithStatus(func(p string) { went = p }, 1)
	if f, ok := takePendingFilter(); !ok || f.Status != 1 {
		t.Errorf("pending status %+v %v", f, ok)
	}
}

func TestFilterHasActiveAndReset(t *testing.T) {
	f := Filter{Variant: "ja"}
	if f.HasActive("") {
		t.Fatal("default filter should not be active")
	}
	if !f.HasActive("crash") {
		t.Fatal("non-empty search box should count as active")
	}
	if !(Filter{Platform: 1}).HasActive("") {
		t.Fatal("non-default platform should be active")
	}
	if !(Filter{UnhandledOnly: true}).HasActive("") {
		t.Fatal("unhandled_only should be active")
	}
	f.Status = 2
	f.Level = 1
	f.Platform = 2
	f.UnhandledOnly = true
	f.Sort = 2
	f.Environment = "production"
	f.Release = "com.example.demo@2.7.2+42"
	f.Query = "oom"
	if !f.HasActive("") {
		t.Fatal("populated filter should be active")
	}
	r := f.Reset()
	if r.HasActive("") || r.Variant != "ja" {
		t.Fatalf("Reset() = %+v, want cleared filter keeping Variant=ja", r)
	}
}

func TestProjectForIssue(t *testing.T) {
	ps := []api.Project{
		{ID: 1, Slug: "demo", Name: "Demo App"},
		{ID: 2, Slug: "bare"},
	}
	if p, name := ProjectForIssue("demo", ps); p.ID != 1 || name != "Demo App" {
		t.Errorf("known: %+v %q", p, name)
	}
	if p, name := ProjectForIssue("bare", ps); p.ID != 2 || name != "bare" {
		t.Errorf("nameless: %+v %q", p, name)
	}
	if p, name := ProjectForIssue("unknown", ps); p.Slug != "unknown" || name != "unknown" {
		t.Errorf("unknown: %+v %q", p, name)
	}
	if req := (Filter{}).Request("", 10, 20, ""); req.Project != "" {
		t.Errorf("all-projects request project = %q, want empty", req.Project)
	}
}
