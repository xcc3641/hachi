// Ported from crashlite internal/native/symbolicate_test.go @7ce0ebf (author: Hugo).

package symbolicate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sync"
	"testing"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/symbolicate"
	"github.com/xcc3641/hachi/internal/symbolicate/symtest"
)

var project = symtest.Project

const (
	androidDebug = symtest.AndroidDebugID
	iosDebug     = symtest.IOSDebugID
)

// rewrite is crashlite's Rewrite(ctx, project, payload) on top of Process:
// the new payload and true when anything changed, else the input unchanged.
func rewrite(t testing.TB, s *symbolicate.Symbolicator, payload []byte) ([]byte, bool) {
	t.Helper()
	ev, err := sentryevent.Parse(payload)
	if err != nil {
		return payload, false
	}
	res, err := s.Process(context.Background(), project, ev)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		return payload, false
	}
	return symtest.Encode(t, ev), true
}

func storeWith(t testing.TB, kind debugfiles.Kind, debugID, gz string) *symtest.MemSource {
	s := &symtest.MemSource{}
	symtest.PutSymbols(t, s, project, debugID, kind, gz)
	return s
}

func eventFromStack(t testing.TB, stack, imageType, debugID, typ, value string, shift uint64) []byte {
	return symtest.Event{Stack: stack, ImageType: imageType, DebugID: debugID, Type: typ, Value: value, Shift: shift}.Payload(t)
}

type outFrame struct {
	Function        string         `json:"function"`
	AbsPath         string         `json:"abs_path"`
	Filename        string         `json:"filename"`
	Platform        string         `json:"platform"`
	Lineno          int            `json:"lineno"`
	Colno           int            `json:"colno"`
	InApp           bool           `json:"in_app"`
	InstructionAddr string         `json:"instruction_addr"`
	Data            map[string]any `json:"data"`
}

func framesOf(t testing.TB, payload []byte) (string, []outFrame) {
	t.Helper()
	var ev struct {
		Exception struct {
			Values []struct {
				Type       string `json:"type"`
				Stacktrace struct {
					Frames []outFrame `json:"frames"`
				} `json:"stacktrace"`
			} `json:"values"`
		} `json:"exception"`
	}
	if err := json.Unmarshal(payload, &ev); err != nil {
		t.Fatal(err)
	}
	v := ev.Exception.Values[0]
	return v.Type, v.Stacktrace.Frames
}

// golden returns `flutter symbolize`-equivalent frames (native_stack_traces
// 0.7.1), innermost first, as "function (file:line:col)".
func golden(t testing.TB, name string) []string {
	raw, err := os.ReadFile(symtest.Testdata(name))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^#\d+\s+(.*)$`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
		out = append(out, m[1])
	}
	return out
}

func render(f outFrame) string {
	s := f.Function + " (" + f.AbsPath
	if f.Lineno > 0 {
		s += fmt.Sprintf(":%d", f.Lineno)
		if f.Colno > 0 {
			s += fmt.Sprintf(":%d", f.Colno)
		}
	}
	return s + ")"
}

func TestRewriteMatchesFlutterSymbolize(t *testing.T) {
	cases := []struct {
		name, stack, golden, imageType, debugID, symbols string
		kind                                             debugfiles.Kind
	}{
		{"android real device", "android_arm64_stack.txt", "native_stack_traces_0.7.1.android.out", "elf", androidDebug, "app.android-arm64.symbols.gz", debugfiles.KindDartELF},
		{"android 400 synthetic", "android_synthetic_stack.txt", "native_stack_traces_0.7.1.android.synthetic.out", "elf", androidDebug, "app.android-arm64.symbols.gz", debugfiles.KindDartELF},
		{"ios 400 synthetic", "ios_synthetic_stack.txt", "native_stack_traces_0.7.1.ios.synthetic.out", "macho", iosDebug, "app.ios-arm64.symbols.gz", debugfiles.KindDSYM},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := symbolicate.New(storeWith(t, c.kind, c.debugID, c.symbols), symbolicate.Options{})
			out, changed := rewrite(t, s, eventFromStack(t, c.stack, c.imageType, c.debugID, "Dz", "Bad state: x", 0))
			if !changed {
				t.Fatal("Rewrite reported no change")
			}
			_, frames := framesOf(t, out)
			want := golden(t, c.golden)
			if len(frames) != len(want) {
				t.Fatalf("got %d frames, want %d", len(frames), len(want))
			}
			for i, f := range frames {
				// Sentry order is oldest first; the golden is innermost first.
				if got, w := render(f), want[len(want)-1-i]; got != w {
					t.Fatalf("frame %d = %q, want %q", i, got, w)
				}
				if f.Platform != "dart" || f.Data["symbolicator_status"] != sentryevent.StatusSymbolicated || f.InstructionAddr == "" {
					t.Fatalf("frame %d metadata = %+v", i, f)
				}
			}
		})
	}
}

