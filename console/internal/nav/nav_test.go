package nav_test

import (
	"testing"
	"time"

	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/console/internal/pages"
)

func TestRegistry(t *testing.T) {
	if err := pages.All.Check(); err != nil {
		t.Fatal(err)
	}
	dup := append(nav.Registry{}, pages.All...)
	dup = append(dup, pages.All[0])
	if dup.Check() == nil {
		t.Error("a page registered twice passed")
	}
	bad := nav.Registry{{ID: "x", Title: "X", Path: "/x/{id}", Links: []string{"x"}, Build: pages.All[0].Build}}
	if bad.Check() == nil {
		t.Error("a link without the path's {id} passed")
	}
}

func TestMatchPattern(t *testing.T) {
	cases := []struct {
		pattern, path string
		ok            bool
		params        map[string]string
	}{
		{"/overview", "/overview", true, map[string]string{}},
		{"/overview", "/overview/", true, map[string]string{}},
		{"/overview", "/trends", false, nil},
		{"/issues/{ref}", "/issues/CLIPAPP-26", true, map[string]string{"ref": "CLIPAPP-26"}},
		{"/issues/{ref}", "/issues/a%2Fb", true, map[string]string{"ref": "a/b"}},
		{"/issues/{ref}", "/issues", false, nil},
		{"/issues/{ref}", "/issues/x/y", false, nil},
		{"/files/{path...}", "/files/a/b/c", true, map[string]string{"path": "a/b/c"}},
	}
	for _, c := range cases {
		params, ok := nav.MatchPattern(c.pattern, c.path)
		if ok != c.ok {
			t.Errorf("MatchPattern(%q, %q) ok = %v", c.pattern, c.path, ok)
			continue
		}
		for k, v := range c.params {
			if params[k] != v {
				t.Errorf("MatchPattern(%q, %q)[%s] = %q, want %q", c.pattern, c.path, k, params[k], v)
			}
		}
	}
	if p, err := nav.Expand("/issues/{ref}", map[string]string{"ref": "a/b"}); err != nil || p != "/issues/a%2Fb" {
		t.Errorf("Expand = %q, %v", p, err)
	}
	if p, _, ok := pages.All.Match("/issues/DEMO-1?tab=events"); !ok || p.ID != "issue" {
		t.Errorf("Match issue: %v %v", p, ok)
	}
	if p, _, ok := pages.All.Match("/issues"); !ok || p.ID != "issues" {
		t.Errorf("Match issues: %v %v", p, ok)
	}
}

func TestParseLink(t *testing.T) {
	cases := []struct {
		raw, page, path, project, server string
		query                            map[string]string
	}{
		{"hachi://issue/DEMO-1", "issue", "/issues/DEMO-1", "", "", nil},
		{"hachi://issue/CLIPAPP-26/", "issue", "/issues/CLIPAPP-26", "", "", nil},
		{"HACHI://issue/DEMO-1", "issue", "/issues/DEMO-1", "", "", nil},
		{"hachi:issue/DEMO-1", "issue", "/issues/DEMO-1", "", "", nil},
		{"hachi://project/clipapp/issues", "issues", "/issues", "clipapp", "", nil},
		{"hachi://pair?server=http%3A%2F%2F127.0.0.1%3A18140&code=K7QX-4M9P", "pair", "/pair", "", "http://127.0.0.1:18140",
			map[string]string{"server": "http://127.0.0.1:18140", "code": "K7QX-4M9P"}},
		{"hachi://pair", "pair", "/pair", "", "", nil},
		// ?server= as the alert webhook writes it (unescaped), escaped, or a name.
		{"hachi://issue/DEMO-1?server=https://hachi.example.com", "issue", "/issues/DEMO-1", "", "https://hachi.example.com", nil},
		{"hachi://issue/DEMO-1?server=http%3A%2F%2F127.0.0.1%3A18142", "issue", "/issues/DEMO-1", "", "http://127.0.0.1:18142", nil},
		{"hachi://project/clipapp/issues?server=%E7%BA%BF%E4%B8%8A", "issues", "/issues", "clipapp", "线上", nil},
	}
	for _, c := range cases {
		got, err := pages.All.ParseLink(c.raw)
		if err != nil {
			t.Errorf("ParseLink(%q): %v", c.raw, err)
			continue
		}
		if got.Page.ID != c.page || got.Path != c.path || got.Project != c.project || got.Server != c.server {
			t.Errorf("ParseLink(%q) = %s %s %q server %q", c.raw, got.Page.ID, got.Path, got.Project, got.Server)
		}
		for k, v := range c.query {
			if got.Query.Get(k) != v {
				t.Errorf("ParseLink(%q) query %s = %q, want %q", c.raw, k, got.Query.Get(k), v)
			}
		}
	}
	for _, raw := range []string{"https://hachi.example.com/issue/X", "hachi://issue", "hachi://issue/", "hachi://nope/1", "hachi://project/x/trends", "::"} {
		if got, err := pages.All.ParseLink(raw); err == nil {
			t.Errorf("ParseLink(%q) = %+v, want an error", raw, got)
		}
	}
}

func TestTimeRange(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	now := time.Date(2026, 11, 27, 22, 30, 0, 0, tokyo)
	f, to := nav.TimeRange{Preset: nav.Last7d}.Bounds(now, tokyo)
	if !to.Equal(now) || to.Sub(f) != 7*24*time.Hour {
		t.Errorf("7d: %v – %v", f, to)
	}
	f, to = nav.TimeRange{}.Bounds(now, tokyo) // zero → the default
	if to.Sub(f) != 7*24*time.Hour {
		t.Errorf("zero: %v – %v", f, to)
	}
	// Custom: whole days in the tz, either order, the end day included.
	a := time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC) // 11-21 00:00 in Tokyo
	b := time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)
	r := nav.TimeRange{Preset: nav.Custom, From: a, To: b}
	f, to = r.Bounds(now, tokyo)
	if f != time.Date(2026, 11, 1, 0, 0, 0, 0, tokyo) || to != time.Date(2026, 11, 22, 0, 0, 0, 0, tokyo) {
		t.Errorf("custom: %v – %v", f, to)
	}
	fm, tm := r.Ms(now, tokyo)
	if fm != f.UnixMilli() || tm != to.UnixMilli() {
		t.Error("Ms")
	}
	if got := r.Label(now, tokyo); got != "2026-11-01 – 2026-11-21" {
		t.Errorf("label %q", got)
	}
	if (nav.TimeRange{Preset: nav.Last30d}).Key() == (nav.TimeRange{Preset: nav.Last7d}).Key() {
		t.Error("keys of two presets are equal")
	}
}
