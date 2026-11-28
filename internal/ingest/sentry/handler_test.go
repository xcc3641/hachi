package sentry

import (
	"bytes"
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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/internal/spool"
)

const (
	testProject = "071a55d7-1bbb-425b-92b1-e128e53da411"
	testKey     = "0123456789abcdef0123456789abcdef"
	testPID     = int64(7)
	disabledKey = "ffffffffffffffffffffffffffffffff"
)

// resolver is auth.Static plus one disabled key.
type resolver struct{ *auth.Static }

func (r resolver) SentryKey(ctx context.Context, proj, key string) (auth.ProjectRef, error) {
	if key == disabledKey {
		return auth.ProjectRef{}, auth.ErrDisabled
	}
	return r.Static.SentryKey(ctx, proj, key)
}

type rig struct {
	t     *testing.T
	h     *Handler
	srv   http.Handler
	sp    *spool.Spool
	dir   string
	logs  *bytes.Buffer
	logMu *sync.Mutex
}

type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (s syncWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(b)
}

func newRig(t *testing.T, mod func(*Options)) *rig {
	t.Helper()
	dir := t.TempDir()
	opts := spool.DefaultOptions()
	opts.Consumers = []string{"crash"}
	opts.Sync = spool.SyncPlain
	sp, err := spool.Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sp.Close() })
	keys := auth.NewStatic()
	keys.AddSentryKey(testKey, auth.ProjectRef{ID: testPID, Slug: "clipapp", SentryProject: testProject})
	keys.AddSentryKey(disabledKey, auth.ProjectRef{ID: testPID, SentryProject: testProject})
	logs, mu := &bytes.Buffer{}, &sync.Mutex{}
	log := slog.New(slog.NewJSONHandler(syncWriter{mu, logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := Options{Keys: resolver{keys}, Spool: sp, Log: log, RateLimit: -1}
	if mod != nil {
		mod(&o)
	}
	h := New(o)
	mux := http.NewServeMux()
	h.Register(mux)
	return &rig{t: t, h: h, srv: httpd.Handler(mux, log), sp: sp, dir: dir, logs: logs, logMu: mu}
}

func (r *rig) post(path string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	r.t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.RemoteAddr = "203.0.113.77:5555"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.srv.ServeHTTP(w, req)
	return w
}

func authHdr(extra map[string]string) map[string]string {
	h := map[string]string{"X-Sentry-Auth": "Sentry sentry_key=" + testKey + ", sentry_version=7, sentry_client=sentry.dart/9.30.1"}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

// records drains every spool record written so far.
func (r *rig) records() []SpoolRecord {
	r.t.Helper()
	es, err := r.sp.Consumer("crash").Read(context.Background(), 10000, 0)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		r.t.Fatal(err)
	}
	var out []SpoolRecord
	for _, e := range es {
		rec, err := DecodeSpoolRecord(e.Data)
		if err != nil {
			r.t.Fatal(err)
		}
		out = append(out, rec)
	}
	return out
}

// noRecords asserts nothing is in the spool (Read with wait 0 blocks until
// one record exists, so check the stats instead).
func (r *rig) noRecords() {
	r.t.Helper()
	if n := r.sp.Stats().LastSeq; n != 0 {
		r.t.Fatalf("spool has %d records, want 0", n)
	}
}

func envelopePath() string { return "/api/" + testProject + "/envelope/" }

func eventAndAttachment(event string, att []byte) []byte {
	var b bytes.Buffer
	b.WriteString(`{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc","sent_at":"2026-11-27T00:00:00Z","sdk":{"name":"sentry.dart","version":"9.30.1"}}` + "\n")
	fmt.Fprintf(&b, "{\"type\":\"event\",\"length\":%d}\n%s\n", len(event), event)
	fmt.Fprintf(&b, "{\"type\":\"attachment\",\"length\":%d,\"filename\":\"export_log.bin\",\"content_type\":\"application/octet-stream\",\"attachment_type\":\"event.attachment\"}\n", len(att))
	b.Write(att)
	b.WriteString("\n")
	return b.Bytes()
}

func TestEnvelopeWithBinaryAttachment(t *testing.T) {
	r := newRig(t, nil)
	body := eventAndAttachment(`{"message":"boom","level":"error"}`, binaryBlob)
	w := r.post(envelopePath(), compress(t, "gzip", body), authHdr(map[string]string{"Content-Encoding": "gzip"}))
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := strings.TrimSpace(w.Body.String()); got != `{"id":"9ec79c33ec9942ab8353589fcb2e04dc"}` {
		t.Errorf("body = %s", got)
	}
	if w.Header().Get("X-Hachi") != "1" {
		t.Error("missing X-Hachi")
	}
	recs := r.records()
	if len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
	rec := recs[0]
	if rec.ProjectID != testPID || rec.EventID != "9ec79c33ec9942ab8353589fcb2e04dc" || time.Since(rec.ReceivedAt) > time.Minute {
		t.Errorf("record header = %+v", rec)
	}
	env, err := Parse(rec.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	as := env.Attachments()
	if len(as) != 1 || !bytes.Equal(as[0].Data, binaryBlob) || as[0].Filename != "export_log.bin" || as[0].ContentType != "application/octet-stream" {
		t.Fatalf("attachments = %+v", as)
	}
	ev, _ := env.Event()
	// The payload had no event_id, so it gets the envelope's.
	if string(ev) != `{"message":"boom","level":"error","event_id":"9ec79c33ec9942ab8353589fcb2e04dc"}` {
		t.Errorf("event = %s", ev)
	}
}

func TestDroppedItemTypes(t *testing.T) {
	r := newRig(t, nil)
	types := []string{"transaction", "span", "log", "session", "sessions", "client_report", "profile", "profile_chunk",
		"check_in", "statsd", "replay_event", "replay_recording", "replay_video", "user_report", "feedback", "otel_log", "made_up_type"}
	for _, typ := range types {
		body := fmt.Sprintf("{\"sent_at\":\"2026-11-27T00:00:00Z\"}\n{\"type\":%q,\"length\":2}\n{}\n", typ)
		w := r.post(envelopePath(), []byte(body), authHdr(nil))
		if w.Code != 200 {
			t.Fatalf("%s: status %d %s", typ, w.Code, w.Body)
		}
		if strings.TrimSpace(w.Body.String()) != "{}" {
			t.Errorf("%s: body %s", typ, w.Body)
		}
	}
	r.noRecords()
	snap := r.h.DroppedSnapshot()[testPID]
	for _, typ := range types {
		want := typ
		if typ == "made_up_type" {
			want = "unknown"
		}
		if snap[want] != 1 {
			t.Errorf("%s: count %d, want 1 (snapshot %v)", typ, snap[want], snap)
		}
	}
	// Mixed: event kept, session and transaction counted, one record.
	body := "{\"event_id\":\"11111111111111111111111111111111\"}\n{\"type\":\"session\"}\n{\"sid\":\"x\"}\n{\"type\":\"event\"}\n{\"a\":1}\n{\"type\":\"client_report\"}\n{}\n"
	if w := r.post(envelopePath(), []byte(body), authHdr(nil)); w.Code != 200 {
		t.Fatalf("mixed: %d %s", w.Code, w.Body)
	}
	recs := r.records()
	env, _ := Parse(recs[0].Envelope)
	if len(recs) != 1 || len(env.Items) != 1 || env.Items[0].Type != "event" {
		t.Fatalf("mixed: records %d, items %+v", len(recs), env.Items)
	}
	if s := r.h.DroppedSnapshot()[testPID]; s["session"] != 2 || s["client_report"] != 2 {
		t.Errorf("mixed counts %v", s)
	}
}

func TestAuthSources(t *testing.T) {
	body := []byte("{\"event_id\":\"11111111111111111111111111111111\"}\n{\"type\":\"event\"}\n{}\n")
	dsnBody := []byte("{\"event_id\":\"11111111111111111111111111111111\",\"dsn\":\"https://" + testKey + "@sentry.example.com/" + testProject + "\"}\n{\"type\":\"event\"}\n{}\n")
	cases := []struct {
		name string
		path string
		body []byte
		hdr  map[string]string
		want int
	}{
		{"X-Sentry-Auth", envelopePath(), body, authHdr(nil), 200},
		{"X-Sentry-Auth without scheme", envelopePath(), body, map[string]string{"X-Sentry-Auth": "sentry_version=7,sentry_key=" + testKey}, 200},
		{"Authorization", envelopePath(), body, map[string]string{"Authorization": `Sentry sentry_key="` + testKey + `", sentry_version=7`}, 200},
		{"query", envelopePath() + "?sentry_key=" + testKey + "&sentry_version=7", body, nil, 200},
		{"envelope dsn", envelopePath(), dsnBody, nil, 200},
		{"header beats dsn", envelopePath(), dsnBody, map[string]string{"X-Sentry-Auth": "Sentry sentry_key=" + strings.Repeat("0", 32)}, 401},
		{"wrong key", envelopePath(), body, map[string]string{"X-Sentry-Auth": "Sentry sentry_key=" + strings.Repeat("a", 32)}, 401},
		{"unknown project", "/api/00000000-0000-4000-8000-000000000000/envelope/", body, authHdr(nil), 401},
		{"missing key", envelopePath(), body, nil, 401},
		{"bearer is not a key", envelopePath(), body, map[string]string{"Authorization": "Bearer " + testKey}, 401},
		{"disabled", envelopePath(), body, map[string]string{"X-Sentry-Auth": "Sentry sentry_key=" + disabledKey}, 403},
	}
	r := newRig(t, nil)
	var bodies401 []string
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := r.post(c.path, c.body, c.hdr)
			if w.Code != c.want {
				t.Fatalf("status %d, want %d: %s", w.Code, c.want, w.Body)
			}
			if c.want != 200 {
				var e struct{ Detail string }
				if json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Detail == "" || w.Header().Get("X-Sentry-Error") == "" {
					t.Errorf("error body %q", w.Body)
				}
			}
			if c.name == "wrong key" || c.name == "unknown project" {
				bodies401 = append(bodies401, w.Body.String())
			}
		})
	}
	if len(bodies401) == 2 && bodies401[0] != bodies401[1] {
		t.Errorf("wrong key and unknown project answer differently: %q vs %q", bodies401[0], bodies401[1])
	}
}