func TestRewriteAndroidRealCrashFrames(t *testing.T) {
	s := symbolicate.New(storeWith(t, debugfiles.KindDartELF, androidDebug, "app.android-arm64.symbols.gz"), symbolicate.Options{})
	out, _ := rewrite(t, s, eventFromStack(t, "android_arm64_stack.txt", "elf", androidDebug, "Dz", "Bad state: total too large: 18", 0x1000))
	_, frames := framesOf(t, out)
	top := frames[len(frames)-4:]
	want := []struct {
		fn, file string
		line     int
		inApp    bool
	}{
		{"main.<anonymous closure>", "lib/main.dart", 31, true},
		{"triggerCrash", "lib/main.dart", 24, true},
		{"PaymentProcessor.computeTotal", "lib/main.dart", 10, true},
		{"PaymentProcessor.validateTotal", "lib/main.dart", 16, true},
	}
	for i, w := range want {
		f := top[i]
		if f.Function != w.fn || f.Filename != w.file || f.Lineno != w.line || f.InApp != w.inApp {
			t.Errorf("frame %d = %s %s:%d in_app=%v; want %s %s:%d in_app=%v", i, f.Function, f.Filename, f.Lineno, f.InApp, w.fn, w.file, w.line, w.inApp)
		}
	}
	caller := frames[len(frames)-5]
	if caller.Filename != "dart:async/future.dart" || caller.InApp {
		t.Errorf("SDK frame = %s in_app=%v", caller.Filename, caller.InApp)
	}
}

func TestRewriteWithoutSymbolsMarksFramesMissing(t *testing.T) {
	store := &symtest.MemSource{}
	s := symbolicate.New(store, symbolicate.Options{})
	in := eventFromStack(t, "android_arm64_stack.txt", "elf", androidDebug, "Dz", "boom", 0)
	out, changed := rewrite(t, s, in)
	if !changed {
		t.Fatal("frames were not marked missing")
	}
	_, frames := framesOf(t, out)
	if frames[len(frames)-1].Data["symbolicator_status"] != sentryevent.StatusMissing || frames[len(frames)-1].Data["relative_addr"] != "0xc6f67" {
		t.Fatalf("innermost frame data = %v", frames[len(frames)-1].Data)
	}
	if _, changed := rewrite(t, s, out); changed {
		t.Fatal("second pass without symbols should be a no-op")
	}

	// Symbols uploaded later: the read path symbolicates the marked payload.
	symtest.PutSymbols(t, store, project, androidDebug, debugfiles.KindDartELF, "app.android-arm64.symbols.gz")
	late, changed := rewrite(t, s, out)
	if !changed {
		t.Fatal("late symbols were not applied")
	}
	if _, frames := framesOf(t, late); frames[len(frames)-1].Function != "PaymentProcessor.validateTotal" {
		t.Fatalf("innermost frame = %+v", frames[len(frames)-1])
	}
}

func TestRewriteRestoresObfuscatedType(t *testing.T) {
	store := storeWith(t, debugfiles.KindDartELF, androidDebug, "app.android-arm64.symbols.gz")
	store.PutString(project, androidDebug, debugfiles.KindDartSymbolMap, `["StateError","Dz","PaymentProcessor","aB"]`)
	out, _ := rewrite(t, symbolicate.New(store, symbolicate.Options{}), eventFromStack(t, "android_arm64_stack.txt", "elf", androidDebug, "Dz", "Bad state", 0))
	if typ, _ := framesOf(t, out); typ != "StateError" {
		t.Fatalf("type = %q, want StateError", typ)
	}
}

