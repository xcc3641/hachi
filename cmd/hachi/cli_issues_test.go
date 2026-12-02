package main

import (
	"bytes"
	"encoding/json"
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

func TestNormalizeIssueRef(t *testing.T) {
	ok := map[string]string{"clipapp-26": "CLIPAPP-26", " CLIPAPP-26 ": "CLIPAPP-26", "26": "26", "crash-demo-3": "CRASH-DEMO-3", "Demo2-1": "DEMO2-1"}
	for in, want := range ok {
		if got, err := normalizeIssueRef(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "clipapp", "clipapp-", "clipapp-0", "-3", "0", "a b-1", "fc6d8c0c43fc4630ad850ee518f1b9d0"} {
		if _, err := normalizeIssueRef(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if !isEventID("FC6D8C0C43FC4630AD850EE518F1B9D0") || !isEventID("fc6d8c0c-43fc-4630-ad85-0ee518f1b9d0") || isEventID("CLIPAPP-26") || isEventID("fc6d") {
		t.Error("isEventID")
	}
}

func TestIssueListRequest(t *testing.T) {
	req, err := issueListRequest(fixedNow, tokyo, issueListFlags{status: "open", sort: "users", level: "ERROR", platform: " ios ", unhandledOnly: true, from: "2026-11-01", to: "2026-11-02", query: " boom ", limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, tokyo).UnixMilli()
	if req.Status != "unresolved" || req.Sort != api.SortUserCount || req.Level != api.LevelError || req.Platform != "ios" || !req.UnhandledOnly || req.FromMs != from ||
		req.ToMs != from+2*86400000 || req.Query != "boom" || req.Limit != 10 {
		t.Errorf("%+v", req)
	}
	for _, f := range []issueListFlags{{status: "closed"}, {sort: "x"}, {level: "critical"}, {limit: 5000}, {from: "2026-11-02", to: "2026-11-01"}, {from: "yesterday-ish"}} {
		if _, err := issueListRequest(fixedNow, tokyo, f); err == nil {
			t.Errorf("%+v accepted", f)
		}
	}
}

func TestIssuePatchFor(t *testing.T) {
	ok := []struct {
		verb string
		f    changeFlags
		want string
	}{
		{"resolve", changeFlags{}, `{"status":"resolved"}`},
		{"resolve", changeFlags{inRelease: " com.acme.tide@1.5.0+24 "}, `{"status":"resolved","resolved_in_release":"com.acme.tide@1.5.0+24"}`},
		{"resolve", changeFlags{inNextRelease: true}, `{"status":"resolved","in_next_release":true}`},
		{"unresolve", changeFlags{}, `{"status":"unresolved"}`},
		{"ignore", changeFlags{}, `{"status":"ignored"}`},
		{"ignore", changeFlags{count: 100}, `{"status":"ignored","ignore_count":100}`},
		{"ignore", changeFlags{until: "24h"}, `{"status":"ignored","ignore_until_ms":1795847400000}`},
		{"ignore", changeFlags{until: "2026-12-01"}, `{"status":"ignored","ignore_until_ms":1796050800000}`},
	}
	for _, c := range ok {
		p, err := issuePatchFor(c.verb, c.f, fixedNow, tokyo)
		if err != nil {
			t.Errorf("%s %+v: %v", c.verb, c.f, err)
			continue
		}
		if b, _ := json.Marshal(p); string(b) != c.want {
			t.Errorf("%s %+v: %s, want %s", c.verb, c.f, b, c.want)
		}
	}
	bad := []struct {
		verb string
		f    changeFlags
	}{
		{"resolve", changeFlags{inRelease: "a", inNextRelease: true}},
		{"unresolve", changeFlags{inRelease: "a"}},
		{"resolve", changeFlags{count: 3}},
		{"ignore", changeFlags{count: -1}},
		{"ignore", changeFlags{until: "2020-01-01"}},
		{"ignore", changeFlags{until: "soon"}},
	}
	for _, c := range bad {
		if _, err := issuePatchFor(c.verb, c.f, fixedNow, tokyo); err == nil {
			t.Errorf("%s %+v accepted", c.verb, c.f)
		}
	}
}

// crashFake serves the pkg/api samples for the crash routes and records
// what it was sent.
type crashFake struct {
	*httptest.Server
	mu   sync.Mutex
	sent []string
}

func newCrashFake(t *testing.T) *crashFake {
	t.Helper()
	sample := func(name, key string) []byte {
		raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "api", "testdata", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		_ = json.Unmarshal(raw, &m)
		return m[key]
	}
	fs := &crashFake{}
	fs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		line := r.Method + " " + r.URL.RequestURI()
		if len(body) > 0 {
			line += " " + string(body)
		}
		fs.mu.Lock()
		fs.sent = append(fs.sent, line)
		fs.mu.Unlock()
		w.Header().Set(api.HeaderHachi, api.HachiHeaderValue)
		if r.Header.Get("Authorization") != api.AuthorizationPrefix+"hk_cli_test" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"bad token"}}`))
			return
		}
		p := r.URL.Path
		var out []byte
		switch {
		case p == api.PathIssues:
			out = sample("issues", "response")
		case strings.HasPrefix(p, "/v1/issues/") && strings.HasSuffix(p, "/events"):
			out = sample("issue_events", "response")
		case strings.HasPrefix(p, "/v1/issues/") && strings.Contains(p, "404"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"issue not found"}}`))
			return
		case strings.HasPrefix(p, "/v1/issues/") && r.Method == http.MethodPatch:
			out = sample("issue_patch", "response")
		case strings.HasPrefix(p, "/v1/issues/"):
			out = sample("issue", "response")
		case strings.HasPrefix(p, "/v1/events/"):
			out = sample("crash_event", "response")
		case p == api.PathReleases:
			out = sample("releases", "response")
		case p == api.PathDebugFiles:
			out = sample("debug_files", "response")
		case strings.HasPrefix(p, "/v1/attachments/"):
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''export_log.txt")
			_, _ = w.Write([]byte("log line\n"))
			return
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", api.ContentTypeJSON)
		_, _ = w.Write(out)
	}))
	t.Cleanup(fs.Close)
	return fs
}

