package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

var updateGolden = flag.Bool("update", false, "rewrite cmd/hachi/testdata/*.golden")

func goldenFile(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *updateGolden {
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
		t.Fatalf("%v (go test -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs (go test -update to accept):\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

var tokyo, _ = time.LoadLocation("Asia/Tokyo")

// fixedNow: 2026-11-27 15:30 in Tokyo.
var fixedNow = time.Date(2026, 11, 27, 15, 30, 0, 0, tokyo)

func TestParseWhere(t *testing.T) {
	ok := map[string]string{
		"app_version = 1.5.2":      `{"prop":{"kind":"column","name":"app_version"},"op":"eq","value":"1.5.2"}`,
		"app_version>=1.5.0":       `{"prop":{"kind":"column","name":"app_version"},"op":"gte","value":"1.5.0"}`,
		"plan != free":             `{"prop":{"kind":"event","name":"plan"},"op":"neq","value":"free"}`,
		"n > 10":                   `{"prop":{"kind":"event","name":"n"},"op":"gt","value":10}`,
		"n <= -1.5e3":              `{"prop":{"kind":"event","name":"n"},"op":"lte","value":-1.5e3}`,
		"build = '27'":             `{"prop":{"kind":"column","name":"build"},"op":"eq","value":"27"}`,
		"build = 0349":             `{"prop":{"kind":"column","name":"build"},"op":"eq","value":"0349"}`,
		"vip = true":               `{"prop":{"kind":"event","name":"vip"},"op":"eq","value":true}`,
		"plan in pro, trial":       `{"prop":{"kind":"event","name":"plan"},"op":"in","value":["pro","trial"]}`,
		"plan IN ('a,b', \"c\")":   `{"prop":{"kind":"event","name":"plan"},"op":"in","value":["a,b","c"]}`,
		"n not in [1,2]":           `{"prop":{"kind":"event","name":"n"},"op":"not_in","value":[1,2]}`,
		"screen ~ edit":            `{"prop":{"kind":"event","name":"screen"},"op":"contains","value":"edit"}`,
		"screen contains 'it\\'s'": `{"prop":{"kind":"event","name":"screen"},"op":"contains","value":"it's"}`,
		"coupon is not set":        `{"prop":{"kind":"event","name":"coupon"},"op":"is_not_set"}`,
		"coupon IS SET":            `{"prop":{"kind":"event","name":"coupon"},"op":"is_set"}`,
		"person:locale = ja":       `{"prop":{"kind":"person","name":"locale"},"op":"eq","value":"ja"}`,
		"event:platform = x":       `{"prop":{"kind":"event","name":"platform"},"op":"eq","value":"x"}`,
		"utm.source = google":      `{"prop":{"kind":"event","name":"utm.source"},"op":"eq","value":"google"}`,
		"note = ''":                `{"prop":{"kind":"event","name":"note"},"op":"eq","value":""}`,
		"inside = in":              `{"prop":{"kind":"event","name":"inside"},"op":"eq","value":"in"}`,
		"x eq 'a b'":               `{"prop":{"kind":"event","name":"x"},"op":"eq","value":"a b"}`,
		"x lt 3":                   `{"prop":{"kind":"event","name":"x"},"op":"lt","value":3}`,
	}
	for in, want := range ok {
		c, err := parseWhere(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		b, _ := json.Marshal(c)
		if string(b) != want {
			t.Errorf("%q\n got %s\nwant %s", in, b, want)
		}
	}
	for _, in := range []string{"", "plan", "plan ?? x", "plan =", "coupon is set x", "plan in", "plan in ('a", "plan in a,,b", "column:nope = 1", "= x"} {
		if _, err := parseWhere(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestParseTime(t *testing.T) {
	ms := func(s string) int64 {
		tm, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return tm.UnixMilli()
	}
	cases := []struct {
		in   string
		isTo bool
		want string
	}{
		{"30d", false, "2026-10-29T00:00:00+09:00"},
		{"1d", false, "2026-11-27T00:00:00+09:00"},
		{"24h", false, "2026-11-26T16:00:00+09:00"},
		{"2w", false, "2026-11-14T00:00:00+09:00"},
		{"today", false, "2026-11-27T00:00:00+09:00"},
		{"today", true, "2026-11-28T00:00:00+09:00"},
		{"2026-11-01", false, "2026-11-01T00:00:00+09:00"},
		{"2026-11-01", true, "2026-11-02T00:00:00+09:00"},
		{"2026-11-01T10:30", false, "2026-11-01T10:30:00+09:00"},
		{"2026-11-01T10:30:00Z", true, "2026-11-01T10:30:00Z"},
		{"now", false, "2026-11-27T15:30:00+09:00"},
		{"1795186800000", false, "2026-11-21T00:00:00+09:00"},
	}
	for _, c := range cases {
		got, err := parseTime(c.in, tokyo, fixedNow, c.isTo)
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		if got != ms(c.want) {
			t.Errorf("%s (to=%v) = %s, want %s", c.in, c.isTo, time.UnixMilli(got).In(tokyo).Format(time.RFC3339), c.want)
		}
	}
	for _, in := range []string{"0d", "30", "yesterday", "30m", "2026-13-01"} {
		if _, err := parseTime(in, tokyo, fixedNow, false); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	for iv, want := range map[api.Interval]string{
		api.IntervalHour: "2026-11-27T16:00:00+09:00", api.IntervalDay: "2026-11-28T00:00:00+09:00",
		api.IntervalWeek: "2026-11-30T00:00:00+09:00", api.IntervalMonth: "2026-12-01T00:00:00+09:00",
	} {
		if got := nextBoundary(fixedNow, iv, tokyo); got != ms(want) {
			t.Errorf("nextBoundary %s = %s", iv, time.UnixMilli(got).In(tokyo))
		}
	}
}

// fakeServer serves the pkg/api/testdata sample responses and records the
// last request body per path.
type fakeServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies map[string]string
	status int // non-zero: answer every request with this error status
}

var samplePaths = map[string]string{
	api.PathQueryTrends:    "trends",
	api.PathQueryEvents:    "events",
	api.PathQuerySQL:       "sql",
	api.PathMetaEventNames: "event_names",
	api.PathMetaPropKeys:   "property_keys",
	api.PathMe:             "me",
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	fs := &fakeServer{bodies: map[string]string{}}
	fs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fs.mu.Lock()
		rec := string(body)
		if r.URL.RawQuery != "" {
			rec = "?" + r.URL.RawQuery
		}
		fs.bodies[r.URL.Path] = rec
		status := fs.status
		fs.mu.Unlock()
		w.Header().Set(api.HeaderHachi, api.HachiHeaderValue)
		w.Header().Set("Content-Type", api.ContentTypeJSON)
		if r.Header.Get("Authorization") != api.AuthorizationPrefix+"hk_cli_test" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"bad token"}}`))
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			code := api.CodeForStatus(status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + string(code) + `","message":"server says no"}}`))
			return
		}
		name, ok := samplePaths[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "api", "testdata", name+".json"))
		if err != nil {
			t.Error(err)
			return
		}
		var sample map[string]json.RawMessage
		_ = json.Unmarshal(raw, &sample)
		_, _ = w.Write(sample["response"])
	}))
	t.Cleanup(fs.Close)
	return fs
}

