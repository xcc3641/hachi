package analytics

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/spool"
	"github.com/xcc3641/hachi/pkg/api"
)

const (
	goodKey     = "hk_pub_0123456789abcdef0123456789abcdef"
	geoKey      = "hk_pub_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	disabledKey = "hk_pub_dddddddddddddddddddddddddddddddd"
	batchID     = "5b1f2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	distinct    = "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11"
	projectID   = 7
)

var testNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

type fakeKeys struct{}

func (fakeKeys) IngestKey(_ context.Context, key string) (auth.ProjectRef, error) {
	switch key {
	case goodKey:
		return auth.ProjectRef{ID: projectID, Slug: "demo"}, nil
	case geoKey:
		return auth.ProjectRef{ID: projectID + 1, Slug: "geo", Geo: true}, nil
	case disabledKey:
		return auth.ProjectRef{}, auth.ErrDisabled
	}
	return auth.ProjectRef{}, auth.ErrInvalidKey
}

func (fakeKeys) SentryKey(context.Context, string, string) (auth.ProjectRef, error) {
	return auth.ProjectRef{}, auth.ErrInvalidKey
}

type env struct {
	h   *Handler
	sp  *spool.Spool
	dir string
	srv http.Handler
}

func newEnv(t *testing.T, tweak func(*spool.Options, *Options)) *env {
	t.Helper()
	so := spool.DefaultOptions()
	so.Consumers = []string{"events", "people"}
	so.CleanupInterval = 0
	so.Sync = spool.SyncPlain
	ho := Options{Keys: fakeKeys{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RatePerSec: -1, Now: func() time.Time { return testNow }}
	if tweak != nil {
		tweak(&so, &ho)
	}
	dir := t.TempDir()
	sp, err := spool.Open(dir, so)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sp.Close() })
	ho.Spool = sp
	h := New(ho)
	mux := http.NewServeMux()
	h.Register(mux)
	return &env{h: h, sp: sp, dir: dir, srv: httpd.Handler(mux, ho.Log)}
}

type req struct {
	body    []byte
	gzip    bool
	headers map[string]string // overrides; "" value deletes
}

