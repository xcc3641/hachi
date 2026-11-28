// Package selfmon reports hachi's own panics and failed background tasks to
// one of hachi's projects (HACHI_SELF_PROJECT), as minimal Sentry events
// appended straight to the sentry disk queue: no HTTP, no DSN key. The crash
// pipeline then groups them like any other event.
//
// Privacy: an event carries the panic value or error message, the Go stack
// (function, package, file base name, line), release, environment and a
// component tag. Never a request body, header, client address or user id.
//
// Storm control: one event per crash site per minute, ten per minute in all;
// a full queue drops the event. A failure while reporting is only logged.
package selfmon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/xcc3641/hachi/internal/ingest/sentry"
	"github.com/xcc3641/hachi/internal/spool"
)

// Module is hachi's module path; frames under it are in_app.
const Module = "github.com/xcc3641/hachi"

// EnvProject names the project (slug) events go to; empty = off.
const EnvProject = "HACHI_SELF_PROJECT"

// Appender is the slice of *spool.Spool the reporter writes to.
type Appender interface {
	Append(ctx context.Context, payloads ...[]byte) (spool.Pos, error)
}

// Options configure a Reporter. Project empty = reporting off.
type Options struct {
	Project     string                                                // slug of the target project
	Resolve     func(ctx context.Context, slug string) (int64, error) // slug → projects.id
	Spool       Appender                                              // the sentry queue
	Release     string                                                // "hachi@<sha>"
	Environment string                                                // HACHI_ENV
	Log         *slog.Logger
	Now         func() time.Time

	PerSite int // events per crash site per minute; default 1
	Global  int // events per minute in all; default 10
}

// Reporter turns panics and errors into queued Sentry events. A nil
// *Reporter is valid and reports nothing.
type Reporter struct {
	o Options

	mu       sync.Mutex
	sites    map[string]time.Time // crash site → minute window start
	siteN    map[string]int
	window   time.Time // global minute window start
	globalN  int
	pid      int64     // resolved project id, 0 = not yet
	retryAt  time.Time // next resolve attempt after a miss
	missLogs time.Time
}