func (fs *fakeServer) body(path string) string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.bodies[path]
}

type runResult struct {
	code           int
	stdout, stderr string
}

func testEnv(t *testing.T, vars map[string]string) *cliEnv {
	return &cliEnv{
		stdin: strings.NewReader(""), getenv: func(k string) string { return vars[k] },
		home: t.TempDir(), now: func() time.Time { return fixedNow }, userAgent: "test",
	}
}

func run(e *cliEnv, cmd func(*cliEnv, []string) int, args ...string) runResult {
	var out, errb bytes.Buffer
	e.stdout, e.stderr = &out, &errb
	code := cmd(e, args)
	return runResult{code, out.String(), errb.String()}
}

// TestQueryGolden: --json is the server body, stable byte for byte; the
// text tables and the requests sent are pinned too.
func TestQueryGolden(t *testing.T) {
	fs := newFakeServer(t)
	e := testEnv(t, map[string]string{"HACHI_URL": fs.URL, "HACHI_TOKEN": "hk_cli_test", "HACHI_PROJECT": "clipapp"})
	cases := []struct {
		name string
		path string
		args []string
	}{
		{"trends", api.PathQueryTrends, []string{"trends", "--event", "export_done", "--event", "app_open", "--measure", "users",
			"--from", "2026-11-19", "--to", "2026-11-25", "--where", "platform = ios", "--where", "vip_active = true", "--by", "app_version", "--limit", "5", "--env", "production"}},
		{"trends_default", api.PathQueryTrends, []string{"trends", "--interval", "week", "--tz", "UTC"}},
		{"events", api.PathQueryEvents, []string{"events", "--event", "export_done", "--user", "8b1c5d0e", "--limit", "100", "--cursor", "1795748500000_9b2e6d4a-1111-4c3b-8a7e-2f6d5c4b3a21", "--from", "7d"}},
		{"sql", api.PathQuerySQL, []string{"sql", "SELECT name, count() AS n FROM events GROUP BY name", "--max-rows", "1000"}},
		{"event_names", api.PathMetaEventNames, []string{"event-names", "--search", "open", "--limit", "20"}},
		{"property_keys", api.PathMetaPropKeys, []string{"property-keys", "--event", "export_done", "--kind", "event"}},
	}
	for _, c := range cases {
		a := run(e, queryMain, append(c.args, "--json")...)
		b := run(e, queryMain, append(c.args, "--json")...)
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
		text := ""
		if c.name != "event_names" { // its text shows local times
			text = run(e, queryMain, c.args...).stdout
		}
		goldenFile(t, "query_"+c.name, "## request\n"+sent.String()+"\n## --json\n"+a.stdout+"## text\n"+text)
	}
	// SQL from stdin.
	e.stdin = strings.NewReader("SELECT 1\n")
	if r := run(e, queryMain, "sql", "--json"); r.code != 0 || !strings.Contains(fs.body(api.PathQuerySQL), `"sql":"SELECT 1\n"`) {
		t.Errorf("stdin sql: %d %s %s", r.code, r.stderr, fs.body(api.PathQuerySQL))
	}
}