func (fs *crashFake) take() string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	s := strings.Join(fs.sent, "\n")
	fs.sent = nil
	return s
}

func crashCmd(name string) func(*cliEnv, []string) int {
	vs := map[string]verbs{"issues": issueVerbs, "events": eventVerbs, "releases": releaseVerbs, "debug-files": debugFileVerbs, "attachments": attachmentVerbs}[name]
	return func(e *cliEnv, args []string) int { return verbMain(e, name, vs, args) }
}

// TestCrashCLIGolden: --json is the server body re-encoded (stable byte for
// byte across runs); requests and text output are pinned.
func TestCrashCLIGolden(t *testing.T) {
	fs := newCrashFake(t)
	e := testEnv(t, map[string]string{"HACHI_URL": fs.URL, "HACHI_TOKEN": "hk_cli_test", "HACHI_PROJECT": "clipapp"})
	cases := []struct {
		name string
		cmd  string
		args []string
		text bool
	}{
		{"issues_list", "issues", []string{"list", "--status", "open", "--level", "error", "--env", "production", "--sort", "users", "--limit", "25", "--query", "encoder", "--from", "7d"}, true},
		{"issues_list_all_projects", "issues", []string{"list", "--all-projects", "--status", "all"}, false},
		{"issues_show", "issues", []string{"show", "clipapp-26", "--frames", "2"}, true},
		{"issues_history", "issues", []string{"history", "CLIPAPP-26"}, true},
		{"issues_events", "issues", []string{"events", "CLIPAPP-26", "--release", "com.acme.tide@1.5.1+27", "--limit", "20"}, true},
		{"issues_resolve_next", "issues", []string{"resolve", "CLIPAPP-26", "clipapp-27", "--in-next-release"}, true},
		{"issues_resolve_in", "issues", []string{"resolve", "CLIPAPP-26", "--in-release", "com.acme.tide@1.5.2+29"}, false},
		{"issues_ignore", "issues", []string{"ignore", "26", "--count", "100", "--until", "2026-12-01"}, false},
		{"issues_unresolve", "issues", []string{"unresolve", "CLIPAPP-26"}, false},
		{"events_show", "events", []string{"show", "FC6D8C0C43FC4630AD850EE518F1B9D0", "--frames", "all"}, true},
		{"events_show_issue", "events", []string{"show", "clipapp-26"}, false},
		{"releases_list", "releases", []string{"list"}, true},
		{"debug_files_list", "debug-files", []string{"list", "--kind", "dsym", "--debug-id", "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea"}, true},
	}
	for _, c := range cases {
		cmd := crashCmd(c.cmd)
		fs.take()
		a := run(e, cmd, append(c.args, "--json")...)
		sent := fs.take()
		b := run(e, cmd, append(c.args, "--json")...)
		if a.code != 0 || a.stderr != "" {
			t.Fatalf("%s: exit %d, stderr %s", c.name, a.code, a.stderr)
		}
		if a.stdout != b.stdout {
			t.Errorf("%s: --json output differs between runs", c.name)
		}
		fs.take()
		text := ""
		if c.text {
			text = run(e, cmd, c.args...).stdout
		}
		goldenFile(t, "cli_issues_"+c.name, "## requests\n"+sent+"\n## --json\n"+a.stdout+"## text\n"+text)
	}
	// Markdown of the same event.
	md := run(e, crashCmd("events"), "show", "fc6d8c0c43fc4630ad850ee518f1b9d0", "--markdown")
	if md.code != 0 {
		t.Fatalf("markdown: %+v", md)
	}
	goldenFile(t, "cli_issues_events_markdown", md.stdout)
	// Attachment to a file.
	out := filepath.Join(t.TempDir(), "a.txt")
	r := run(e, crashCmd("attachments"), "get", "20", "-o", out, "--json")
	got, _ := os.ReadFile(out)
	if r.code != 0 || string(got) != "log line\n" || !strings.Contains(r.stdout, `"filename": "export_log.txt"`) {
		t.Errorf("attachment: %+v %q", r, got)
	}
}