func (e *env) post(t *testing.T, q req) *httptest.ResponseRecorder {
	t.Helper()
	body := q.body
	if q.gzip {
		body = gz(t, body)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/batch", bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+goodKey)
	r.Header.Set(api.HeaderBatchID, batchID)
	r.Header.Set(api.HeaderSentAt, fmt.Sprint(testNow.UnixMilli()))
	r.Header.Set("Content-Type", api.ContentTypeNDJSON)
	if q.gzip {
		r.Header.Set("Content-Encoding", "gzip")
	}
	for k, v := range q.headers {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	if w.Header().Get(api.HeaderHachi) != "1" {
		t.Errorf("response without X-Hachi: 1")
	}
	return w
}

// records reads everything appended so far.
func (e *env) records(t *testing.T) []Record {
	t.Helper()
	n := int(e.sp.Stats().LastSeq)
	if n == 0 {
		return nil
	}
	es, err := e.sp.Consumer("events").Read(context.Background(), n, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]Record, len(es))
	for i, en := range es {
		if out[i], err = Decode(en.Data); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func gz(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uuid(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

func ms(d time.Duration) int64 { return testNow.Add(d).UnixMilli() }

const ctxIOS = `{"t":"ctx","platform":"ios","os":"iOS","os_version":"18.1","app_version":"1.5.1","build":"27","device_model":"iPhone16,2","locale":"ja_JP","tz_offset":540,"sdk":"hachi_flutter/0.1.0","env":"production"}`
const ctxAndroid = `{"t":"ctx","platform":"android","os":"Android","app_version":"1.5.2","build":"28","tz_offset":0}`

func track(i int, props string) string {
	if props == "" {
		props = `{"n":1}`
	}
	return fmt.Sprintf(`{"t":"track","id":"%s","ts":%d,"n":"export_done","d":"%s","s":"s-1","p":%s}`, uuid(i), ms(-time.Minute), distinct, props)
}

func identify(i int) string {
	return fmt.Sprintf(`{"t":"identify","id":"%s","ts":%d,"d":"%s","a":"anon-1"}`, uuid(i), ms(-time.Minute), distinct)
}

func peopleSet(i int, props string) string {
	return fmt.Sprintf(`{"t":"people_set","id":"%s","ts":%d,"d":"%s","p":%s}`, uuid(i), ms(-time.Minute), distinct, props)
}

func ndjson(lines ...string) []byte { return []byte(strings.Join(lines, "\n") + "\n") }

func decodeResp(t *testing.T, w *httptest.ResponseRecorder) api.BatchResponse {
	t.Helper()
	var resp api.BatchResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return resp
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) api.ErrorCode {
	t.Helper()
	var er api.ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &er); err != nil || er.Error == nil {
		t.Fatalf("not an error body: %q", w.Body.String())
	}
	return er.Error.Code
}

func TestBatch(t *testing.T) {
	good := ndjson(ctxIOS, track(1, ""), track(2, ""), track(3, ""), identify(4), peopleSet(5, `{"vip":true}`))
	big := strings.Repeat("x", api.MaxLineBytes)
	manyLines := strings.Repeat(track(1, "")+"\n", api.MaxBatchLines+1)
	// ~9MB of newlines gzips to a few KB: a small gzip bomb.
	bomb := bytes.Repeat([]byte("\n"), api.MaxBatchDecompressed+1024)

	tests := []struct {
		name     string
		req      req
		status   int
		code     api.ErrorCode
		accepted int
		rejected []api.Rejection
		stored   int
	}{
		{name: "good gzip batch", req: req{body: good, gzip: true}, status: 200, accepted: 6, stored: 5},
		{name: "good plain batch", req: req{body: good}, status: 200, accepted: 6, stored: 5},
		{name: "one bad line", req: req{body: ndjson(ctxIOS, track(1, ""), `{"t":"track","id":"not-a-uuid","ts":1,"n":"x","d":"y"}`, track(3, ""))},
			status: 200, accepted: 3, stored: 2, rejected: []api.Rejection{{ID: "not-a-uuid", Line: 3, Reason: api.RejectBadID}}},
		{name: "all bad", req: req{body: ndjson(`{"t":"nope"}`, `not json`, `{"t":"track","id":"`+uuid(1)+`"}`)},
			status: 200, accepted: 0, stored: 0, rejected: []api.Rejection{
				{Line: 1, Reason: api.RejectUnknownType}, {Line: 2, Reason: api.RejectInvalidJSON}, {ID: uuid(1), Line: 3, Reason: api.RejectMissingField}}},
		{name: "blank lines keep line numbers", req: req{body: []byte("\n\n" + track(1, "") + "\n\n{\"t\":1}\n")},
			status: 200, accepted: 1, stored: 1, rejected: []api.Rejection{{Line: 5, Reason: api.RejectInvalidJSON}}},
		{name: "empty body", req: req{body: nil}, status: 200, accepted: 0},
		{name: "claims gzip but is not", req: req{body: good, headers: map[string]string{"Content-Encoding": "gzip"}}, status: 400, code: api.CodeBadBatch},
		{name: "empty gzip body", req: req{body: nil, headers: map[string]string{"Content-Encoding": "gzip"}}, status: 400, code: api.CodeBadBatch},
		{name: "unsupported encoding", req: req{body: good, headers: map[string]string{"Content-Encoding": "br"}}, status: 400, code: api.CodeBadBatch},
		{name: "too many lines", req: req{body: []byte(manyLines), gzip: true}, status: 413, code: api.CodeTooLarge},
		{name: "over 1MB on the wire", req: req{body: bytes.Repeat([]byte("\n"), api.MaxBatchCompressed+1)}, status: 413, code: api.CodeTooLarge},
		{name: "gzip bomb over 8MB", req: req{body: bomb, gzip: true}, status: 413, code: api.CodeTooLarge},
		{name: "one line over 64KB", req: req{body: ndjson(track(1, ""), `{"t":"track","id":"`+uuid(2)+`","p":{"x":"`+big+`"}}`)},
			status: 200, accepted: 1, stored: 1, rejected: []api.Rejection{{ID: uuid(2), Line: 2, Reason: api.RejectTooLarge}}},
		{name: "missing key", req: req{body: good, headers: map[string]string{"Authorization": ""}}, status: 401, code: api.CodeInvalidKey},
		{name: "not bearer", req: req{body: good, headers: map[string]string{"Authorization": "Basic " + goodKey}}, status: 401, code: api.CodeInvalidKey},
		{name: "unknown key", req: req{body: good, headers: map[string]string{"Authorization": "Bearer hk_pub_ffffffffffffffffffffffffffffffff"}}, status: 401, code: api.CodeInvalidKey},
		{name: "disabled key", req: req{body: good, headers: map[string]string{"Authorization": "Bearer " + disabledKey}}, status: 403, code: api.CodeProjectDisabled},
		{name: "missing batch id", req: req{body: good, headers: map[string]string{api.HeaderBatchID: ""}}, status: 400, code: api.CodeBadBatch},
		{name: "bad batch id", req: req{body: good, headers: map[string]string{api.HeaderBatchID: "abc"}}, status: 400, code: api.CodeBadBatch},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, nil)
			w := e.post(t, tc.req)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if tc.status != 200 {
				if c := errCode(t, w); c != tc.code {
					t.Fatalf("code %s, want %s", c, tc.code)
				}
				if n := len(e.records(t)); n != 0 {
					t.Fatalf("stored %d records on error", n)
				}
				return
			}
			resp := decodeResp(t, w)
			if resp.Accepted != tc.accepted {
				t.Errorf("accepted %d, want %d", resp.Accepted, tc.accepted)
			}
			if tc.rejected == nil {
				tc.rejected = []api.Rejection{}
			}
			if fmt.Sprint(resp.Rejected) != fmt.Sprint(tc.rejected) {
				t.Errorf("rejected %+v, want %+v", resp.Rejected, tc.rejected)
			}
			if n := len(e.records(t)); n != tc.stored {
				t.Errorf("stored %d, want %d", n, tc.stored)
			}
		})
	}
}

func TestEnrichment(t *testing.T) {
	e := newEnv(t, nil)
	body := ndjson(
		track(1, `{"order_id":12345678901234567890,"$ip":"192.0.2.9","IP":"1.2.3.4","ip_address":"x","keep":"y"}`),
		ctxIOS, identify(2),
		ctxAndroid, peopleSet(3, `{"vip":true}`),
		fmt.Sprintf(`{"t":"people_unset","id":"%s","ts":%d,"d":"%s","k":["a"]}`, strings.ToUpper(uuid(4)), ms(0), distinct),
		fmt.Sprintf(`{"t":"sdk_stats","id":"%s","ts":%d,"dropped":{"expired":2}}`, uuid(5), ms(0)),
	)
	w := e.post(t, req{body: body, gzip: true, headers: map[string]string{api.HeaderBatchID: strings.ToUpper(batchID)}})
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if r := decodeResp(t, w); r.Accepted != 7 || len(r.Rejected) != 0 {
		t.Fatalf("resp %+v", r)
	}
	rs := e.records(t)
	if len(rs) != 5 {
		t.Fatalf("stored %d", len(rs))
	}
	for _, r := range rs {
		if r.V != Version || r.ProjectID != projectID || r.BatchID != batchID || r.ReceivedAt != testNow.UnixMilli() || r.Country != "" {
			t.Errorf("common fields: %+v", r)
		}
	}
	// No ctx before the first record: device fields empty.
	tr := rs[0]
	if tr.Kind != KindTrack || tr.Platform != "" || tr.TZOffset != nil || tr.Name != "export_done" || tr.SessionID != "s-1" {
		t.Errorf("track: %+v", tr)
	}
	if len(tr.Props) != 2 || string(tr.Props["order_id"]) != "12345678901234567890" || string(tr.Props["keep"]) != `"y"` {
		t.Errorf("props after strip: %v", tr.Props)
	}
	// ctx applies to the records after it, until the next ctx (replaced, not merged).
	if id := rs[1]; id.Kind != KindIdentify || id.AnonID != "anon-1" || id.Platform != "ios" || id.DeviceModel != "iPhone16,2" || *id.TZOffset != 540 {
		t.Errorf("identify: %+v", id)
	}
	for _, r := range rs[2:] {
		if r.Platform != "android" || r.AppVersion != "1.5.2" || r.DeviceModel != "" || r.TZOffset == nil || *r.TZOffset != 0 {
			t.Errorf("after second ctx: %+v", r)
		}
	}
	if u := rs[3]; u.Kind != KindPeopleUnset || u.ID != uuid(4) || fmt.Sprint(u.UnsetKeys) != "[a]" {
		t.Errorf("unset: %+v", u)
	}
	if s := rs[4]; s.Kind != KindSDKStats || s.Dropped["expired"] != 2 || s.DistinctID != "" {
		t.Errorf("sdk_stats: %+v", s)
	}
}

func TestClockCorrection(t *testing.T) {
	const skew = 3 * time.Hour
	for _, dir := range []time.Duration{-1, 1} {
		t.Run(fmt.Sprint(dir*skew), func(t *testing.T) {
			e := newEnv(t, nil)
			// The device clock is off by dir·3h: its "now" is testNow+dir·3h.
			devNow := testNow.Add(dir * skew)
			line := fmt.Sprintf(`{"t":"track","id":"%s","ts":%d,"n":"x","d":"y"}`, uuid(1), devNow.Add(-time.Second).UnixMilli())
			w := e.post(t, req{body: ndjson(line), headers: map[string]string{api.HeaderSentAt: fmt.Sprint(devNow.UnixMilli())}})
			if w.Code != 200 {
				t.Fatalf("status %d", w.Code)
			}
			r := e.records(t)[0]
			if r.ClientTS != devNow.Add(-time.Second).UnixMilli() || r.TS != testNow.Add(-time.Second).UnixMilli() {
				t.Errorf("ts %d client_ts %d", r.TS, r.ClientTS)
			}
		})
	}
	t.Run("old device clock still in window after correction", func(t *testing.T) {
		e := newEnv(t, nil)
		devNow := testNow.Add(-40 * 24 * time.Hour) // raw ts would be bad_timestamp
		line := fmt.Sprintf(`{"t":"track","id":"%s","ts":%d,"n":"x","d":"y"}`, uuid(1), devNow.UnixMilli())
		w := e.post(t, req{body: ndjson(line), headers: map[string]string{api.HeaderSentAt: fmt.Sprint(devNow.UnixMilli())}})
		if r := decodeResp(t, w); r.Accepted != 1 {
			t.Fatalf("resp %+v", r)
		}
		if r := e.records(t)[0]; r.TS != testNow.UnixMilli() {
			t.Errorf("ts %d", r.TS)
		}
	})
	t.Run("no sent-at: no correction", func(t *testing.T) {
		e := newEnv(t, nil)
		w := e.post(t, req{body: ndjson(track(1, "")), headers: map[string]string{api.HeaderSentAt: ""}})
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		if r := e.records(t)[0]; r.TS != r.ClientTS || r.TS != ms(-time.Minute) {
			t.Errorf("ts %d client_ts %d", r.TS, r.ClientTS)
		}
	})
}

func TestCountry(t *testing.T) {
	tests := []struct {
		key, header, want string
	}{
		{goodKey, "JP", ""}, // geo off: never read
		{geoKey, "JP", "JP"},
		{geoKey, "jp", "JP"},
		{geoKey, "XX", ""},
		{geoKey, "", ""},
		{geoKey, "J<", ""},
	}
	for _, tc := range tests {
		e := newEnv(t, nil)
		w := e.post(t, req{body: ndjson(track(1, "")), headers: map[string]string{"Authorization": "Bearer " + tc.key, "CF-IPCountry": tc.header}})
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		if got := e.records(t)[0].Country; got != tc.want {
			t.Errorf("key %s header %q: country %q, want %q", tc.key[:10], tc.header, got, tc.want)
		}
	}
}

func TestNoIPInSpool(t *testing.T) {
	ips := []string{"203.0.113.77", "198.51.100.23", "192.0.2.9", "192.0.2.10", "192.0.2.11", "2001:db8::1"}
	e := newEnv(t, nil)
	body := ndjson(ctxIOS,
		track(1, `{"$ip":"192.0.2.9","ip":"192.0.2.10","ip_address":"192.0.2.11","$IP_Address":"2001:db8::1","ok":1}`),
		peopleSet(2, `{"$ip":"192.0.2.9","plan":"pro"}`))
	w := e.post(t, req{body: body, gzip: true, headers: map[string]string{
		"Authorization":    "Bearer " + geoKey,
		"X-Forwarded-For":  "203.0.113.77, 198.51.100.23",
		"CF-Connecting-IP": "198.51.100.23",
		"X-Real-IP":        "203.0.113.77",
		"True-Client-IP":   "203.0.113.77",
		"CF-IPCountry":     "JP",
	}})
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if n := len(e.records(t)); n != 2 {
		t.Fatalf("stored %d", n)
	}
	err := filepath.Walk(e.dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, ip := range ips {
			if bytes.Contains(b, []byte(ip)) {
				t.Errorf("%s contains %s", p, ip)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPersonalPropsStripped(t *testing.T) {
	personal := `"$email":"a@example.com","Email":"b@example.com","$phone":"+10000000000","phone":"1","$name":"N","NAME":"M"`
	setOnce := fmt.Sprintf(`{"t":"people_set_once","id":"%s","ts":%d,"d":"%s","p":{%s,"first_seen":"x"}}`, uuid(3), ms(-time.Minute), distinct, personal)
	e := newEnv(t, nil)
	w := e.post(t, req{body: ndjson(ctxIOS,
		track(1, `{`+personal+`,"keep":1}`),
		peopleSet(2, `{`+personal+`,"plan":"pro"}`),
		setOnce)})
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	recs := e.records(t)
	if len(recs) != 3 {
		t.Fatalf("stored %d", len(recs))
	}
	if w := e.post(t, req{body: ndjson(peopleSet(4, `{"$email":"a@example.com"}`))}); w.Code != 200 || decodeResp(t, w).Accepted != 1 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if n := e.sp.Stats().LastSeq; n != 3 {
		t.Errorf("empty people_set queued: %d records", n)
	}
	// Events keep "name" and "$name" (page and step names); profiles keep
	// a plain "name" but lose "$name".
	want := [][]string{{"$name", "NAME", "keep"}, {"NAME", "plan"}, {"NAME", "first_seen"}}
	for i, r := range recs {
		var got []string
		for k := range r.Props {
			got = append(got, k)
		}
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want[i], ",") {
			t.Errorf("%s: props %v, want %v", r.Kind, got, want[i])
		}
	}
}

func TestSpoolFull(t *testing.T) {
	e := newEnv(t, func(so *spool.Options, _ *Options) { so.MaxBytes = 4096; so.SegmentSize = 4096 })
	body := ndjson(track(1, ""), track(2, ""), track(3, ""), track(4, ""), track(5, ""))
	var last *httptest.ResponseRecorder
	for i := 0; i < 20; i++ {
		last = e.post(t, req{body: body})
		if last.Code != 200 {
			break
		}
	}
	if last.Code != 503 || errCode(t, last) != api.CodeSpoolFull || last.Header().Get(api.HeaderRetryAfter) != "30" {
		t.Fatalf("status %d retry-after %q: %s", last.Code, last.Header().Get(api.HeaderRetryAfter), last.Body.String())
	}
}

func TestSpoolTooLarge(t *testing.T) {
	e := newEnv(t, func(so *spool.Options, _ *Options) { so.MaxBytes = 600; so.SegmentSize = 600 })
	w := e.post(t, req{body: ndjson(track(1, ""), track(2, ""), track(3, ""))})
	if w.Code != 413 || errCode(t, w) != api.CodeTooLarge {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t, func(_ *spool.Options, o *Options) { o.RatePerSec = 1; o.Burst = 2 })
	codes := []int{}
	var last *httptest.ResponseRecorder
	for i := 0; i < 3; i++ {
		last = e.post(t, req{body: ndjson(track(i, ""))})
		codes = append(codes, last.Code)
	}
	if fmt.Sprint(codes) != "[200 200 429]" || errCode(t, last) != api.CodeRateLimited || last.Header().Get(api.HeaderRetryAfter) != "1" {
		t.Fatalf("codes %v retry-after %q", codes, last.Header().Get(api.HeaderRetryAfter))
	}
	// Another key has its own bucket.
	if w := e.post(t, req{body: ndjson(track(9, "")), headers: map[string]string{"Authorization": "Bearer " + geoKey}}); w.Code != 200 {
		t.Fatalf("other key: %d", w.Code)
	}
}

func TestLimiterRefill(t *testing.T) {
	l := newLimiter(10, 1)
	t0 := time.Unix(0, 0)
	if ok, _ := l.allow("k", t0); !ok {
		t.Fatal("first")
	}
	ok, wait := l.allow("k", t0)
	if ok || wait != 100*time.Millisecond {
		t.Fatalf("second: %v %v", ok, wait)
	}
	if ok, _ := l.allow("k", t0.Add(100*time.Millisecond)); !ok {
		t.Fatal("after refill")
	}
	if retryAfterSeconds(100*time.Millisecond) != 1 || retryAfterSeconds(1500*time.Millisecond) != 2 {
		t.Fatal("retryAfterSeconds")
	}
}

func TestConcurrentBatches(t *testing.T) {
	e := newEnv(t, nil)
	const n, per = 64, 50
	var wg sync.WaitGroup
	errs := make(chan string, n)
	for g := 0; g < n; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			lines := []string{ctxIOS}
			for i := 0; i < per; i++ {
				lines = append(lines, track(g*per+i, ""))
			}
			w := e.post(t, req{body: ndjson(lines...), gzip: true})
			if w.Code != 200 {
				errs <- fmt.Sprint(w.Code)
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for s := range errs {
		t.Error("status", s)
	}
	rs := e.records(t)
	if len(rs) != n*per {
		t.Fatalf("stored %d, want %d", len(rs), n*per)
	}
	seen := map[string]bool{}
	for _, r := range rs {
		seen[r.ID] = true
	}
	if len(seen) != n*per {
		t.Fatalf("distinct ids %d", len(seen))
	}
}

func TestRecordRoundTrip(t *testing.T) {
	tz := 0
	in := Record{
		V: Version, Kind: KindTrack, ProjectID: 3, ID: uuid(1), TS: 10, ClientTS: 9, ReceivedAt: 11, BatchID: batchID,
		Name: "a<b>&c", DistinctID: "d", SessionID: "s",
		Props:    map[string]json.RawMessage{"big": json.RawMessage(`9007199254740993`), "f": json.RawMessage(`1.50`), "o": json.RawMessage(`{"x":[1,2]}`)},
		Platform: "ios", TZOffset: &tz, Country: "JP",
	}
	b, err := Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"big":9007199254740993`)) || !bytes.Contains(b, []byte(`"a<b>&c"`)) || !bytes.Contains(b, []byte(`"tz_offset":0`)) {
		t.Fatalf("encoded: %s", b)
	}
	out, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Props["big"]) != "9007199254740993" || string(out.Props["f"]) != "1.50" || *out.TZOffset != 0 {
		t.Fatalf("decoded: %+v", out)
	}
	b2, _ := Encode(out)
	if !bytes.Equal(b, b2) {
		t.Fatalf("not stable:\n%s\n%s", b, b2)
	}
	if _, err := Decode([]byte(`{"v":2,"kind":"track"}`)); !errors.Is(err, ErrVersion) {
		t.Fatalf("v2: %v", err)
	}
	if _, err := Decode([]byte(`{`)); err == nil {
		t.Fatal("bad json")
	}
}

// The big integer survives the whole path: wire → queue → Decode.
func TestBigIntThroughHandler(t *testing.T) {
	e := newEnv(t, nil)
	w := e.post(t, req{body: ndjson(track(1, `{"n":9007199254740993,"m":12345678901234567890}`)), gzip: true})
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	r := e.records(t)[0]
	if string(r.Props["n"]) != "9007199254740993" || string(r.Props["m"]) != "12345678901234567890" {
		t.Fatalf("props %v", r.Props)
	}
}