func TestRewriteLeavesOtherEventsAlone(t *testing.T) {
	s := symbolicate.New(&symtest.MemSource{}, symbolicate.Options{})
	for _, p := range []string{
		`{"exception":{"values":[{"type":"StateError","stacktrace":{"frames":[{"function":"main","abs_path":"package:a/main.dart"}]}}]}}`,
		`{"message":"hello"}`,
		`not json`,
		// native frames but no Dart snapshot image (e.g. a Java/NDK image)
		`{"exception":{"values":[{"stacktrace":{"frames":[{"instruction_addr":"0x10"}]}}]},"debug_meta":{"images":[{"type":"pe","image_addr":"0x0","debug_id":"` + androidDebug + `"}]}}`,
	} {
		out, changed := rewrite(t, s, []byte(p))
		if changed || string(out) != p {
			t.Errorf("Rewrite(%s) changed it to %s", p, out)
		}
	}
}

func TestRewriteCachesSymbolizer(t *testing.T) {
	store := storeWith(t, debugfiles.KindDartELF, androidDebug, "app.android-arm64.symbols.gz")
	s := symbolicate.New(store, symbolicate.Options{})
	in := eventFromStack(t, "android_arm64_stack.txt", "elf", androidDebug, "Dz", "x", 0)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, changed := rewrite(t, s, in); !changed {
				t.Error("not symbolicated")
			}
		}()
	}
	wg.Wait()
	opens := store.Opens()
	for range 5 {
		rewrite(t, s, in)
	}
	// Only the optional obfuscation map lookup may hit the store again.
	if store.Opens() > opens+1 {
		t.Fatalf("store opened %d more times after warm-up", store.Opens()-opens)
	}
	// Concurrent misses share one load (crashlite let racing misses each parse).
	if st := s.Stats(); st.Loads != 1 {
		t.Fatalf("parsed the symbols %d times, want 1", st.Loads)
	}
}

func TestRewriteRecordsDebugFileUse(t *testing.T) {
	store := &symtest.TouchingSource{}
	symtest.PutSymbols(t, &store.MemSource, project, androidDebug, debugfiles.KindDartELF, "app.android-arm64.symbols.gz")
	s := symbolicate.New(store, symbolicate.Options{})
	in := eventFromStack(t, "android_arm64_stack.txt", "elf", androidDebug, "Dz", "x", 0)
	for range 5 {
		rewrite(t, s, in)
	}
	want := project.SentryProject + "/" + androidDebug + "/dart_elf"
	if got := store.Touches(); len(got) != 1 || got[0] != want {
		t.Fatalf("touches = %v, want one %s (load only; cached hits refresh at most daily)", got, want)
	}
}

func TestRewriteRespectsImageSizeBounds(t *testing.T) {
	s := symbolicate.New(&symtest.MemSource{}, symbolicate.Options{})
	// Address 0x397774f97832dc is far past linker64's [0x76ef26e000, +0x1ba000).
	raw := `{
		"platform": "native",
		"exception": {"values": [{"type": "SIGABRT", "stacktrace": {"frames": [
			{"instruction_addr": "0x397774f97832dc"},
			{"package": "/apex/com.android.runtime/lib64/bionic/libc.so", "function": "abort", "image_addr": "0x76cf438000", "instruction_addr": "0x76cf4e91f0"}
		]}}]},
		"debug_meta": {"images": [
			{"type": "elf", "code_file": "/apex/com.android.runtime/bin/linker64", "image_addr": "0x76ef26e000", "image_size": 1810432, "debug_id": "86c549b4-7f41-ad9d-5bc8-fe8abf9d5fa6"},
			{"type": "elf", "code_file": "/apex/com.android.runtime/lib64/bionic/libc.so", "image_addr": "0x76cf438000", "image_size": 1257472, "debug_id": "ff920adf-c7b6-bca3-db5b-0a43f83d333a"}
		]}
	}`
	out, changed := rewrite(t, s, []byte(raw))
	if changed || string(out) != raw {
		t.Fatalf("out-of-range instruction_addr should not match linker64; changed=%v out=%s", changed, out)
	}
}