func TestRoutesAndStore(t *testing.T) {
	r := newRig(t, nil)
	body := []byte("{}\n{\"type\":\"event\"}\n{\"event_id\":\"22222222222222222222222222222222\"}\n")
	for _, p := range []string{envelopePath(), strings.TrimSuffix(envelopePath(), "/")} {
		if w := r.post(p, body, authHdr(nil)); w.Code != 200 {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	store := []byte(`{"event_id":"33333333-3333-3333-3333-333333333333","message":"legacy","user":{"ip_address":"203.0.113.77"}}`)
	for _, p := range []string{"/api/" + testProject + "/store/", "/api/" + testProject + "/store"} {
		w := r.post(p, compress(t, "deflate", store), authHdr(map[string]string{"Content-Encoding": "deflate"}))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "33333333333333333333333333333333") {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	recs := r.records()
	if len(recs) != 4 {
		t.Fatalf("records = %d", len(recs))
	}
	env, err := Parse(recs[2].Envelope)
	if err != nil {
		t.Fatal(err)
	}
	ev, ok := env.Event()
	if !ok || env.EventID() != "33333333333333333333333333333333" || strings.Contains(string(ev), "203.0.113.77") || !strings.Contains(string(ev), `"message":"legacy"`) {
		t.Errorf("store envelope: id %q event %s", env.EventID(), ev)
	}
	if recs[0].EventID != "22222222222222222222222222222222" {
		t.Errorf("event id from payload: %q", recs[0].EventID)
	}

	req := httptest.NewRequest(http.MethodOptions, envelopePath(), nil)
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	w := httptest.NewRecorder()
	r.srv.ServeHTTP(w, req)
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "x-sentry-auth") {
		t.Errorf("preflight: %d %v", w.Code, w.Header())
	}
	if w := r.post("/api/"+testProject+"/envelope/", []byte("not an envelope"), authHdr(nil)); w.Code != 400 || !strings.Contains(w.Body.String(), "detail") {
		t.Errorf("bad envelope: %d %s", w.Code, w.Body)
	}
	if w := r.post("/api/"+testProject+"/store/", []byte("[1,2]"), authHdr(nil)); w.Code != 400 {
		t.Errorf("bad store body: %d", w.Code)
	}
	if w := r.post(envelopePath(), []byte("{}\n{\"type\":\"event\"}\n[1]\n"), authHdr(nil)); w.Code != 400 {
		t.Errorf("event not an object: %d", w.Code)
	}
}

func TestStripsIPsEverywhere(t *testing.T) {
	r := newRig(t, nil)
	hdr := authHdr(map[string]string{
		"X-Forwarded-For":  "198.51.100.23, 203.0.113.77",
		"X-Real-IP":        "192.0.2.55",
		"CF-Connecting-IP": "2001:db8::1234",
		"Content-Encoding": "zstd",
	})
	body := eventAndAttachment(dirtyEvent, []byte("attachment body"))
	body = bytes.Replace(body, []byte(`{"event_id"`), []byte(`{"forwarded_for":"203.0.113.77","event_id"`), 1)
	if w := r.post(envelopePath(), compress(t, "zstd", body), hdr); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	recs := r.records()
	env, _ := Parse(recs[0].Envelope)
	ev, _ := env.Event()
	if !strings.Contains(string(ev), `"user":{"id":"u1","geo":{"country_code":"JP"}}`) {
		t.Errorf("event lost fields: %s", ev)
	}
	r.logMu.Lock()
	logs := r.logs.String()
	r.logMu.Unlock()
	if !strings.Contains(logs, `"path":"/api/`) {
		t.Fatalf("access log not captured: %s", logs)
	}
	err := filepath.Walk(r.dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		for _, ip := range testIPs {
			if bytes.Contains(b, []byte(ip)) {
				t.Errorf("%s found in %s", ip, p)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ip := range testIPs {
		if strings.Contains(logs, ip) {
			t.Errorf("%s found in logs", ip)
		}
	}
}

func TestRateLimit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newRig(t, func(o *Options) { o.RateLimit, o.RateBurst, o.Now = 0.5, 2, func() time.Time { return now } })
	body := []byte("{}\n{\"type\":\"session\"}\n{}\n")
	for i := 0; i < 2; i++ {
		if w := r.post(envelopePath(), body, authHdr(nil)); w.Code != 200 {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	w := r.post(envelopePath(), body, authHdr(nil))
	if w.Code != 429 || w.Header().Get("Retry-After") != "2" || w.Header().Get("X-Sentry-Rate-Limits") != "2::project:hachi_project_rate" {
		t.Fatalf("429: %d %v", w.Code, w.Header())
	}
	now = now.Add(2 * time.Second)
	if w := r.post(envelopePath(), body, authHdr(nil)); w.Code != 200 {
		t.Fatalf("after refill: %d", w.Code)
	}
}

func TestSizeLimits(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Limits = Limits{MaxBodyBytes: 4096, MaxDecompressedBytes: 8192} })
	big := eventAndAttachment(`{}`, bytes.Repeat([]byte("x"), 5000))
	if w := r.post(envelopePath(), big, authHdr(nil)); w.Code != 413 {
		t.Errorf("body over limit: %d", w.Code)
	}
	bomb := compress(t, "gzip", eventAndAttachment(`{}`, make([]byte, 1<<20)))
	if w := r.post(envelopePath(), bomb, authHdr(map[string]string{"Content-Encoding": "gzip"})); w.Code != 413 {
		t.Errorf("bomb: %d", w.Code)
	}
	if w := r.post(envelopePath(), []byte("{}"), authHdr(map[string]string{"Content-Encoding": "lzma"})); w.Code != 415 {
		t.Errorf("unknown encoding: %d", w.Code)
	}
	r.noRecords()
}

type fullSpool struct{ err error }

func (f fullSpool) Append(context.Context, ...[]byte) (spool.Pos, error) { return spool.Pos{}, f.err }

func TestSpoolErrors(t *testing.T) {
	body := []byte("{}\n{\"type\":\"event\"}\n{}\n")
	for _, c := range []struct {
		err  error
		want int
	}{{spool.ErrTooLarge, 413}, {spool.ErrClosed, 503}} {
		r := newRig(t, func(o *Options) { o.Spool = fullSpool{c.err} })
		w := r.post(envelopePath(), body, authHdr(nil))
		if w.Code != c.want {
			t.Errorf("%v: %d", c.err, w.Code)
		}
	}
}

// TestSpoolFullDropsConnection (D20): a full queue gets no response at all,
// through the httpd middleware, so SDKs keep the envelope in their cache.
func TestSpoolFullDropsConnection(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Spool = fullSpool{spool.ErrFull} })
	body := []byte("{}\n{\"type\":\"event\"}\n{}\n")
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Fatalf("recovered %v, want http.ErrAbortHandler", v)
			}
		}()
		w := r.post(envelopePath(), body, authHdr(nil))
		t.Fatalf("handler answered %d", w.Code)
	}()

	// Over a real connection the client sees a transport error, not a status.
	srv := httptest.NewServer(r.srv)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+envelopePath(), bytes.NewReader(body))
	for k, v := range authHdr(nil) {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("got status %d, want a dropped connection", resp.StatusCode)
	}
	if snap := r.h.DroppedSnapshot(); len(snap) != 0 {
		t.Fatalf("counted drops on a refused envelope: %v", snap)
	}
}

