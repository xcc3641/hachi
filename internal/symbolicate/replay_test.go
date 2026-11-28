package symbolicate_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/third_party/dartsym"
)

// TestReplayCrashliteEvents replays events that crashlite stored (already
// symbolicated) through Process and compares the frames.
//
// HACHI_SYMBOLICATE_REPLAY names a directory holding events.jsonl (one
// {"project": "<sentry project uuid>", "event_id": …, "payload": {…}} per
// line, from crashlite's events table) and crashlite's debugfiles/ layout.
// The data is real user data and never goes into the repository.
//
// crashlite keeps instruction_addr on every rewritten frame, so the input is
// rebuilt by undoing the rewrite: each group of frames expanded from one
// address (an outer frame plus the inlined ones after it) collapses back to
// the frame sentry_dart / sentry-cocoa sent, missing markers are removed, and
// an exception type restored from an obfuscation map is obfuscated again.
func TestReplayCrashliteEvents(t *testing.T) {
	dir := os.Getenv("HACHI_SYMBOLICATE_REPLAY")
	if dir == "" {
		t.Skip("HACHI_SYMBOLICATE_REPLAY not set")
	}
	f, err := os.Open(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	src := debugfiles.New(dir, nil) // directory Source, no database
	s := symbolicate.New(src, symbolicate.Options{})
	defer s.Close()
	heapBefore := heapMiB()

	type stat struct{ events, same, frames, sameFrames int }
	byKind := map[string]*stat{}
	var diffs []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4<<20), 64<<20)
	for sc.Scan() {
		var rec struct {
			Project string          `json:"project"`
			EventID string          `json:"event_id"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		proj := debugfiles.Project{ID: 1, SentryProject: rec.Project}
		stored := decodeAny(t, rec.Payload)
		input := unsymbolicate(t, src, proj, decodeAny(t, rec.Payload))
		inBytes, _ := json.Marshal(input)
		ev, err := sentryevent.Parse(inBytes)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Process(t.Context(), proj, ev); err != nil {
			t.Fatal(err)
		}
		out := decodeAny(t, mustEncode(t, ev))

		kind := classify(stored)
		st := byKind[kind]
		if st == nil {
			st = &stat{}
			byKind[kind] = st
		}
		st.events++
		want, got := stackFrames(stored), stackFrames(out)
		eventSame := reflect.DeepEqual(excTypes(stored), excTypes(out))
		if !eventSame {
			diffs = append(diffs, fmt.Sprintf("%s %s: exception types %v, crashlite %v", kind, rec.EventID, excTypes(out), excTypes(stored)))
		}
		for k, wf := range want {
			gf := got[k]
			st.frames += len(wf)
			for i := range wf {
				if i < len(gf) && reflect.DeepEqual(wf[i], gf[i]) {
					st.sameFrames++
				}
			}
			if !reflect.DeepEqual(wf, gf) {
				eventSame = false
				diffs = append(diffs, fmt.Sprintf("%s %s %s: %s", kind, rec.EventID, k, firstDiff(wf, gf)))
			}
		}
		if len(got) != len(want) {
			eventSame = false
			diffs = append(diffs, fmt.Sprintf("%s %s: %d stack traces, crashlite %d", kind, rec.EventID, len(got), len(want)))
		}
		if eventSame {
			st.same++
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	total := stat{}
	for k, st := range byKind {
		kinds = append(kinds, k)
		total.events += st.events
		total.same += st.same
		total.frames += st.frames
		total.sameFrames += st.sameFrames
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		st := byKind[k]
		t.Logf("%-28s events %3d/%3d identical, frames %5d/%5d", k, st.same, st.events, st.sameFrames, st.frames)
	}
	t.Logf("%-28s events %3d/%3d identical (%.1f%%), frames %5d/%5d (%.2f%%)", "TOTAL", total.same, total.events,
		100*float64(total.same)/float64(max(total.events, 1)), total.sameFrames, total.frames, 100*float64(total.sameFrames)/float64(max(total.frames, 1)))
	for _, d := range diffs {
		t.Log("DIFF " + d)
	}
	t.Logf("cache: %+v; heap %.1f -> %.1f MiB with the cache warm (2 DWARF files of the last events)", s.Stats(), heapBefore, heapMiB())
	s.Close()
	logFileCosts(t, dir)
	if strict := os.Getenv("HACHI_SYMBOLICATE_REPLAY_STRICT"); strict == "1" && total.same != total.events {
		t.Fatalf("%d events differ", total.events-total.same)
	}
}

// logFileCosts reports the heap each real debug file costs once parsed.
func logFileCosts(t *testing.T, dir string) {
	files, _ := filepath.Glob(filepath.Join(dir, "debugfiles", "*", "*"))
	for _, path := range files {
		kind := strings.TrimPrefix(filepath.Ext(path), ".")
		before := heapMiB()
		var keep any
		switch debugfiles.Kind(kind) {
		case debugfiles.KindDartELF, debugfiles.KindDSYM:
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			sym, err := dartsym.New(f)
			f.Close()
			if err != nil {
				t.Logf("%s: %v", filepath.Base(path), err)
				continue
			}
			keep = sym
		case debugfiles.KindDartSymbolMap:
			b, _ := os.ReadFile(path)
			var flat []string
			_ = json.Unmarshal(b, &flat)
			m := make(map[string]string, len(flat)/2)
			for i := 0; i+1 < len(flat); i += 2 {
				m[flat[i+1]] = flat[i]
			}
			keep = m
		default:
			continue
		}
		info, _ := os.Stat(path)
		t.Logf("MEM %-58s file %6.2f MiB  retained heap %6.2f MiB", filepath.Base(path), float64(info.Size())/(1<<20), heapMiB()-before)
		runtime.KeepAlive(keep)
	}
}

func heapMiB() float64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / (1 << 20)
}

func decodeAny(t testing.TB, b []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mustEncode(t testing.TB, ev *sentryevent.Event) []byte {
	b, err := ev.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func listOf(v any) []any {
	if m, ok := v.(map[string]any); ok {
		v = m["values"]
	}
	l, _ := v.([]any)
	return l
}

func framesPtr(container map[string]any) ([]any, bool) {
	st, _ := container["stacktrace"].(map[string]any)
	if st == nil {
		return nil, false
	}
	fr, ok := st["frames"].([]any)
	return fr, ok
}

// stackFrames returns every frame list keyed by where it sits.
func stackFrames(ev map[string]any) map[string][]any {
	out := map[string][]any{}
	for i, v := range listOf(ev["exception"]) {
		if m, _ := v.(map[string]any); m != nil {
			if fr, ok := framesPtr(m); ok {
				out[fmt.Sprintf("exception[%d]", i)] = fr
			}
		}
	}
	for i, v := range listOf(ev["threads"]) {
		if m, _ := v.(map[string]any); m != nil {
			if fr, ok := framesPtr(m); ok {
				out[fmt.Sprintf("threads[%d]", i)] = fr
			}
		}
	}
	return out
}

func excTypes(ev map[string]any) []string {
	var out []string
	for _, v := range listOf(ev["exception"]) {
		m, _ := v.(map[string]any)
		ty, _ := m["type"].(string)
		mod, _ := m["module"].(string)
		out = append(out, mod+"|"+ty)
	}
	return out
}

func classify(ev map[string]any) string {
	sdk, _ := ev["sdk"].(map[string]any)
	name, _ := sdk["name"].(string)
	b, _ := json.Marshal(ev)
	state := "plain"
	switch {
	case bytes.Contains(b, []byte(`"symbolicator_status":"symbolicated"`)):
		state = "symbolicated"
	case bytes.Contains(b, []byte(`"symbolicator_status":"missing"`)):
		state = "missing"
	}
	return name + "/" + state
}

func fdata(f map[string]any) map[string]any {
	d, _ := f["data"].(map[string]any)
	return d
}

// unsymbolicate rebuilds what the SDK sent from crashlite's stored payload.
func unsymbolicate(t testing.TB, src *debugfiles.Store, p debugfiles.Project, ev map[string]any) map[string]any {
	for _, key := range []string{"exception", "threads"} {
		for _, v := range listOf(ev[key]) {
			m, _ := v.(map[string]any)
			if m == nil {
				continue
			}
			st, _ := m["stacktrace"].(map[string]any)
			fr, ok := framesPtr(m)
			if !ok {
				continue
			}
			var in []any
			for i := 0; i < len(fr); i++ {
				f, _ := fr[i].(map[string]any)
				d := fdata(f)
				status, _ := d["symbolicator_status"].(string)
				switch status {
				case sentryevent.StatusMissing:
					delete(d, "symbolicator_status")
					delete(d, "relative_addr")
					delete(d, "debug_id")
					if len(d) == 0 {
						delete(f, "data")
					}
					in = append(in, f)
				case sentryevent.StatusSymbolicated:
					addr := f["instruction_addr"]
					// Skip the inlined frames expanded from the same address.
					for i+1 < len(fr) {
						n, _ := fr[i+1].(map[string]any)
						if inl, _ := fdata(n)["inlined"].(bool); inl && reflect.DeepEqual(n["instruction_addr"], addr) {
							i++
							continue
						}
						break
					}
					if f["platform"] == "dart" {
						in = append(in, map[string]any{"platform": "native", "instruction_addr": addr})
						continue
					}
					orig := map[string]any{"function": "<redacted>"}
					for _, k := range []string{"package", "image_addr", "instruction_addr", "symbol_addr", "platform", "in_app"} {
						if v, ok := f[k]; ok {
							orig[k] = v
						}
					}
					in = append(in, orig)
				default:
					in = append(in, f)
				}
			}
			st["frames"] = in
		}
	}
	obfuscateTypes(t, src, p, ev)
	return ev
}

// obfuscateTypes undoes restoreType with the uploaded obfuscation maps.
func obfuscateTypes(t testing.TB, src *debugfiles.Store, p debugfiles.Project, ev map[string]any) {
	meta, _ := ev["debug_meta"].(map[string]any)
	reverse := map[string]string{}
	for _, im := range listOf(meta["images"]) {
		m, _ := im.(map[string]any)
		id, _ := m["debug_id"].(string)
		if ty, _ := m["type"].(string); ty != "elf" && ty != "macho" {
			continue
		}
		f, err := src.Open(t.Context(), p, id, debugfiles.KindDartSymbolMap)
		if err != nil {
			continue
		}
		var flat []string
		err = json.NewDecoder(maybeGunzip(f)).Decode(&flat)
		f.Close()
		if err != nil {
			continue
		}
		for i := 0; i+1 < len(flat); i += 2 {
			if _, ok := reverse[flat[i]]; !ok {
				reverse[flat[i]] = flat[i+1]
			}
		}
	}
	for _, v := range listOf(ev["exception"]) {
		m, _ := v.(map[string]any)
		ty, _ := m["type"].(string)
		if _, has := framesPtr(m); !has {
			continue
		}
		if obf, ok := reverse[ty]; ok && !strings.Contains(ty, " ") {
			m["type"] = obf
		}
	}
}

func maybeGunzip(r io.Reader) io.Reader {
	br := bufio.NewReader(r)
	if head, _ := br.Peek(2); len(head) == 2 && head[0] == 0x1f && head[1] == 0x8b {
		if zr, err := gzip.NewReader(br); err == nil {
			return zr
		}
	}
	return br
}

func firstDiff(want, got []any) string {
	n := max(len(want), len(got))
	for i := 0; i < n; i++ {
		var w, g any
		if i < len(want) {
			w = want[i]
		}
		if i < len(got) {
			g = got[i]
		}
		if !reflect.DeepEqual(w, g) {
			wb, _ := json.Marshal(w)
			gb, _ := json.Marshal(g)
			return fmt.Sprintf("%d frames vs crashlite %d; frame %d:\n    hachi     %s\n    crashlite %s", len(got), len(want), i, gb, wb)
		}
	}
	return "equal"
}
