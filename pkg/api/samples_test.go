package api

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// sampleSpec ties a testdata/<name>.json file to its endpoint and Go types.
// Keys inside the file: "request…" (JSON body; several variants allowed),
// "query" (request line of a GET / DELETE), "response", "error".
type sampleSpec struct {
	route string     // Route.Pattern(); "" = not tied to one route
	req   func() any // body type, or query type for "query"; nil = none
	resp  func() any
}

func ptr[T any]() func() any { return func() any { return new(T) } }

var samples = map[string]sampleSpec{
	"batch":             {"POST " + PathBatch, nil, ptr[BatchResponse]()},
	"trends":            {"POST " + PathQueryTrends, ptr[TrendsRequest](), ptr[TrendsResponse]()},
	"funnel":            {"POST " + PathQueryFunnel, ptr[FunnelRequest](), ptr[FunnelResponse]()},
	"retention":         {"POST " + PathQueryRetention, ptr[RetentionRequest](), ptr[RetentionResponse]()},
	"events":            {"POST " + PathQueryEvents, ptr[EventsRequest](), ptr[EventsResponse]()},
	"persons":           {"POST " + PathQueryPersons, ptr[PersonsRequest](), ptr[PersonsResponse]()},
	"person":            {"GET " + PathPerson, ptr[PersonRequest](), ptr[Person]()},
	"timeline":          {"GET " + PathPersonTimeline, ptr[TimelineRequest](), ptr[TimelineResponse]()},
	"sql":               {"POST " + PathQuerySQL, ptr[SQLRequest](), ptr[SQLResponse]()},
	"event_names":       {"GET " + PathMetaEventNames, ptr[EventNamesRequest](), ptr[EventNamesResponse]()},
	"property_keys":     {"GET " + PathMetaPropKeys, ptr[PropertyKeysRequest](), ptr[PropertyKeysResponse]()},
	"crash_free":        {"POST " + PathQueryCrashFree, ptr[CrashFreeRequest](), ptr[CrashFreeResponse]()},
	"web":               {"POST " + PathQueryWeb, ptr[WebRequest](), ptr[WebResponse]()},
	"home_summary":      {"GET " + PathHomeSummary, ptr[HomeSummaryRequest](), ptr[HomeSummaryResponse]()},
	"issues":            {"GET " + PathIssues, ptr[IssueListRequest](), ptr[IssueListResponse]()},
	"issue":             {"GET " + PathIssue, nil, ptr[Issue]()},
	"issue_patch":       {"PATCH " + PathIssue, ptr[IssuePatch](), ptr[Issue]()},
	"issue_events":      {"GET " + PathIssueEvents, ptr[IssueEventsRequest](), ptr[IssueEventsResponse]()},
	"issue_tags":        {"GET " + PathIssueTags, ptr[IssueTagsRequest](), ptr[IssueTagsResponse]()},
	"crash_event":       {"GET " + PathCrashEvent, ptr[CrashEventRequest](), ptr[CrashEvent]()},
	"releases":          {"GET " + PathReleases, ptr[ReleaseListRequest](), ptr[ReleaseListResponse]()},
	"debug_files":       {"GET " + PathDebugFiles, ptr[DebugFileListRequest](), ptr[DebugFileListResponse]()},
	"projects":          {"GET " + PathProjects, nil, ptr[ProjectListResponse]()},
	"project":           {"GET " + PathProject, nil, ptr[Project]()},
	"project_create":    {"POST " + PathProjects, ptr[ProjectCreate](), ptr[Project]()},
	"project_patch":     {"PATCH " + PathProject, ptr[ProjectPatch](), ptr[Project]()},
	"keys":              {"GET " + PathKeys, ptr[KeyListRequest](), ptr[KeyListResponse]()},
	"key_create":        {"POST " + PathKeys, ptr[KeyCreate](), ptr[IngestKey]()},
	"key_patch":         {"PATCH " + PathKey, ptr[KeyPatch](), ptr[IngestKey]()},
	"tokens":            {"GET " + PathTokens, nil, ptr[TokenListResponse]()},
	"token_create":      {"POST " + PathTokens, ptr[TokenCreate](), ptr[TokenCreated]()},
	"token_revoke":      {"DELETE " + PathToken, nil, ptr[Token]()},
	"devices":           {"GET " + PathDevices, nil, ptr[DeviceListResponse]()},
	"device_patch":      {"PATCH " + PathDevice, ptr[DevicePatch](), ptr[Device]()},
	"device_revoke":     {"DELETE " + PathDevice, nil, ptr[Device]()},
	"pair_code_create":  {"POST " + PathPairCodes, ptr[PairCodeCreate](), ptr[PairCode]()},
	"pair":              {"POST " + PathPair, ptr[PairRequest](), ptr[PairResponse]()},
	"me":                {"GET " + PathMe, nil, ptr[Me]()},
	"server":            {"GET " + PathServer, nil, ptr[ServerInfo]()},
	"alert_rules":       {"GET " + PathAlertRules, nil, ptr[AlertRuleListResponse]()},
	"alert_rule_create": {"POST " + PathAlertRules, ptr[AlertRuleCreate](), ptr[AlertRule]()},
	"alert_rule_patch":  {"PATCH " + PathAlertRule, ptr[AlertRulePatch](), ptr[AlertRule]()},
	"stats_ingest":      {"GET " + PathStatsIngest, ptr[IngestStatsRequest](), ptr[IngestStats]()},
	"error":             {"", nil, ptr[ErrorResponse]()},
}