func TestCrashCLIErrors(t *testing.T) {
	fs := newCrashFake(t)
	vars := map[string]string{"HACHI_URL": fs.URL, "HACHI_TOKEN": "hk_cli_test"}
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
	issues := crashCmd("issues")
	check("bad ref", run(e, issues, "show", "nope", "--json"), exitUsage, "invalid_request")
	check("no ref", run(e, issues, "resolve", "--json"), exitUsage, "invalid_request")
	check("both releases", run(e, issues, "resolve", "X-1", "--in-release", "a", "--in-next-release", "--json"), exitUsage, "invalid_request")
	check("not found", run(e, issues, "show", "CLIPAPP-404", "--json"), exitFail, "not_found")
	check("frames", run(e, crashCmd("events"), "show", "X-1", "--frames", "some", "--json"), exitUsage, "invalid_request")
	check("markdown+json", run(e, crashCmd("events"), "show", "X-1", "--markdown", "--json"), exitUsage, "invalid_request")
	check("releases need project", run(e, crashCmd("releases"), "list", "--json"), exitUsage, "invalid_request")
	check("attachment json to stdout", run(e, crashCmd("attachments"), "get", "20", "--json"), exitUsage, "invalid_request")
	check("project mismatch", run(e, issues, "resolve", "CLIPAPP-26", "--project", "yak", "--json"), exitUsage, "invalid_request")
	if strings.Contains(fs.take(), "PATCH") {
		t.Error("a mismatched --project still wrote")
	}
	vars["HACHI_TOKEN"] = "hk_cli_wrong"
	check("401", run(e, issues, "list", "--json"), exitAuth, "unauthorized")
	if r := run(e, issues, "nope"); r.code != exitUsage || !bytes.Contains([]byte(r.stderr), []byte("usage: hachi issues")) {
		t.Errorf("unknown verb: %+v", r)
	}
}