func TestConcurrentIngest(t *testing.T) {
	r := newRig(t, nil)
	const workers, each = 16, 25
	var wg sync.WaitGroup
	errs := make(chan string, workers*each)
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				var body []byte
				if i%2 == 0 {
					body = eventAndAttachment(fmt.Sprintf(`{"g":%d,"i":%d,"user":{"ip_address":"203.0.113.77"}}`, g, i), binaryBlob)
					body = bytes.Replace(body, []byte(`"event_id":"9ec79c33ec9942ab8353589fcb2e04dc",`), nil, 1)
				} else {
					body = []byte("{}\n{\"type\":\"session\"}\n{}\n{\"type\":\"transaction\"}\n{}\n")
				}
				if w := r.post(envelopePath(), compress(t, "gzip", body), authHdr(nil)); w.Code != 200 {
					errs <- fmt.Sprintf("%d/%d: %d %s", g, i, w.Code, w.Body)
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	recs := r.records()
	if want := workers * (each + 1) / 2; len(recs) != want {
		t.Fatalf("records = %d, want %d", len(recs), want)
	}
	ids := map[string]bool{}
	for _, rec := range recs {
		env, _ := Parse(rec.Envelope)
		if as := env.Attachments(); len(as) != 1 || !bytes.Equal(as[0].Data, binaryBlob) {
			t.Fatal("attachment corrupted")
		}
		ev, _ := env.Event()
		if bytes.Contains(ev, []byte("203.0.113.77")) {
			t.Fatal("ip survived")
		}
		ids[rec.EventID] = true
	}
	if len(ids) != len(recs) {
		t.Errorf("generated event ids collide: %d unique of %d", len(ids), len(recs))
	}
	s := r.h.DroppedSnapshot()[testPID]
	if want := int64(workers * (each / 2)); s["session"] != want || s["transaction"] != want {
		t.Errorf("counts %v, want %d each", s, want)
	}
}

func TestSpoolRecordRoundTrip(t *testing.T) {
	at := time.UnixMilli(1_790_000_000_123).UTC()
	for _, id := range []string{"9ec79c33ec9942ab8353589fcb2e04dc", ""} {
		in := SpoolRecord{ProjectID: 1<<40 + 3, ReceivedAt: at, EventID: id, Envelope: append([]byte("{}\n"), binaryBlob...)}
		b, err := EncodeSpoolRecord(in)
		if err != nil {
			t.Fatal(err)
		}
		out, err := DecodeSpoolRecord(b)
		if err != nil {
			t.Fatal(err)
		}
		if out.ProjectID != in.ProjectID || !out.ReceivedAt.Equal(at) || out.EventID != id || !bytes.Equal(out.Envelope, in.Envelope) {
			t.Fatalf("round trip: %+v", out)
		}
	}
	if _, err := EncodeSpoolRecord(SpoolRecord{EventID: "xyz"}); err == nil {
		t.Error("bad event id accepted")
	}
	for _, bad := range [][]byte{nil, make([]byte, 10), append([]byte{9}, make([]byte, 40)...)} {
		if _, err := DecodeSpoolRecord(bad); !errors.Is(err, ErrBadSpoolRecord) {
			t.Errorf("decode %v: %v", bad, err)
		}
	}
}

type fakeDB struct {
	mu   sync.Mutex
	rows map[string]int64
	fail func(project int64) error
}

func (f *fakeDB) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := args[0].(int64)
	if f.fail != nil {
		if err := f.fail(p); err != nil {
			return pgconn.CommandTag{}, err
		}
	}
	day := args[1].(time.Time).Format(time.DateOnly)
	f.rows[fmt.Sprintf("%d/%s/%s/%s", p, day, args[2], args[3])] += args[4].(int64)
	return pgconn.CommandTag{}, nil
}

