package selfmon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xcc3641/hachi/internal/ingest/sentry"
	"github.com/xcc3641/hachi/internal/spool"
)

type fakeSpool struct {
	mu   sync.Mutex
	recs [][]byte
	err  error
	boom bool
}

func (f *fakeSpool) Append(_ context.Context, ps ...[]byte) (spool.Pos, error) {
	if f.boom {
		panic("spool exploded")
	}
	if f.err != nil {
		return spool.Pos{}, f.err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recs = append(f.recs, ps...)
	return spool.Pos{}, nil
}

func (f *fakeSpool) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.recs)
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTest(sp *fakeSpool, c *clock, logs io.Writer) *Reporter {
	if logs == nil {
		logs = io.Discard
	}
	return New(Options{
		Project: "hachi-self", Spool: sp, Release: "hachi@abc123", Environment: "dev",
		Resolve: func(context.Context, string) (int64, error) { return 42, nil },
		Log:     slog.New(slog.NewTextHandler(logs, nil)), Now: c.now,
	})
}

// decode reads one queued record back as the crash consumer would.
func decode(t *testing.T, rec []byte) (sentry.SpoolRecord, map[string]any) {
	t.Helper()
	r, err := sentry.DecodeSpoolRecord(rec)
	if err != nil {
		t.Fatal(err)
	}
	env, err := sentry.Parse(r.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	payload, ok := env.Event()
	if !ok || env.EventID() != r.EventID {
		t.Fatalf("envelope: event %v id %q vs %q", ok, env.EventID(), r.EventID)
	}
	var ev map[string]any
	if err := json.Unmarshal(payload, &ev); err != nil {
		t.Fatal(err)
	}
	return r, ev
}

//go:noinline
func boom() { panic("debug panic from boom") }

func panicAndReport(r *Reporter, component string, f func()) {
	defer func() {
		if v := recover(); v != nil {
			r.Panic(context.Background(), component, v)
		}
	}()
	f()
}

func TestPanicEvent(t *testing.T) {
	sp, c := &fakeSpool{}, &clock{time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	r := newTest(sp, c, nil)
	panicAndReport(r, "http", boom)
	if sp.n() != 1 {
		t.Fatalf("records %d", sp.n())
	}
	rec, ev := decode(t, sp.recs[0])
	if rec.ProjectID != 42 || !rec.ReceivedAt.Equal(c.t) || len(rec.EventID) != 32 {
		t.Errorf("record %+v", rec)
	}
	for k, want := range map[string]string{"platform": "go", "level": "fatal", "release": "hachi@abc123", "environment": "dev", "event_id": rec.EventID} {
		if ev[k] != want {
			t.Errorf("%s = %v, want %s", k, ev[k], want)
		}
	}
	if tags := ev["tags"].(map[string]any); tags["component"] != "http" {
		t.Errorf("tags %v", tags)
	}
	// Nothing about a request or a user, ever.
	for _, k := range []string{"request", "user", "server_name", "extra", "breadcrumbs", "modules"} {
		if _, ok := ev[k]; ok {
			t.Errorf("event has %q", k)
		}
	}
	ex := ev["exception"].(map[string]any)["values"].([]any)[0].(map[string]any)
	if ex["type"] != "panic" || ex["value"] != "debug panic from boom" {
		t.Errorf("exception %v", ex)
	}
	if m := ex["mechanism"].(map[string]any); m["type"] != "panic" || m["handled"] != false {
		t.Errorf("mechanism %v", m)
	}
	frames := ex["stacktrace"].(map[string]any)["frames"].([]any)
	last := frames[len(frames)-1].(map[string]any)
	// Innermost frame = where the panic happened; recover machinery cut off.
	if last["function"] != "boom" || last["module"] != Module+"/internal/selfmon" ||
		last["filename"] != Module+"/internal/selfmon/selfmon_test.go" || last["in_app"] != true || last["lineno"].(float64) == 0 {
		t.Errorf("innermost frame %v", last)
	}
	for _, f := range frames {
		fm := f.(map[string]any)
		if strings.HasPrefix(fm["function"].(string), "gopanic") || strings.Contains(fm["filename"].(string), "/Users/") {
			t.Errorf("frame %v", fm)
		}
		if strings.HasPrefix(fm["module"].(string), "testing") && fm["in_app"] == true {
			t.Errorf("stdlib frame in_app: %v", fm)
		}
	}
}

func TestToFrame(t *testing.T) {
	for _, c := range []struct {
		fn, file string
		want     Frame
	}{
		{"github.com/xcc3641/hachi/internal/app.debugPanic", "/Users/x/src/hachi/internal/app/selfmon.go",
			Frame{"debugPanic", Module + "/internal/app", Module + "/internal/app/selfmon.go", 7, true}},
		{"github.com/xcc3641/hachi/internal/httpd.recoverPanic.func1", "github.com/xcc3641/hachi/internal/httpd/httpd.go",
			Frame{"recoverPanic.func1", Module + "/internal/httpd", Module + "/internal/httpd/httpd.go", 7, true}},
		{"net/http.(*conn).serve", "/usr/local/go/src/net/http/server.go",
			Frame{"(*conn).serve", "net/http", "net/http/server.go", 7, false}},
		{"github.com/xcc3641/hachiother/x.F", "/a/x.go", Frame{"F", "github.com/xcc3641/hachiother/x", "github.com/xcc3641/hachiother/x/x.go", 7, false}},
		{"github.com/jackc/pgx/v5.(*Conn).Query", "/m/pgx/conn.go", Frame{"(*Conn).Query", "github.com/jackc/pgx/v5", "github.com/jackc/pgx/v5/conn.go", 7, false}},
		{"main.main", "/b/cmd/hachi/main.go", Frame{"main", "main", "main/main.go", 7, true}},
		{"runtime.panicIndex", "/go/src/runtime/panic.go", Frame{"panicIndex", "runtime", "runtime/panic.go", 7, false}},
	} {
		if got := ToFrame(c.fn, c.file, 7); got != c.want {
			t.Errorf("ToFrame(%q)\n got %+v\nwant %+v", c.fn, got, c.want)
		}
	}
}

func TestRuntimeErrorType(t *testing.T) {
	sp, c := &fakeSpool{}, &clock{time.Unix(1795700000, 0)}
	r := newTest(sp, c, nil)
	panicAndReport(r, "jobs", func() {
		var m map[string]int
		m["x"] = 1 // assignment to entry in nil map
	})
	_, ev := decode(t, sp.recs[0])
	ex := ev["exception"].(map[string]any)["values"].([]any)[0].(map[string]any)
	if ex["type"] != "runtime.plainError" && !strings.HasPrefix(ex["type"].(string), "runtime.") {
		t.Errorf("type %v", ex["type"])
	}
	if !strings.Contains(ex["value"].(string), "nil map") {
		t.Errorf("value %v", ex["value"])
	}
}

func TestRateLimits(t *testing.T) {
	sp, c := &fakeSpool{}, &clock{time.Unix(1795700000, 0)}
	r := newTest(sp, c, nil)
	for i := 0; i < 20; i++ { // same site
		panicAndReport(r, "http", boom)
	}
	if sp.n() != 1 {
		t.Fatalf("same site x20: %d records, want 1", sp.n())
	}
	for i := 0; i < 20; i++ { // 20 different sites (errors: component + type)
		r.Error(context.Background(), "task-"+string(rune('a'+i)), errors.New("x"))
	}
	if sp.n() != 10 {
		t.Fatalf("global cap: %d records, want 10", sp.n())
	}
	c.t = c.t.Add(time.Minute)
	panicAndReport(r, "http", boom)
	r.Error(context.Background(), "task-a", errors.New("y"))
	if sp.n() != 12 {
		t.Fatalf("next minute: %d records, want 12", sp.n())
	}
}

func TestErrorEvent(t *testing.T) {
	sp, c := &fakeSpool{}, &clock{time.Unix(1795700000, 0)}
	r := newTest(sp, c, nil)
	r.Error(context.Background(), "people-apply", errors.New("people: begin: connection refused"))
	_, ev := decode(t, sp.recs[0])
	ex := ev["exception"].(map[string]any)["values"].([]any)[0].(map[string]any)
	if ev["level"] != "error" || ex["type"] != "error" || ex["stacktrace"] != nil {
		t.Errorf("event %v", ev)
	}
	fp, _ := json.Marshal(ev["fingerprint"])
	if string(fp) != `["hachi-selfmon","people-apply","error"]` {
		t.Errorf("fingerprint %s", fp)
	}
}

// TestNoRecursion: a failure inside the report path (the queue panics, the
// project is missing, the queue is full) is a log line, never a panic.
func TestNoRecursion(t *testing.T) {
	var logs bytes.Buffer
	sp, c := &fakeSpool{boom: true}, &clock{time.Unix(1795700000, 0)}
	r := newTest(sp, c, &logs)
	panicAndReport(r, "http", boom) // must not propagate
	if !strings.Contains(logs.String(), "reporting panicked") {
		t.Errorf("logs %s", logs.String())
	}
	sp.boom, sp.err = false, spool.ErrFull
	c.t = c.t.Add(time.Minute)
	panicAndReport(r, "http", boom)
	if !strings.Contains(logs.String(), "queue full") || sp.n() != 0 {
		t.Errorf("full: logs %s records %d", logs.String(), sp.n())
	}
	miss := New(Options{Project: "nope", Spool: &fakeSpool{}, Log: slog.New(slog.NewTextHandler(&logs, nil)),
		Resolve: func(context.Context, string) (int64, error) { return 0, errors.New("not found") }})
	miss.Error(context.Background(), "x", errors.New("y"))
	if !strings.Contains(logs.String(), "target project not found") {
		t.Errorf("logs %s", logs.String())
	}
	var off *Reporter = New(Options{})
	off.Panic(context.Background(), "http", "x") // nil reporter: no-op
	off.Error(context.Background(), "x", errors.New("y"))
}

func TestRequestIDTag(t *testing.T) {
	sp, c := &fakeSpool{}, &clock{time.Unix(1795700000, 0)}
	r := newTest(sp, c, nil)
	r.Error(WithRequestID(context.Background(), "abc123"), "http", errors.New("x"))
	_, ev := decode(t, sp.recs[0])
	if ev["tags"].(map[string]any)["request_id"] != "abc123" {
		t.Errorf("tags %v", ev["tags"])
	}
}
