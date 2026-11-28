// Ported from crashlite dartsym/dartsym_test.go @7ce0ebf (author: Hugo). MIT, see LICENSE.

package dartsym

import (
	"bytes"
	"compress/gzip"
	"os"
	"runtime"
	"testing"
	"time"
)

func load(t testing.TB, name string) *Symbolizer {
	t.Helper()
	f, err := os.Open("testdata/" + name + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	if _, err := raw.ReadFrom(zr); err != nil {
		t.Fatal(err)
	}
	s, err := New(bytes.NewReader(raw.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Golden outputs were produced by package:native_stack_traces 0.7.1
// (`dart run native_stack_traces:decode translate -d <symbols> -i <stack>`).
func TestTranslateMatchesNativeStackTraces(t *testing.T) {
	cases := []struct{ name, symbols, stack, golden string }{
		{"android real device", "app.android-arm64.symbols", "android_arm64_stack.txt", "native_stack_traces_0.7.1.android.out"},
		{"android 400 synthetic", "app.android-arm64.symbols", "android_synthetic_stack.txt", "native_stack_traces_0.7.1.android.synthetic.out"},
		{"ios macho 400 synthetic", "app.ios-arm64.symbols", "ios_synthetic_stack.txt", "native_stack_traces_0.7.1.ios.synthetic.out"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := load(t, c.symbols)
			in, err := os.ReadFile("testdata/" + c.stack)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile("testdata/" + c.golden)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.TranslateString(string(in))
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("output differs from native_stack_traces\n--- got\n%s\n--- want\n%s", got, want)
			}
		})
	}
}

func TestBuildID(t *testing.T) {
	if got := load(t, "app.android-arm64.symbols").BuildID; got != "ceb3e3aef84e45574e4622561ee7caf8" {
		t.Errorf("ELF build-id = %q", got)
	}
	if got := load(t, "app.ios-arm64.symbols").BuildID; got != "0eb853525a3b88e7ef3fc2cabd0b5fea" {
		t.Errorf("Mach-O UUID = %q", got)
	}
}

func TestLookupUserFrame(t *testing.T) {
	s := load(t, "app.android-arm64.symbols")
	frames, ok := s.Lookup(0xc6f67)
	if !ok || len(frames) == 0 {
		t.Fatal("no frames")
	}
	if f := frames[0]; f.Function != "PaymentProcessor.validateTotal" || f.Line != 16 || f.Column != 7 {
		t.Errorf("got %+v", f)
	}
}

func TestSentryFrameAndDebugID(t *testing.T) {
	s := load(t, "app.android-arm64.symbols")
	// Values from the real Pixel 8 Pro trace: abs PC and isolate_dso_base.
	frames, ok := s.SymbolicateSentryFrame(0x7b5d366f67, 0x7b5d2a0000)
	if !ok || frames[0].Function != "PaymentProcessor.validateTotal" || frames[0].Line != 16 {
		t.Fatalf("got %+v", frames)
	}
	// sentry_dart _convertBuildIdToDebugId(ceb3e3aef84e45574e4622561ee7caf8, little)
	if got := s.DebugID(); got != "aee3b3ce-4ef8-5745-4e46-22561ee7caf8" {
		t.Errorf("ELF debug_id = %s", got)
	}
	if got := load(t, "app.ios-arm64.symbols").DebugID(); got != "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea" {
		t.Errorf("Mach-O debug_id = %s", got)
	}
	if !s.IsDart() || !load(t, "app.ios-arm64.symbols").IsDart() {
		t.Errorf("expected Dart fixtures to report IsDart()=true")
	}
}

// Reports parse time and retained heap per symbols file (informational).
func TestIndexCost(t *testing.T) {
	for _, name := range []string{"app.android-arm64.symbols", "app.ios-arm64.symbols"} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		s := load(t, name)
		elapsed := time.Since(start)
		runtime.GC()
		runtime.ReadMemStats(&after)
		t.Logf("%s: load+index %v, retained heap %.1f MiB, %d top-level funcs",
			name, elapsed.Round(time.Millisecond), float64(after.HeapAlloc-before.HeapAlloc)/(1<<20), len(s.funcs))
		runtime.KeepAlive(s)
	}
}

// Expected values are what sentry-cli 3.8.2 `debug-files check` prints for the
// same files, i.e. the debug_id it sends when uploading them.
func TestDebugIDMatchesSentryCLI(t *testing.T) {
	for name, want := range map[string]string{
		"app.android-arm64.symbols": "aee3b3ce-4ef8-5745-4e46-22561ee7caf8",
		"app.ios-arm64.symbols":     "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea",
	} {
		if got := load(t, name).DebugID(); got != want {
			t.Errorf("%s: DebugID() = %s, want %s", name, got, want)
		}
	}
}