func TestCounterFlush(t *testing.T) {
	db := &fakeDB{rows: map[string]int64{}}
	down := true
	db.fail = func(p int64) error {
		if p == 99 {
			return &pgconn.PgError{Code: "23503"}
		}
		if down {
			return errors.New("connection refused")
		}
		return nil
	}
	c := newCounters()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	day := time.Date(2026, 11, 27, 23, 0, 0, 0, time.UTC)
	c.add(7, day, "session", 3)
	c.add(7, day, "session", 2)
	c.add(7, day, "weird", 1)
	c.add(99, day, "log", 1)

	if err := c.flush(context.Background(), db, log); err == nil {
		t.Fatal("flush with Postgres down returned nil")
	}
	c.add(7, day, "session", 1) // keeps accumulating while down
	down = false
	if err := c.flush(context.Background(), db, log); err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{
		"7/2026-11-27/sentry_item_dropped/session": 6,
		"7/2026-11-27/sentry_item_dropped/unknown": 1,
	}
	if fmt.Sprint(db.rows) != fmt.Sprint(want) {
		t.Fatalf("rows = %v, want %v", db.rows, want)
	}
	if len(c.pending) != 0 {
		t.Errorf("pending after flush: %v", c.pending)
	}
	if err := c.flush(context.Background(), db, log); err != nil || len(db.rows) != 2 {
		t.Errorf("empty flush: %v %v", err, db.rows)
	}
	if s := c.snapshot(); s[7]["session"] != 6 || s[99]["log"] != 1 {
		t.Errorf("snapshot %v", s)
	}
}