func TestRewriteRedactedFrameSymbolicatedAndUnmatchedLeftUntouched(t *testing.T) {
	store := storeWith(t, debugfiles.KindDSYM, iosDebug, "app.ios-arm64.symbols.gz")
	s := symbolicate.New(store, symbolicate.Options{})
	// A Cocoa-style event where one frame is <redacted> inside our dSYM and
	// another is <redacted> in an Apple system library without a dSYM.
	dartEv := eventFromStack(t, "ios_synthetic_stack.txt", "macho", iosDebug, "App Hanging", "App hanging", 0)
	var parsed struct {
		DebugMeta struct {
			Images []struct {
				ImageAddr string `json:"image_addr"`
			} `json:"images"`
		} `json:"debug_meta"`
	}
	if err := json.Unmarshal(dartEv, &parsed); err != nil {
		t.Fatal(err)
	}
	imgAddr := parsed.DebugMeta.Images[0].ImageAddr
	_, dartFrames := framesOf(t, dartEv)
	probeAddr := dartFrames[len(dartFrames)-1].InstructionAddr

	raw := fmt.Sprintf(`{
		"platform": "cocoa",
		"exception": {"values": [{"type": "App Hanging", "value": "App hanging", "stacktrace": {"frames": [
			{"in_app": false, "package": "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", "function": "<redacted>", "image_addr": "0x184d45000", "instruction_addr": "0x184d5786c"},
			{"in_app": true, "package": "/private/var/containers/Runner.app/Frameworks/App.framework/App", "function": "<redacted>", "image_addr": %q, "instruction_addr": %q}
		]}}]},
		"debug_meta": {"images": [
			{"type": "macho", "code_file": "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", "image_addr": "0x184d45000", "image_size": 5758976, "debug_id": "14DD9D56-7F37-3E2C-B716-D3B91CC0938B"},
			{"type": "macho", "code_file": "/private/var/containers/Runner.app/Frameworks/App.framework/App", "image_addr": %q, "image_size": 16777216, "debug_id": %q},
			{"type": "macho", "code_file": "/private/var/containers/Runner.app/Frameworks/Flutter.framework/Flutter", "image_addr": "0x105710000", "image_size": 8732672, "debug_id": "4C4C445B-5555-3144-A197-ADB2A127B333"}
		]}
	}`, imgAddr, probeAddr, imgAddr, iosDebug)

	out, changed := rewrite(t, s, []byte(raw))
	if !changed {
		t.Fatal("expected <redacted> frame in uploaded dSYM to be symbolicated")
	}
	_, frames := framesOf(t, out)
	if len(frames) < 2 {
		t.Fatalf("got %d frames, want >= 2", len(frames))
	}
	// System frame stays untouched without symbolicator_status=missing.
	if frames[0].Function != "<redacted>" || frames[0].Data != nil {
		t.Fatalf("system frame unexpectedly modified: %+v", frames[0])
	}
	// App frame is symbolicated.
	last := frames[len(frames)-1]
	if last.Function == "" || last.Function == "<redacted>" || last.Data["symbolicator_status"] != sentryevent.StatusSymbolicated {
		t.Fatalf("app frame not symbolicated: %+v", last)
	}
}

func TestRestoreTypeDoesNotParseUnreferencedDWARF(t *testing.T) {
	// An unparseable dsym for Flutter.framework that no frame references;
	// restoreType must only check KindDartSymbolMap and never open the dsym.
	store := &symtest.MemSource{}
	const flutterID = "4c4c445b-5555-3144-a197-adb2a127b333"
	store.PutString(project, flutterID, debugfiles.KindDSYM, "not-a-dwarf")
	s := symbolicate.New(store, symbolicate.Options{})
	raw := `{
		"platform": "cocoa",
		"exception": {"values": [{"type": "App Hanging", "stacktrace": {"frames": [
			{"package": "libc", "function": "abort", "instruction_addr": "0x2000"}
		]}}]},
		"debug_meta": {"images": [
			{"type": "macho", "image_addr": "0x105710000", "image_size": 8732672, "debug_id": "` + flutterID + `"}
		]}
	}`
	opensBefore := store.Opens()
	rewrite(t, s, []byte(raw))
	// Only 1 open (KindDartSymbolMap); the .dsym itself must never be opened.
	if store.Opens() != opensBefore+1 {
		t.Fatalf("store.Opens = %d, want %d (only dart_symbol_map probe)", store.Opens(), opensBefore+1)
	}
}
