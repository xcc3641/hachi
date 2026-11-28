package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestFilterValidate(t *testing.T) {
	ok := Filter{Project: "clipapp", FromMs: 1, ToMs: 2}
	cond := func(c Condition) Filter { f := ok; f.Where = []Condition{c}; return f }
	col := func(n string) PropRef { return PropRef{Kind: PropColumn, Name: n} }
	ev := PropRef{Kind: PropEvent, Name: "vip"}
	cases := []struct {
		name string
		f    Filter
		ok   bool
	}{
		{"minimal", ok, true},
		{"no project", Filter{FromMs: 1, ToMs: 2}, false},
		{"empty range", Filter{Project: "p", FromMs: 2, ToMs: 2}, false},
		{"eq", cond(Condition{Prop: ev, Op: OpEq, Value: JSONValue(true)}), true},
		{"in array", cond(Condition{Prop: col(ColumnPlatform), Op: OpIn, Value: JSONValue([]string{"ios"})}), true},
		{"in scalar", cond(Condition{Prop: ev, Op: OpIn, Value: JSONValue("ios")}), false},
		{"is_set no value", cond(Condition{Prop: ev, Op: OpIsSet}), true},
		{"is_set with value", cond(Condition{Prop: ev, Op: OpIsSet, Value: JSONValue(1)}), false},
		{"eq without value", cond(Condition{Prop: ev, Op: OpEq}), false},
		{"eq null", cond(Condition{Prop: ev, Op: OpEq, Value: JSONValue(nil)}), false},
		{"unknown op", cond(Condition{Prop: ev, Op: "like", Value: JSONValue("x")}), false},
		{"unknown column", cond(Condition{Prop: col("ip"), Op: OpIsSet}), false},
		{"unknown kind", cond(Condition{Prop: PropRef{Kind: "group", Name: "x"}, Op: OpIsSet}), false},
		{"empty name", cond(Condition{Prop: PropRef{Kind: PropPerson}, Op: OpIsSet}), false},
	}
	for _, c := range cases {
		err := c.f.Validate()
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if err != nil && err.Code != CodeInvalidRequest {
			t.Errorf("%s: code %s", c.name, err.Code)
		}
	}
}

