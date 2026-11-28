// Ported from crashlite internal/native/nativetest/nativetest.go @7ce0ebf (author: Hugo).

// Package symtest provides test helpers for symbolication: an in-memory
// Source and sentry_dart-shaped events built from the stacks recorded in
// third_party/dartsym/testdata.
package symtest

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentryevent"
)

const (
	// Debug ids of the recorded symbols, as sentry-cli and sentry_dart compute them.
	AndroidDebugID = "aee3b3ce-4ef8-5745-4e46-22561ee7caf8"
	IOSDebugID     = "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea"
)

// Project is the project the tests store files under.
var Project = debugfiles.Project{ID: 1, SentryProject: "7d3c7a52-3c8e-4c1e-9d55-6a1c3a6f0b11"}

// Testdata is the absolute path of third_party/dartsym/testdata/name.
func Testdata(name string) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "third_party", "dartsym", "testdata", name)
}

// MemSource is an in-memory symbolicate.Source that also records touches.
type MemSource struct {
	mu      sync.Mutex
	files   map[string][]byte
	opens   int
	touches []string
}

func key(p debugfiles.Project, id string, k debugfiles.Kind) string {
	id, _ = debugfiles.NormalizeDebugID(id)
	return p.SentryProject + "/" + id + "/" + string(k)
}

// Put stores a file.
func (m *MemSource) Put(p debugfiles.Project, id string, k debugfiles.Kind, b []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil {
		m.files = map[string][]byte{}
	}
	m.files[key(p, id, k)] = b
}

// PutString stores a file given as text.
func (m *MemSource) PutString(p debugfiles.Project, id string, k debugfiles.Kind, s string) {
	m.Put(p, id, k, []byte(s))
}

type file struct{ *bytes.Reader }

func (file) Close() error { return nil }

// Open implements symbolicate.Source.
func (m *MemSource) Open(_ context.Context, p debugfiles.Project, id string, k debugfiles.Kind) (debugfiles.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.opens++
	b, ok := m.files[key(p, id, k)]
	if !ok {
		return nil, debugfiles.ErrNotFound
	}
	return file{bytes.NewReader(b)}, nil
}

// Opens returns how many times Open was called.
func (m *MemSource) Opens() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opens
}

// TouchingSource is a MemSource that implements symbolicate.Toucher.
type TouchingSource struct{ MemSource }

// TouchLastUsed records "<sentry_project>/<debug_id>/<kind>".
func (m *TouchingSource) TouchLastUsed(_ context.Context, p debugfiles.Project, id string, k debugfiles.Kind) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.touches = append(m.touches, key(p, id, k))
	return nil
}

// Touches returns the recorded touches.
func (m *TouchingSource) Touches() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.touches...)
}

// Gunzip reads a .gz file.
func Gunzip(t testing.TB, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// PutSymbols stores a gzipped dartsym testdata debug file.
func PutSymbols(t testing.TB, s *MemSource, p debugfiles.Project, debugID string, kind debugfiles.Kind, gz string) {
	t.Helper()
	s.Put(p, debugID, kind, Gunzip(t, Testdata(gz)))
}

var (
	absRE  = regexp.MustCompile(`#\d+ abs ([0-9a-f]+)`)
	baseRE = regexp.MustCompile(`isolate_dso_base: ([0-9a-f]+)`)
)

// Event is what sentry_dart sends for an obfuscated stack.
type Event struct {
	Stack     string // testdata stack file, e.g. "android_arm64_stack.txt"
	ImageType string // "elf" or "macho"
	DebugID   string
	Type      string // obfuscated runtimeType, e.g. "Dz"
	Value     string
	Shift     uint64 // moves the load address (ASLR) without changing offsets
}

// Payload builds the event JSON: one native frame per "abs" line, oldest
// first, plus the Dart snapshot image in debug_meta.
func (e Event) Payload(t testing.TB) []byte {
	t.Helper()
	raw, err := os.ReadFile(Testdata(e.Stack))
	if err != nil {
		t.Fatal(err)
	}
	var base uint64
	fmt.Sscanf(baseRE.FindStringSubmatch(string(raw))[1], "%x", &base)
	var frames []map[string]any
	for _, m := range absRE.FindAllStringSubmatch(string(raw), -1) {
		var abs uint64
		fmt.Sscanf(m[1], "%x", &abs)
		frames = append([]map[string]any{{"platform": "native", "instruction_addr": fmt.Sprintf("0x%x", abs+e.Shift)}}, frames...)
	}
	ev := map[string]any{
		"event_id": "0123456789abcdef0123456789abcdef",
		"platform": "other",
		"level":    "error",
		"exception": map[string]any{"values": []any{map[string]any{
			"type": e.Type, "value": e.Value,
			"mechanism":  map[string]any{"type": "PlatformDispatcher.onError", "handled": false},
			"stacktrace": map[string]any{"frames": frames},
		}}},
		"debug_meta": map[string]any{"images": []any{map[string]any{
			"type": e.ImageType, "image_addr": fmt.Sprintf("0x%x", base+e.Shift), "debug_id": e.DebugID,
		}}},
	}
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Parsed returns Payload as an event.
func (e Event) Parsed(t testing.TB) *sentryevent.Event {
	t.Helper()
	return MustParse(t, e.Payload(t))
}

// MustParse parses an event payload.
func MustParse(t testing.TB, b []byte) *sentryevent.Event {
	t.Helper()
	ev, err := sentryevent.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// Encode encodes an event.
func Encode(t testing.TB, ev *sentryevent.Event) []byte {
	t.Helper()
	b, err := ev.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}