// Routes without a JSON sample: no JSON body either way, or a Sentry
// protocol documented by Sentry.
var noSample = map[string]bool{
	"GET " + PathHealthz:         true,
	"GET " + PathReadyz:          true,
	"GET " + PathAttachment:      true, // raw bytes
	"GET " + PathProjectIcon:     true, // raw bytes
	"DELETE " + PathAlertRule:    true, // 204
	"POST " + PathSentryEnvelope: true,
	"POST " + PathSentryStore:    true,
	"POST " + PathDebugPanic:     true, // no body; always 500 internal (non-production only)
	"POST " + PathWebSend:        true, // Umami's tracker protocol (wire.md §12)
	"OPTIONS " + PathWebSend:     true, // CORS preflight, no body
	"GET " + PathWebScript:       true, // JavaScript
}

func loadSample(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s.json: %v", name, err)
	}
	return m
}

// normalize decodes JSON into a comparable value, keeping numbers as text so
// big integers are compared exactly.
func normalize(t *testing.T, b []byte) any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("normalize: %v\n%s", err, b)
	}
	return v
}

func assertSameJSON(t *testing.T, what string, want, got []byte) {
	t.Helper()
	if !reflect.DeepEqual(normalize(t, want), normalize(t, got)) {
		t.Errorf("%s: JSON differs\nwant %s\ngot  %s", what, compact(want), compact(got))
	}
}

func compact(b []byte) string {
	var buf bytes.Buffer
	if json.Compact(&buf, b) != nil {
		return string(b)
	}
	return buf.String()
}

// roundTrip decodes raw into a fresh value from mk, encodes it again and
// checks the JSON is semantically unchanged. It also checks that an unknown
// field is ignored.
func roundTrip(t *testing.T, what string, raw json.RawMessage, mk func() any) any {
	t.Helper()
	v := mk()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: decode: %v", what, err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s: encode: %v", what, err)
	}
	assertSameJSON(t, what, raw, out)

	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		withUnknown := append([]byte(`{"zz_future_field":{"x":[1,2]},`), bytes.TrimSpace(raw)[1:]...)
		if bytes.Equal(bytes.TrimSpace(raw), []byte("{}")) {
			withUnknown = []byte(`{"zz_future_field":1}`)
		}
		v2 := mk()
		if err := json.Unmarshal(withUnknown, v2); err != nil {
			t.Fatalf("%s: unknown field not ignored: %v", what, err)
		}
		if !reflect.DeepEqual(v, v2) {
			t.Errorf("%s: unknown field changed the decoded value", what)
		}
	}
	return v
}

var wildcard = regexp.MustCompile(`\{[a-z_]+\}`)

func patternRegexp(pattern string) *regexp.Regexp {
	method, path, _ := strings.Cut(pattern, " ")
	path = strings.TrimSuffix(path, "{$}")
	parts := wildcard.Split(path, -1)
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.MustCompile("^" + method + " " + strings.Join(parts, "[^/?]+") + "$")
}

func TestSamplesRoundTrip(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.json")
	if len(files) != len(samples) {
		t.Errorf("testdata has %d files, samples registry has %d", len(files), len(samples))
	}
	for name, spec := range samples {
		t.Run(name, func(t *testing.T) {
			m := loadSample(t, name)
			for key, raw := range m {
				what := name + "." + key
				switch {
				case name == "batch" && key == "request":
					var lines []json.RawMessage
					if err := json.Unmarshal(raw, &lines); err != nil {
						t.Fatal(err)
					}
					for i, l := range lines {
						r, err := DecodeLine(l)
						if err != nil {
							t.Fatalf("line %d: %v", i+1, err)
						}
						out, err := EncodeLine(r)
						if err != nil {
							t.Fatal(err)
						}
						assertSameJSON(t, what, l, out)
					}
				case strings.HasPrefix(key, "request"):
					if spec.req == nil {
						t.Fatalf("%s: no request type registered", what)
					}
					v := roundTrip(t, what, raw, spec.req)
					if p, ok := v.(*IssuePatch); ok {
						if _, err := p.Normalize(); err != nil {
							t.Errorf("%s: Normalize: %v", what, err)
						}
					}
				case key == "query":
					var line string
					if err := json.Unmarshal(raw, &line); err != nil {
						t.Fatal(err)
					}
					checkQueryLine(t, what, spec, line)
				case key == "response":
					roundTrip(t, what, raw, spec.resp)
				case key == "error":
					v := roundTrip(t, what, raw, ptr[ErrorResponse]()).(*ErrorResponse)
					if v.Error == nil || v.Error.Code == "" {
						t.Errorf("%s: no error code", what)
					}
				default:
					t.Errorf("%s: unknown sample key", what)
				}
			}
		})
	}
}

