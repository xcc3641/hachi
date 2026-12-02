package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

const samplePerson = "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11"

func init() {
	samplePaths[api.PathQueryFunnel] = "funnel"
	samplePaths[api.PathQueryRetention] = "retention"
	samplePaths[api.PathQueryPersons] = "persons"
	samplePaths[api.PathQueryCrashFree] = "crash_free"
	samplePaths[api.PathHomeSummary] = "home_summary"
	samplePaths[api.Expand(api.PathPerson, samplePerson)] = "person"
	samplePaths[api.Expand(api.PathPersonTimeline, samplePerson)] = "timeline"
}

// TestPeopleGolden pins the requests, --json (stable) and text output of the
// M4-1 commands against the pkg/api sample responses.
func TestPeopleGolden(t *testing.T) {
	fs := newFakeServer(t)
	e := testEnv(t, map[string]string{"HACHI_URL": fs.URL, "HACHI_TOKEN": "hk_cli_test", "HACHI_PROJECT": "clipapp"})
	cases := []struct {
		name string
		main func(*cliEnv, []string) int
		path string
		args []string
	}{
		{"funnel", queryMain, api.PathQueryFunnel, []string{"funnel", "--step", "app_open", "--step", "studio_open", "--step", "export_done",
			"--window", "1d", "--by", "platform", "--limit", "3", "--from", "2026-11-21", "--to", "2026-11-27", "--where", "person:plan = pro"}},
		{"retention", queryMain, api.PathQueryRetention, []string{"retention", "--start", "app_open", "--return", "export_done", "--interval", "day",
			"--periods", "3", "--from", "2026-11-21", "--to", "2026-11-27", "--include-internal"}},
		{"persons", queryMain, api.PathQueryPersons, []string{"persons", "--where", "person:vip_active = true", "--search", "8b1c", "--event", "export_done", "--limit", "50"}},
		{"crash_free", queryMain, api.PathQueryCrashFree, []string{"crash-free", "--from", "2026-11-21", "--to", "2026-11-27", "--limit", "3", "--unhandled"}},
		{"person", personsMain, api.Expand(api.PathPerson, samplePerson), []string{"show", samplePerson}},
		{"timeline", personsMain, api.Expand(api.PathPersonTimeline, samplePerson), []string{"timeline", samplePerson, "--from", "2026-11-21", "--to", "2026-11-27", "--limit", "50"}},
	}
	for _, c := range cases {
		a := run(e, c.main, append(c.args, "--json")...)
		b := run(e, c.main, append(c.args, "--json")...)
		if a.code != 0 || a.stderr != "" {
			t.Fatalf("%s: exit %d, stderr %s", c.name, a.code, a.stderr)
		}
		if a.stdout != b.stdout {
			t.Errorf("%s: --json output differs between runs", c.name)
		}
		var sent bytes.Buffer
		if s := fs.body(c.path); strings.HasPrefix(s, "?") {
			sent.WriteString(s)
		} else {
			_ = json.Indent(&sent, []byte(s), "", "  ")
		}
		text := run(e, c.main, c.args...).stdout
		goldenFile(t, "people_"+c.name, "## request\n"+sent.String()+"\n## --json\n"+a.stdout+"## text\n"+text)
	}
}

func TestPeopleUsage(t *testing.T) {
	e := testEnv(t, map[string]string{"HACHI_URL": "http://127.0.0.1:1", "HACHI_TOKEN": "hk_cli_test", "HACHI_PROJECT": "p"})
	for name, args := range map[string][]string{
		"one step":      {"funnel", "--step", "a", "--json"},
		"bad window":    {"funnel", "--step", "a", "--step", "b", "--window", "7x", "--json"},
		"no start":      {"retention", "--json"},
		"month":         {"retention", "--start", "a", "--interval", "month", "--json"},
		"bad where":     {"persons", "--where", "plan ?? x", "--json"},
		"crash-free tz": {"crash-free", "--tz", "Mars/Base", "--json"},
	} {
		if r := run(e, queryMain, args...); r.code != exitUsage || !strings.Contains(r.stdout, "invalid_request") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if r := run(e, personsMain, "show"); r.code != exitUsage {
		t.Errorf("show without id: %+v", r)
	}
	if r := run(e, personsMain, "nope"); r.code != exitUsage {
		t.Errorf("unknown verb: %+v", r)
	}
	for in, want := range map[string]int64{"7d": 604_800_000, "24h": 86_400_000, "30m": 1_800_000, "90s": 90_000, "500ms": 500, "2w": 1_209_600_000, "1234": 1234} {
		if got, err := parseWindow(in); err != nil || got != want {
			t.Errorf("parseWindow(%s) = %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0", "-1", "7x", "d"} {
		if _, err := parseWindow(in); err == nil {
			t.Errorf("parseWindow(%q) accepted", in)
		}
	}
}

func TestRetentionBreakdownCLI(t *testing.T) {
	fs := newFakeServer(t)
	e := testEnv(t, map[string]string{"HACHI_URL": fs.URL, "HACHI_TOKEN": "hk_cli_test", "HACHI_PROJECT": "clipapp"})
	r := run(e, queryMain, "retention", "--start", "app_open", "--by", "platform", "--limit", "5", "--json")
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
	var sent api.RetentionRequest
	if err := json.Unmarshal([]byte(fs.body(api.PathQueryRetention)), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Breakdown == nil || sent.Breakdown.Kind != api.PropColumn || sent.Breakdown.Name != api.ColumnPlatform || sent.Limit != 5 {
		t.Errorf("sent breakdown %+v limit %d", sent.Breakdown, sent.Limit)
	}
}

func TestHomeSummaryCLI(t *testing.T) {
	fs := newFakeServer(t)
	e := testEnv(t, map[string]string{"HACHI_URL": fs.URL, "HACHI_TOKEN": "hk_cli_test"})
	r := run(e, queryMain, "home", "--projects", "clipapp", "--tz", "Asia/Tokyo")
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("exit %d stderr %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "clipapp") || !strings.Contains(r.stdout, "4810") || !strings.Contains(r.stdout, "ios:280/980/3100") {
		t.Errorf("unexpected stdout:\n%s", r.stdout)
	}
	if got := fs.body(api.PathHomeSummary); !strings.Contains(got, "projects=clipapp") {
		t.Errorf("query %q", got)
	}
}