func TestQueryErrors(t *testing.T) {
	fs := newFakeServer(t)
	vars := map[string]string{"HACHI_URL": fs.URL, "HACHI_TOKEN": "hk_cli_test", "HACHI_PROJECT": "p"}
	e := testEnv(t, vars)
	check := func(name string, r runResult, code int, errCode string) {
		t.Helper()
		if r.code != code {
			t.Errorf("%s: exit %d, want %d (%s%s)", name, r.code, code, r.stdout, r.stderr)
		}
		var er api.ErrorResponse
		if err := json.Unmarshal([]byte(r.stdout), &er); err != nil || er.Error == nil || string(er.Error.Code) != errCode {
			t.Errorf("%s: stdout %q", name, r.stdout)
		}
	}
	check("usage", run(e, queryMain, "trends", "--measure", "sum", "--json"), exitUsage, "invalid_request")
	check("bad where", run(e, queryMain, "trends", "--where", "plan ?? x", "--json"), exitUsage, "invalid_request")
	fs.status = http.StatusGatewayTimeout
	check("timeout", run(e, queryMain, "sql", "SELECT sleep(60)", "--json"), exitFail, "query_timeout")
	fs.status = http.StatusForbidden
	check("forbidden", run(e, queryMain, "sql", "DROP TABLE events", "--json"), exitAuth, "forbidden")
	fs.status = http.StatusBadRequest
	check("server invalid_request", run(e, queryMain, "events", "--json"), exitFail, "invalid_request")
	fs.status = 0
	vars["HACHI_TOKEN"] = "hk_cli_wrong"
	check("401", run(e, queryMain, "event-names", "--json"), exitAuth, "unauthorized")
	delete(vars, "HACHI_TOKEN")
	check("no token", run(e, queryMain, "event-names", "--json"), exitAuth, "unauthorized")
	vars["HACHI_TOKEN"] = "hk_cli_test"
	check("plain http", run(e, queryMain, "event-names", "--json", "--url", "http://hachi.example.com"), exitUsage, "invalid_request")
	delete(vars, "HACHI_PROJECT")
	check("no project", run(e, queryMain, "event-names", "--json"), exitUsage, "invalid_request")
	// Without --json the error goes to stderr and stdout stays empty.
	r := run(e, queryMain, "event-names")
	if r.code != exitUsage || r.stdout != "" || !strings.Contains(r.stderr, "no project") {
		t.Errorf("text error: %+v", r)
	}
	if r := run(e, queryMain, "nope"); r.code != exitUsage {
		t.Errorf("unknown verb: %d", r.code)
	}
}

func TestConfigPriority(t *testing.T) {
	fs := newFakeServer(t)
	vars := map[string]string{}
	e := testEnv(t, vars)
	r := run(e, cliLogin, "--url", fs.URL+"/", "--token", "hk_cli_test", "--project", "fromfile")
	if r.code != 0 {
		t.Fatalf("login: %+v", r)
	}
	st, err := os.Stat(e.configPath())
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("config mode: %v %v", st, err)
	}
	if r := run(e, cliLogin, "--url", fs.URL, "--token", "hk_cli_wrong", "--json"); r.code != exitAuth {
		t.Errorf("login with a bad token: %+v", r)
	}
	if c, _ := e.loadConfig(); c.Token != "hk_cli_test" || c.URL != fs.URL {
		t.Errorf("failed login overwrote the config: %+v", c)
	}
	project := func(args ...string) string {
		t.Helper()
		if r := run(e, queryMain, append([]string{"event-names", "--json"}, args...)...); r.code != 0 {
			t.Fatalf("event-names: %+v", r)
		}
		return fs.body(api.PathMetaEventNames)
	}
	if got := project(); got != "?project=fromfile" {
		t.Errorf("file: %s", got)
	}
	vars["HACHI_PROJECT"] = "fromenv"
	if got := project(); got != "?project=fromenv" {
		t.Errorf("env: %s", got)
	}
	if got := project("--project", "fromflag"); got != "?project=fromflag" {
		t.Errorf("flag: %s", got)
	}
	vars["HACHI_TOKEN"] = "hk_cli_wrong" // env beats the file …
	if r := run(e, queryMain, "event-names", "--json"); r.code != exitAuth {
		t.Errorf("env token: %+v", r)
	}
	if r := run(e, queryMain, "event-names", "--json", "--token", "hk_cli_test"); r.code != 0 { // … and the flag beats env
		t.Errorf("flag token: %+v", r)
	}
	delete(vars, "HACHI_TOKEN")
	r = run(e, cliWhoami, "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"role"`) {
		t.Errorf("whoami: %+v", r)
	}
}