func checkQueryLine(t *testing.T, what string, spec sampleSpec, line string) {
	t.Helper()
	method, target, _ := strings.Cut(line, " ")
	u, err := url.Parse(target)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if !patternRegexp(spec.route).MatchString(method + " " + u.Path) {
		t.Errorf("%s: %s %s does not match route %s", what, method, u.Path, spec.route)
	}
	if spec.req == nil {
		if u.RawQuery != "" {
			t.Errorf("%s: query given but no query type", what)
		}
		return
	}
	v := spec.req()
	if err := DecodeQuery(u.Query(), v); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if got := EncodeQuery(v); !reflect.DeepEqual(got, u.Query()) {
		t.Errorf("%s: query round trip\nwant %v\ngot  %v", what, u.Query(), got)
	}
}

func TestEveryRouteHasSample(t *testing.T) {
	covered := map[string]bool{}
	for _, s := range samples {
		covered[s.route] = true
	}
	for _, r := range Routes {
		p := r.Pattern()
		if strings.HasPrefix(r.Path, "/api/0/") {
			continue // sentry-cli: Sentry's protocol
		}
		if !covered[p] && !noSample[p] {
			t.Errorf("route %s has no testdata sample", p)
		}
	}
	for name, s := range samples {
		if s.route == "" {
			continue
		}
		method, path, _ := strings.Cut(s.route, " ")
		if _, ok := LookupRoute(method, path); !ok {
			t.Errorf("sample %s names unknown route %s", name, s.route)
		}
	}
}

// --- docs/wire.md ↔ testdata ---

var sampleMarker = regexp.MustCompile("(?m)^<!-- sample: ([a-z_]+)\\.([a-z_]+) -->\\n```[a-z]*\\n((?s:.*?))```")

// TestWireDocMatchesTestdata: every `<!-- sample: name.key -->` block in
// docs/wire.md equals testdata/name.json[key], and every key is shown.
func TestWireDocMatchesTestdata(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "wire.md"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range sampleMarker.FindAllSubmatch(doc, -1) {
		name, key, body := string(m[1]), string(m[2]), m[3]
		id := name + "." + key
		seen[id] = true
		if _, ok := samples[name]; !ok {
			t.Errorf("wire.md: %s: no such sample", id)
			continue
		}
		raw, ok := loadSample(t, name)[key]
		if !ok {
			t.Errorf("wire.md: %s: no such key in testdata", id)
			continue
		}
		switch {
		case key == "query":
			var line string
			_ = json.Unmarshal(raw, &line)
			if got := strings.TrimSpace(string(body)); got != line {
				t.Errorf("wire.md: %s\nwant %s\ngot  %s", id, line, got)
			}
		case name == "batch" && key == "request":
			var lines []json.RawMessage
			_ = json.Unmarshal(raw, &lines)
			docLines := strings.Split(strings.TrimSpace(string(body)), "\n")
			if len(docLines) != len(lines) {
				t.Errorf("wire.md: %s: %d lines, testdata has %d", id, len(docLines), len(lines))
				continue
			}
			for i := range lines {
				assertSameJSON(t, "wire.md "+id, lines[i], []byte(docLines[i]))
			}
		default:
			assertSameJSON(t, "wire.md "+id, raw, body)
		}
	}
	var missing []string
	for name := range samples {
		for key := range loadSample(t, name) {
			if !seen[name+"."+key] {
				missing = append(missing, name+"."+key)
			}
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("wire.md does not show: %s", strings.Join(missing, ", "))
	}
}

// TestWireDocRoleTable: the role table in docs/wire.md lists every route of
// api.Routes with its credential and minimum role.
func TestWireDocRoleTable(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "wire.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := regexp.MustCompile("(?m)^\\| `([A-Z]+ /[^`]*)` \\| `([a-z_]+)` \\| (`[a-z]+`|—) \\|$").FindAllSubmatch(doc, -1)
	inDoc := map[string]string{}
	for _, m := range rows {
		inDoc[string(m[1])] = string(m[2]) + " " + strings.Trim(string(m[3]), "`")
	}
	for _, r := range Routes {
		key := r.Method + " " + strings.TrimSuffix(r.Path, "{$}")
		want := string(r.Auth) + " " + string(r.MinRole)
		if r.MinRole == "" {
			want = string(r.Auth) + " —"
		}
		if inDoc[key] != want {
			t.Errorf("wire.md role table: %s is %q, want %q", key, inDoc[key], want)
		}
		delete(inDoc, key)
	}
	for k := range inDoc {
		t.Errorf("wire.md role table lists unknown route %s", k)
	}
}