// New returns nil when o.Project is empty (reporting off).
func New(o Options) *Reporter {
	if o.Project == "" {
		return nil
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PerSite <= 0 {
		o.PerSite = 1
	}
	if o.Global <= 0 {
		o.Global = 10
	}
	return &Reporter{o: o, sites: map[string]time.Time{}, siteN: map[string]int{}}
}

// Panic reports a recovered panic. Call it from the deferred function that
// recovered v, on the panicking goroutine: the stack is read from there
// (runtime.Callers), cut at runtime.gopanic.
func (r *Reporter) Panic(ctx context.Context, component string, v any) {
	if r == nil {
		return
	}
	frames := panicFrames(callers(2))
	r.report(ctx, Event{Component: component, Level: "fatal", Mechanism: "panic",
		Type: panicType(v), Value: fmt.Sprint(v), Frames: frames})
}

// Error reports a background task that returned err.
func (r *Reporter) Error(ctx context.Context, component string, err error) {
	if r == nil || err == nil {
		return
	}
	r.report(ctx, Event{Component: component, Level: "error", Mechanism: "background_task",
		Type: errType(err), Value: err.Error()})
}

// Event is what one report carries before it becomes Sentry JSON.
type Event struct {
	Component string // tag "component": http or the background task name
	Level     string // fatal (panic) | error
	Mechanism string // panic | background_task
	Type      string
	Value     string
	Frames    []Frame // oldest call first (Sentry order); nil for errors
	RequestID string  // tag request_id (http only; not user data)
}

// Frame is one Sentry stack frame.
type Frame struct {
	Function string `json:"function"`
	Module   string `json:"module,omitempty"`
	Filename string `json:"filename"`
	Lineno   int    `json:"lineno"`
	InApp    bool   `json:"in_app"`
}

type requestIDKey struct{}

// WithRequestID tags reports made under ctx with the HTTP request id.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

func (r *Reporter) report(ctx context.Context, e Event) {
	defer func() {
		if v := recover(); v != nil { // never recurse: selfmon's own failures are logs only
			r.o.Log.Error("selfmon: reporting panicked", "panic", fmt.Sprint(v))
		}
	}()
	if id, ok := ctx.Value(requestIDKey{}).(string); ok {
		e.RequestID = id
	}
	now := r.o.Now()
	if !r.allow(Site(e), now) {
		r.o.Log.Debug("selfmon: rate limited", "component", e.Component)
		return
	}
	pid, err := r.project(ctx, now)
	if err != nil || pid == 0 {
		return
	}
	id := newEventID()
	payload, err := Build(e, id, now, r.o.Release, r.o.Environment)
	if err != nil {
		r.o.Log.Error("selfmon: build event", "err", err)
		return
	}
	env := sentry.Envelope{
		Header: json.RawMessage(`{"event_id":"` + id + `","sent_at":"` + now.UTC().Format(time.RFC3339Nano) + `"}`),
		Items:  []sentry.Item{{Type: "event", Header: json.RawMessage(`{"type":"event"}`), Payload: payload}},
	}
	rec, err := sentry.EncodeSpoolRecord(sentry.SpoolRecord{ProjectID: pid, ReceivedAt: now, EventID: id, Envelope: env.Encode()})
	if err != nil {
		r.o.Log.Error("selfmon: encode", "err", err)
		return
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if _, err := r.o.Spool.Append(actx, rec); err != nil {
		if errors.Is(err, spool.ErrFull) {
			r.o.Log.Warn("selfmon: sentry queue full, event dropped", "component", e.Component)
		} else {
			r.o.Log.Error("selfmon: append", "err", err)
		}
		return
	}
	r.o.Log.Info("selfmon: reported", "component", e.Component, "event_id", id, "type", e.Type)
}

// project resolves the target slug once; a miss is retried after a minute
// (the project may be created while hachi runs) and logged at most once a
// minute.
func (r *Reporter) project(ctx context.Context, now time.Time) (int64, error) {
	r.mu.Lock()
	pid, retry := r.pid, r.retryAt
	r.mu.Unlock()
	if pid != 0 {
		return pid, nil
	}
	if now.Before(retry) {
		return 0, nil
	}
	id, err := r.o.Resolve(ctx, r.o.Project)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.retryAt = now.Add(time.Minute)
		if now.Sub(r.missLogs) >= time.Minute {
			r.missLogs = now
			r.o.Log.Warn("selfmon: target project not found; events dropped", "project", r.o.Project, "err", err)
		}
		return 0, err
	}
	r.pid = id
	return id, nil
}

// allow applies both limits in one fixed-window minute each.
func (r *Reporter) allow(site string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Sub(r.window) >= time.Minute {
		r.window, r.globalN = now, 0
		for s, t := range r.sites { // forget sites idle for a window
			if now.Sub(t) >= time.Minute {
				delete(r.sites, s)
				delete(r.siteN, s)
			}
		}
	}
	if r.globalN >= r.o.Global {
		return false
	}
	if t, ok := r.sites[site]; !ok || now.Sub(t) >= time.Minute {
		r.sites[site], r.siteN[site] = now, 0
	}
	if r.siteN[site] >= r.o.PerSite {
		return false
	}
	r.siteN[site]++
	r.globalN++
	return true
}

// Site is the rate-limit key: the innermost in-app frame (else the innermost
// frame) of a panic; component + type for an error.
func Site(e Event) string {
	for i := len(e.Frames) - 1; i >= 0; i-- {
		if f := e.Frames[i]; f.InApp {
			return fmt.Sprintf("%s:%d", f.Function, f.Lineno)
		}
	}
	if n := len(e.Frames); n > 0 {
		return fmt.Sprintf("%s:%d", e.Frames[n-1].Function, e.Frames[n-1].Lineno)
	}
	return e.Component + "|" + e.Type
}

const maxValue = 1024

// Build renders the Sentry event JSON. Deterministic for a given input.
func Build(e Event, eventID string, now time.Time, release, environment string) ([]byte, error) {
	type stacktrace struct {
		Frames []Frame `json:"frames"`
	}
	type mechanism struct {
		Type    string `json:"type"`
		Handled bool   `json:"handled"`
	}
	type exception struct {
		Type       string      `json:"type"`
		Value      string      `json:"value"`
		Module     string      `json:"module,omitempty"`
		Mechanism  mechanism   `json:"mechanism"`
		Stacktrace *stacktrace `json:"stacktrace,omitempty"`
	}
	ex := exception{Type: e.Type, Value: truncate(e.Value, maxValue),
		Mechanism: mechanism{Type: e.Mechanism, Handled: e.Mechanism != "panic"}}
	if len(e.Frames) > 0 {
		ex.Stacktrace = &stacktrace{Frames: e.Frames}
	}
	tags := map[string]string{"component": e.Component, "hachi.selfmon": "1"}
	if e.RequestID != "" {
		tags["request_id"] = e.RequestID
	}
	ev := map[string]any{
		"event_id":    eventID,
		"timestamp":   now.UTC().Format(time.RFC3339Nano),
		"platform":    "go",
		"level":       e.Level,
		"logger":      "hachi.selfmon",
		"release":     release,
		"environment": environment,
		"tags":        tags,
		"sdk":         map[string]string{"name": "hachi.selfmon", "version": "1"},
		"contexts": map[string]any{
			"runtime": map[string]string{"name": "go", "version": runtime.Version()},
			"os":      map[string]string{"name": runtime.GOOS},
		},
		"exception": map[string]any{"values": []exception{ex}},
	}
	if len(e.Frames) == 0 {
		// No stack to group by: one issue per task and error type, not per message.
		ev["fingerprint"] = []string{"hachi-selfmon", e.Component, e.Type}
	}
	return json.Marshal(ev)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// panicType: the dynamic type of an error / runtime.Error value, else
// "panic" (panic("…") with a string or another plain value).
func panicType(v any) string {
	if err, ok := v.(error); ok {
		return errType(err)
	}
	return "panic"
}

func errType(err error) string {
	t := fmt.Sprintf("%T", err)
	switch t {
	case "*errors.errorString", "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		return "error"
	}
	return strings.TrimPrefix(t, "*")
}

func callers(skip int) []uintptr {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(skip+1, pcs)
	return pcs[:n]
}

// panicFrames converts program counters (innermost first) into Sentry frames
// (outermost first), dropping everything up to and including runtime.gopanic
// (the recover machinery) and runtime.goexit. Without gopanic (not called
// during a panic) every frame is kept.
func panicFrames(pcs []uintptr) []Frame {
	var all []runtime.Frame
	it := runtime.CallersFrames(pcs)
	for {
		f, more := it.Next()
		all = append(all, f)
		if !more {
			break
		}
	}
	for i, f := range all {
		if f.Function == "runtime.gopanic" {
			all = all[i+1:]
			break
		}
	}
	out := make([]Frame, 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		f := all[i]
		if f.Function == "runtime.goexit" || f.Function == "" {
			continue
		}
		out = append(out, ToFrame(f.Function, f.File, f.Line))
	}
	return out
}

// ToFrame splits a Go function name ("github.com/x/y/pkg.(*T).M.func1") into
// package (module) and function, names the file by package path + base name
// (no build-machine directories) and marks hachi's own packages in_app (path
// under github.com/xcc3641/hachi).
func ToFrame(function, file string, line int) Frame {
	pkg, fn := splitFunc(function)
	name := path.Base(strings.ReplaceAll(file, "\\", "/"))
	if pkg != "" {
		name = pkg + "/" + name
	}
	// "main" is cmd/hachi: the only main package in this binary.
	inApp := pkg == Module || strings.HasPrefix(pkg, Module+"/") || pkg == "main"
	return Frame{Function: fn, Module: pkg, Filename: name, Lineno: line, InApp: inApp}
}

func splitFunc(full string) (pkg, fn string) {
	slash := strings.LastIndex(full, "/")
	dot := strings.Index(full[slash+1:], ".")
	if dot < 0 {
		return "", full
	}
	cut := slash + 1 + dot
	return full[:cut], full[cut+1:]
}

func newEventID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}