func TestIssuePatchNormalize(t *testing.T) {
	const rel = "com.acme.tide@1.5.2+29"
	cases := []struct {
		name string
		p    IssuePatch
		want IssueChange
		err  bool
	}{
		{"resolve", IssuePatch{Status: StatusResolved}, IssueChange{Status: StatusResolved}, false},
		{"snake release", IssuePatch{Status: StatusResolved, ResolvedInRelease: rel}, IssueChange{Status: StatusResolved, ResolvedInRelease: rel}, false},
		{"statusDetails.inRelease", IssuePatch{Status: StatusResolved, StatusDetails: &StatusDetails{InRelease: rel}}, IssueChange{Status: StatusResolved, ResolvedInRelease: rel}, false},
		{"resolvedInRelease", IssuePatch{ResolvedInReleaseCamel: rel}, IssueChange{Status: StatusResolved, ResolvedInRelease: rel}, false},
		{"inNextRelease alone", IssuePatch{InNextReleaseCamel: true}, IssueChange{Status: StatusResolved, InNextRelease: true}, false},
		{"statusDetails.inNextRelease", IssuePatch{StatusDetails: &StatusDetails{InNextRelease: true}}, IssueChange{Status: StatusResolved, InNextRelease: true}, false},
		{"in_next_release", IssuePatch{InNextRelease: true}, IssueChange{Status: StatusResolved, InNextRelease: true}, false},
		{"open alias", IssuePatch{Status: "open"}, IssueChange{Status: StatusUnresolved}, false},
		{"ignore with limits", IssuePatch{Status: StatusIgnored, IgnoreUntilMs: 5, IgnoreCount: 10}, IssueChange{Status: StatusIgnored, IgnoreUntilMs: 5, IgnoreCount: 10}, false},
		{"release and next", IssuePatch{ResolvedInRelease: rel, InNextReleaseCamel: true}, IssueChange{}, true},
		{"release and next via details", IssuePatch{StatusDetails: &StatusDetails{InRelease: rel, InNextRelease: true}}, IssueChange{}, true},
		{"release with ignored", IssuePatch{Status: StatusIgnored, ResolvedInRelease: rel}, IssueChange{}, true},
		{"ignore limit with resolved", IssuePatch{Status: StatusResolved, IgnoreCount: 3}, IssueChange{}, true},
		{"negative ignore", IssuePatch{Status: StatusIgnored, IgnoreCount: -1}, IssueChange{}, true},
		{"empty", IssuePatch{}, IssueChange{}, true},
		{"regressed not settable", IssuePatch{Status: StatusRegressed}, IssueChange{}, true},
		{"unknown status", IssuePatch{Status: "closed"}, IssueChange{}, true},
	}
	for _, c := range cases {
		got, err := c.p.Normalize()
		if c.err {
			if err == nil || err.Code != CodeInvalidRequest {
				t.Errorf("%s: want invalid_request, got %v", c.name, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
}

func TestParseIssueRef(t *testing.T) {
	if id, s := ParseIssueRef("26"); id != 26 || s != "" {
		t.Errorf("26 → %d %q", id, s)
	}
	if id, s := ParseIssueRef("clipapp-26"); id != 0 || s != "CLIPAPP-26" {
		t.Errorf("clipapp-26 → %d %q", id, s)
	}
	if id, s := ParseIssueRef("0"); id != 0 || s != "0" {
		t.Errorf("0 → %d %q", id, s)
	}
}

func TestIssueDeepLink(t *testing.T) {
	if got := IssueDeepLink("CLIPAPP-26"); got != "hachi://issue/CLIPAPP-26" {
		t.Fatal(got)
	}
}

func TestCursor(t *testing.T) {
	c := EncodeCursor(1795748400123, "0f8fad5b-d9cb-469f-a165-70867728950e")
	ms, id, err := DecodeCursor(c)
	if err != nil || ms != 1795748400123 || id != "0f8fad5b-d9cb-469f-a165-70867728950e" {
		t.Fatalf("%s → %d %q %v", c, ms, id, err)
	}
	ms, id, err = DecodeCursor("17_a_b")
	if err != nil || ms != 17 || id != "a_b" {
		t.Fatalf("id with underscore: %d %q %v", ms, id, err)
	}
	for _, bad := range []string{"", "abc", "x_1"} {
		if _, _, err := DecodeCursor(bad); err == nil {
			t.Errorf("DecodeCursor(%q) accepted", bad)
		}
	}
}

func TestRoleAllows(t *testing.T) {
	cases := []struct {
		have, need Role
		ok         bool
	}{
		{RoleAdmin, RoleAdmin, true}, {RoleAdmin, RoleMember, true}, {RoleAdmin, RoleViewer, true},
		{RoleMember, RoleAdmin, false}, {RoleMember, RoleMember, true}, {RoleMember, RoleViewer, true},
		{RoleViewer, RoleMember, false}, {RoleViewer, RoleViewer, true},
		{"owner", RoleViewer, false}, {"", RoleViewer, false},
	}
	for _, c := range cases {
		if c.have.Allows(c.need) != c.ok {
			t.Errorf("%q.Allows(%q) != %v", c.have, c.need, c.ok)
		}
	}
}

func TestRoutesTable(t *testing.T) {
	mux := http.NewServeMux()
	seen := map[string]bool{}
	for _, r := range Routes {
		p := r.Pattern()
		if seen[p] {
			t.Errorf("duplicate route %s", p)
		}
		seen[p] = true
		if (r.Auth == AuthToken) != r.MinRole.Valid() {
			t.Errorf("%s: MinRole must be set exactly for token routes", p)
		}
		func() {
			defer func() {
				if v := recover(); v != nil {
					t.Errorf("ServeMux rejects %s: %v", p, v)
				}
			}()
			mux.HandleFunc(p, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("X-Route", p) })
		}()
	}
	// Spot-check that requests land on the intended pattern.
	for target, want := range map[string]string{
		"GET /v1/issues/CLIPAPP-26":                                "GET " + PathIssue,
		"GET /v1/issues/26/events":                                 "GET " + PathIssueEvents,
		"POST /api/071a55d7-1bbb-425b-92b1-e128e53da411/envelope/": "POST " + PathSentryEnvelope,
		"GET /api/0/": "GET " + PathSentryRoot,
		"PUT /api/0/projects/crashlite/clipapp/releases/com.acme.tide@1.5.1%2B27/": "PUT " + PathSentryRelease,
		"GET /api/0/organizations/crashlite/chunk-upload/":                         "GET " + PathSentryChunkUpload,
	} {
		method, path, _ := strings.Cut(target, " ")
		req := &http.Request{Method: method, URL: &url.URL{Path: path}, Host: "x"}
		req.URL, _ = url.Parse(path)
		_, got := mux.Handler(req)
		if got != want {
			t.Errorf("%s → %q, want %q", target, got, want)
		}
	}
}

func TestExpand(t *testing.T) {
	cases := map[string]string{
		Expand(PathIssue, "CLIPAPP-26"):                "/v1/issues/CLIPAPP-26",
		Expand(PathPersonTimeline, "a/b c"):            "/v1/persons/a%2Fb%20c/timeline",
		Expand(PathSentryRelease, "o", "p", "a@1.0+2"): "/api/0/projects/o/p/releases/a@1.0+2/",
		Expand(PathBatch):                              "/v1/batch",
		Expand(PathSentryRoot):                         "/api/0/",
		Expand(PathIssue):                              "/v1/issues/{ref}",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestErrorCodes(t *testing.T) {
	statuses := map[ErrorCode]int{
		CodeBadBatch: 400, CodeInvalidKey: 401, CodeProjectDisabled: 403, CodeTooLarge: 413,
		CodeRateLimited: 429, CodeSpoolFull: 503, CodeUnauthorized: 401, CodeForbidden: 403,
		CodeNotFound: 404, CodeInvalidRequest: 400, CodeConflict: 409, CodeQueryTimeout: 504,
		CodeQueryTooLarge: 422, CodeQueryFailed: 400, CodeInternal: 500, CodeUnavailable: 503,
		CodePairCodeInvalid: 401, CodeMethodNotAllowed: 405, "some_future_code": 500,
	}
	for code, want := range statuses {
		if got := code.Status(); got != want {
			t.Errorf("%s.Status() = %d, want %d", code, got, want)
		}
	}
	err := error(Errorf(CodeNotFound, "issue %s", "CLIPAPP-1"))
	if err.Error() != "not_found: issue CLIPAPP-1" {
		t.Errorf("Error() = %q", err.Error())
	}
	if !errors.Is(err, &Error{Code: CodeNotFound}) || errors.Is(err, &Error{Code: CodeConflict}) {
		t.Error("errors.Is must match on code")
	}
	if CodeForStatus(502) != CodeUnavailable || CodeForStatus(403) != CodeForbidden || CodeForStatus(418) != CodeInvalidRequest {
		t.Error("CodeForStatus")
	}
}

func TestQueryCodec(t *testing.T) {
	in := IssueListRequest{Project: "clipapp", Status: "all", Sort: SortCount, Limit: 25, Query: "a&b=c"}
	q := EncodeQuery(in)
	if q.Get("sort") != "count" || q.Has("cursor") || q.Get("query") != "a&b=c" {
		t.Fatalf("encode: %v", q)
	}
	var out IssueListRequest
	if err := DecodeQuery(q, &out); err != nil || out != in {
		t.Fatalf("decode: %+v %v", out, err)
	}
	var tl TimelineRequest
	err := DecodeQuery(url.Values{"from_ms": {"yesterday"}}, &tl)
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeInvalidRequest {
		t.Fatalf("bad int: %v", err)
	}
	if err := DecodeQuery(url.Values{"unknown": {"1"}, "limit": {"5"}}, &tl); err != nil || tl.Limit != 5 {
		t.Fatalf("unknown param: %v", err)
	}
}