// TestAcceptedCounted: event and attachment items that went into the queue
// count under sentry_accepted; dropped item types stay under
// sentry_item_dropped.
func TestAcceptedCounted(t *testing.T) {
	r := newRig(t, nil)
	body := "{\"event_id\":\"22222222222222222222222222222222\"}\n" +
		"{\"type\":\"event\"}\n{\"a\":1}\n" +
		"{\"type\":\"attachment\",\"length\":2,\"filename\":\"a.txt\"}\nhi\n" +
		"{\"type\":\"attachment\",\"length\":3,\"filename\":\"b.txt\"}\nbye\n" +
		"{\"type\":\"session\"}\n{\"sid\":\"x\"}\n"
	if w := r.post(envelopePath(), []byte(body), authHdr(nil)); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	db := &fakeDB{rows: map[string]int64{}}
	if err := r.h.counters.flush(context.Background(), db, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for k, n := range db.rows {
		parts := strings.SplitN(k, "/", 3) // project/day/kind/reason
		got[parts[2]] = n
	}
	want := map[string]int64{"sentry_accepted/event": 1, "sentry_accepted/attachment": 2, "sentry_item_dropped/session": 1}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("counters %v, want %v", got, want)
	}
}

func TestFromEnv(t *testing.T) {
	env := map[string]string{EnvMaxBodyBytes: "1048576", EnvRateLimit: "-1", EnvRateBurst: "5"}
	var o Options
	if err := o.FromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
		t.Fatal(err)
	}
	if o.Limits.MaxBodyBytes != 1<<20 || o.Limits.MaxDecompressedBytes != 0 || o.RateLimit != -1 || o.RateBurst != 5 {
		t.Fatalf("%+v", o)
	}
	env[EnvRateLimit] = "lots"
	if err := o.FromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err == nil {
		t.Fatal("bad value accepted")
	}
}
