package grouping

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func dart(fn, file string, inApp bool) Frame {
	return Frame{Function: fn, Filename: file, InApp: inApp, Platform: "dart"}
}

func exc(typ, value string, frames ...Frame) Input {
	return Input{Platform: "other", Exceptions: []Exception{{Type: typ, Value: value, Frames: frames}}}
}

func fp(in Input) string { return Compute(in).Fingerprint }

func TestVariants(t *testing.T) {
	appFrame := dart("Player.play", "package:app/player.dart", true)
	tests := []struct {
		name string
		in   Input
		want Variant
		comp []string
	}{
		{"in-app stack", exc("StateError", "x", dart("main", "package:app/main.dart", true), dart("Ext.call", "package:ext/a.dart", false), appFrame),
			VariantStacktrace, []string{"type:StateError", "frame:package:app/main.dart|main", "frame:package:app/player.dart|Player.play"}},
		{"system stack adds value", exc("StateError", "x", dart("Ext.call", "package:ext/a.dart", false)),
			VariantStacktrace, []string{"type:StateError", "frame:package:ext/a.dart|Ext.call", "value:x"}},
		{"no frames", exc("WatchdogTermination", "killed"), VariantException, []string{"type:WatchdogTermination", "value:killed"}},
		{"frames without identity", exc("SIGSEGV", "Segfault", Frame{InstructionAddr: "0x0"}), VariantException, []string{"type:SIGSEGV", "value:Segfault"}},
		{"message template", Input{Message: Message{Template: "user %s failed", Formatted: "user 7 failed"}}, VariantMessage, []string{"message:user %s failed"}},
		{"message formatted", Input{Message: Message{Formatted: "export_stall ffmpeg"}}, VariantMessage, []string{"message:export_stall ffmpeg"}},
		{"crashed thread", Input{Threads: []Thread{{ID: "1"}, {ID: "2", Crashed: true, Frames: []Frame{appFrame}}}},
			VariantStacktrace, []string{"thread", "frame:package:app/player.dart|Player.play"}},
		{"fallback", Input{Level: "error", Transaction: "/checkout"}, VariantFallback, []string{"fallback", "transaction:/checkout", "level:error"}},
		{"custom", Input{Fingerprint: []string{"recording_save_failed", "empty_file"}, Message: Message{Formatted: "m"}},
			VariantCustom, []string{"custom", "value:recording_save_failed", "value:empty_file"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := Compute(tc.in)
			if r.Variant != tc.want || !slices.Equal(r.Components, tc.comp) {
				t.Fatalf("got %s %q; want %s %q", r.Variant, r.Components, tc.want, tc.comp)
			}
			if len(r.Fingerprint) != 64 {
				t.Fatalf("fingerprint %q is not 64 hex", r.Fingerprint)
			}
		})
	}
}

func TestMessageEventIgnoresAttachedStack(t *testing.T) {
	a := Input{Message: Message{Formatted: "wiring check"}, Threads: []Thread{{Current: true, Frames: []Frame{dart("a", "package:app/a.dart", true)}}}}
	b := Input{Message: Message{Formatted: "wiring check"}, Threads: []Thread{{Current: true, Frames: []Frame{dart("b", "package:app/b.dart", true)}}}}
	if fp(a) != fp(b) {
		t.Fatal("capture-site stack split a message")
	}
}

func TestMessageNotParameterizedWhenNoTemplate(t *testing.T) {
	// Black-box: crashlite keeps ids and UUIDs in messages apart.
	a := Input{Message: Message{Formatted: "MetricKit crash app<5546607B-CE2B>"}}
	b := Input{Message: Message{Formatted: "MetricKit crash app<E92230B2-DB33>"}}
	if fp(a) == fp(b) {
		t.Fatal("rendered messages with different ids merged")
	}
}

func TestNormalizeFunction(t *testing.T) {
	tests := []struct{ in, want string }{
		{"Foo.bar", "Foo.bar"},
		{"main.<anonymous closure>", "main.<anonymous closure>"},
		{"_FooState.build.<anonymous closure>", "_FooState.build.<anonymous closure>"},
		{"abort + 12", "abort"},
		{"foo + 0x1c", "foo"},
		{"specialized Array.append(_:)", "Array.append()"},
		{"closure #2 in Player.play()", "closure in Player.play()"},
		{"implicit closure #1 in Foo.bar()", "closure in Foo.bar()"},
		{"lambda$onCreate$0", "lambda$onCreate$"},
		{"lambda$onCreate$12", "lambda$onCreate$"},
		{"std::vector<int, std::allocator<int>>::push_back(int const&)", "std::vector::push_back()"},
		{"Map<String, int>.from", "Map.from"},
		{"-[PermissionHandlerPlugin handleMethodCall:result:]", "-[PermissionHandlerPlugin handleMethodCall:result:]"},
		{"<redacted>", ""},
		{"  ", ""},
		{"Object.<anonymous>", "Object.<anonymous>"},
	}
	for _, tc := range tests {
		if got := NormalizeFunction(tc.in); got != tc.want {
			t.Errorf("NormalizeFunction(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeModule(t *testing.T) {
	tests := []struct{ in, want string }{
		{"com.example.Checkout$1", "com.example.Checkout$"},
		{"com.example.Checkout$submit$1$2", "com.example.Checkout$submit$"},
		{"com.example.Checkout$$Lambda$42/0x0000000801234", "com.example.Checkout$$Lambda"},
		{"com.example.Checkout$$ExternalSyntheticLambda3", "com.example.Checkout$$ExternalSyntheticLambda"},
		{"com.example.Box<T>", "com.example.Box"},
	}
	for _, tc := range tests {
		if got := NormalizeModule(tc.in); got != tc.want {
			t.Errorf("NormalizeModule(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeFilename(t *testing.T) {
	tests := []struct{ in, want string }{
		{"package:app/src/a.dart", "package:app/src/a.dart"},
		{"dart:async/zone.dart", "dart:async/zone.dart"},
		{"/Users/someone/proj/lib/a.dart", "a.dart"},
		{`C:\src\a.cpp`, "a.cpp"},
		{"https://cdn.example.com/main.3f2a1b9c.js?v=1", "main.js"},
		{"app-0123abcd4.chunk.js", "app.chunk.js"},
		{"<asynchronous suspension>", ""},
	}
	for _, tc := range tests {
		if got := NormalizeFilename(tc.in); got != tc.want {
			t.Errorf("NormalizeFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Stability: what must not change the fingerprint.
func TestStableAgainst(t *testing.T) {
	base := []Frame{
		dart("main", "package:app/main.dart", true),
		dart("_rootRun", "dart:async/zone.dart", false),
		dart("Player.load.<anonymous closure>", "package:app/player.dart", true),
		dart("Player.play", "package:app/player.dart", true),
	}
	ref := fp(exc("StateError", "Bad state: id 1", base...))
	mutate := map[string]func([]Frame) []Frame{
		"line numbers": func(fs []Frame) []Frame {
			for i := range fs {
				fs[i].Lineno = 100 + i
			}
			return fs
		},
		"abs paths": func(fs []Frame) []Frame {
			for i := range fs {
				fs[i].AbsPath = "/Users/other/.pub-cache/x" + fmt.Sprint(i)
			}
			return fs
		},
		"addresses": func(fs []Frame) []Frame {
			for i := range fs {
				fs[i].InstructionAddr = fmt.Sprintf("0x%x", 0x7000+i)
				fs[i].ImageAddr = "0x1000"
			}
			return fs
		},
		"system frames in between": func(fs []Frame) []Frame {
			return slices.Insert(fs, 1, dart("SchedulerBinding.handleDrawFrame", "package:flutter/src/scheduler/binding.dart", false))
		},
		"recursion": func(fs []Frame) []Frame {
			return slices.Insert(fs, 3, fs[3], fs[3])
		},
		"async gap markers": func(fs []Frame) []Frame {
			return slices.Insert(fs, 2, Frame{AbsPath: "<asynchronous suspension>"})
		},
	}
	for name, m := range mutate {
		t.Run(name, func(t *testing.T) {
			fs := m(slices.Clone(base))
			if got := fp(exc("StateError", "Bad state: id 1", fs...)); got != ref {
				t.Fatal("fingerprint changed")
			}
		})
	}
	t.Run("value with in-app stack", func(t *testing.T) {
		if fp(exc("StateError", "Bad state: id 2", base...)) != ref {
			t.Fatal("value split an in-app stack")
		}
	})
	t.Run("mechanism and handled", func(t *testing.T) {
		in := exc("StateError", "Bad state: id 1", base...)
		in.Exceptions[0].Mechanism = "FlutterError"
		h := true
		in.Exceptions[0].Handled = &h
		if fp(in) != ref {
			t.Fatal("mechanism changed the fingerprint")
		}
	})
	t.Run("java lambda and anonymous class numbers", func(t *testing.T) {
		j := func(cls, fn string) Input {
			return Input{Exceptions: []Exception{{Type: "IllegalStateException", Frames: []Frame{{Module: cls, Function: fn, InApp: true}}}}}
		}
		if fp(j("com.a.Checkout$1", "lambda$submit$0")) != fp(j("com.a.Checkout$3", "lambda$submit$4")) {
			t.Fatal("synthetic numbers split")
		}
	})
}

// What must change the fingerprint.
func TestChangesWith(t *testing.T) {
	a := dart("Player.play", "package:app/player.dart", true)
	b := dart("Player.stop", "package:app/player.dart", true)
	ref := fp(exc("StateError", "x", a))
	cases := map[string]Input{
		"other in-app function":     exc("StateError", "x", b),
		"other exception type":      exc("TypeError", "x", a),
		"other file":                exc("StateError", "x", dart("Player.play", "package:app/other.dart", true)),
		"extra in-app frame":        exc("StateError", "x", b, a),
		"no in-app: other value":    exc("StateError", "y", dart("Player.play", "package:app/player.dart", false)),
		"custom fingerprint":        {Fingerprint: []string{"x"}, Exceptions: []Exception{{Type: "StateError", Value: "x", Frames: []Frame{a}}}},
		"default plus custom value": {Fingerprint: []string{"{{ default }}", "tenant-a"}, Exceptions: []Exception{{Type: "StateError", Value: "x", Frames: []Frame{a}}}},
	}
	for name, in := range cases {
		if fp(in) == ref {
			t.Errorf("%s: fingerprint unchanged", name)
		}
	}
	if fp(exc("StateError", "y", dart("Ext.f", "package:ext/a.dart", false))) == fp(exc("StateError", "z", dart("Ext.f", "package:ext/a.dart", false))) {
		t.Error("system-only stack merged different values")
	}
}

func TestCustomFingerprint(t *testing.T) {
	frame := Frame{Function: "Checkout.submit", Module: "com.a.Checkout", Package: "/data/app/x/base.apk", Filename: "Checkout.kt", AbsPath: "/src/Checkout.kt", InApp: true}
	in := Input{
		Platform: "java", Level: "warning", Transaction: "/pay", Logger: "net",
		Tags:       map[string]string{"stage": "upload"},
		Exceptions: []Exception{{Type: "IOException", Value: "reset", Frames: []Frame{frame}}},
		Message:    Message{Formatted: "upload failed"},
	}
	def := Compute(in).Components
	tests := []struct {
		fp   []string
		want []string
	}{
		{[]string{"{{ default }}"}, append([]string{"custom"}, def...)},
		{[]string{"{{default}}", "x"}, append(append([]string{"custom"}, def...), "value:x")},
		{[]string{"{{ type }}", "{{ error.type }}", "{{ value }}", "{{ error.value }}"}, []string{"custom", "value:IOException", "value:IOException", "value:reset", "value:reset"}},
		{[]string{"{{ function }}", "{{ stack.function }}", "{{ module }}", "{{ package }}"}, []string{"custom", "value:Checkout.submit", "value:Checkout.submit", "value:com.a.Checkout", "value:base.apk"}},
		{[]string{"{{ stack.abs_path }}", "{{ path }}", "{{ stack.filename }}"}, []string{"custom", "value:/src/Checkout.kt", "value:/src/Checkout.kt", "value:Checkout.kt"}},
		{[]string{"{{ transaction }}", "{{ level }}", "{{ logger }}", "{{ message }}", "{{ tags.stage }}"}, []string{"custom", "value:/pay", "value:warning", "value:net", "value:upload failed", "value:upload"}},
		{[]string{"{{ unknown.thing }}", "literal"}, []string{"custom", "value:{{ unknown.thing }}", "value:literal"}},
	}
	for _, tc := range tests {
		in.Fingerprint = tc.fp
		r := Compute(in)
		if r.Variant != VariantCustom || !slices.Equal(r.Components, tc.want) {
			t.Errorf("fingerprint %q: got %q, want %q", tc.fp, r.Components, tc.want)
		}
	}
	// Empty array / blanks: default grouping.
	for _, empty := range [][]string{{}, {""}, {"  "}} {
		in.Fingerprint = empty
		if r := Compute(in); r.Variant == VariantCustom {
			t.Errorf("fingerprint %q treated as custom", empty)
		}
	}
	// Same custom values group whatever the event says.
	a := Input{Fingerprint: []string{"recording_save_failed", "empty_file"}, Message: Message{Formatted: "a"}}
	b := Input{Fingerprint: []string{"recording_save_failed", "empty_file"}, Exceptions: []Exception{{Type: "X"}}}
	if fp(a) != fp(b) {
		t.Error("same custom fingerprint split")
	}
	if fp(Input{Fingerprint: []string{"ab", "c"}}) == fp(Input{Fingerprint: []string{"a", "bc"}}) {
		t.Error("component boundaries are ambiguous")
	}
}

func missingFrame(debugID, rel string) Frame {
	return Frame{Symbol: SymbolMissing, DebugID: debugID, RelativeAddr: rel, Platform: "dart"}
}

// crashlite TestNativeKeyWithoutSymbolsIsStablePerBuild /
// TestGrouper_groupsObfuscatedEventsBeforeSymbolsArrive as behavior.
func TestMissingSymbolsStablePerBuild(t *testing.T) {
	const build1, build2 = "aaaaaaaa-0000-0000-0000-000000000001", "aaaaaaaa-0000-0000-0000-000000000002"
	ev := func(id, value, abs string) Input {
		f1, f2 := missingFrame(id, "0x1a2b0"), missingFrame(id, "0x00001c3f4")
		f1.InstructionAddr, f2.InstructionAddr = abs, abs // ASLR: absolute addresses move
		return Input{Exceptions: []Exception{{Type: "Dz", Value: value, Frames: []Frame{f1, f2}, TypeObfuscated: true}}}
	}
	a := Compute(ev(build1, "Bad state: total too large: 18", "0x7000"))
	b := Compute(ev(build1, "Bad state: total too large: 942", "0x9000"))
	if a.Fingerprint != b.Fingerprint {
		t.Fatalf("one build split on message / load address: %q vs %q", a.Components, b.Components)
	}
	if !a.Unsymbolicated {
		t.Fatal("Unsymbolicated not reported")
	}
	if !slices.Contains(a.Components, "addr:"+build1+"+0x1c3f4") {
		t.Fatalf("components %q", a.Components)
	}
	if fp(ev(build2, "Bad state: total too large: 18", "0x7000")) == a.Fingerprint {
		t.Fatal("different builds share an address fingerprint")
	}
	// Without relative_addr the offset comes from instruction − image address,
	// and the image name stands in for a missing debug id.
	c := Input{Exceptions: []Exception{{Type: "SIGSEGV", Frames: []Frame{{Symbol: SymbolMissing, Package: "/data/app/lib/arm64/libapp.so", InstructionAddr: "0x7100001234", ImageAddr: "0x7100000000"}}}}}
	if got := Compute(c).Components; !slices.Contains(got, "addr:libapp.so+0x1234") {
		t.Fatalf("components %q", got)
	}
}

// crashlite TestNativeKeyGroupsSymbolicatedDartFrames as behavior: after
// symbolication the in-app Dart functions decide, not the obfuscated type
// or the message.
func TestSymbolicatedObfuscatedDartGroupsAcrossTypeNames(t *testing.T) {
	frames := func() []Frame {
		return []Frame{
			{Function: "main.<anonymous closure>", Filename: "package:app/main.dart", InApp: true, Symbol: SymbolOK, RelativeAddr: "0x10", Platform: "dart"},
			{Function: "triggerCrash", Filename: "package:app/main.dart", InApp: true, Symbol: SymbolOK, RelativeAddr: "0x20", Platform: "dart"},
			{Function: "PaymentProcessor.validateTotal", Filename: "package:app/pay.dart", InApp: true, Symbol: SymbolOK, RelativeAddr: "0x30", Platform: "dart"},
		}
	}
	mk := func(typ, value string) Input {
		fs := frames()
		return Input{Exceptions: []Exception{{Type: typ, Value: value, Frames: fs, TypeObfuscated: looksObfuscatedDartType(typ, fs)}}}
	}
	a, b, c := fp(mk("Dz", "total too large: 18")), fp(mk("Dz", "total too large: 942")), fp(mk("qL", "total too large: 3"))
	if a != b || b != c {
		t.Fatal("same bug split")
	}
	other := mk("Dz", "total too large: 18")
	other.Exceptions[0].Frames[2].Function = "PaymentProcessor.computeTotal"
	if fp(other) == a {
		t.Fatal("different stack merged")
	}
	if looksObfuscatedDartType("StateError", frames()) || looksObfuscatedDartType("Dz", []Frame{{Function: "x"}}) {
		t.Fatal("obfuscation heuristic too broad")
	}
}

// Symbols arriving later change the fingerprint (reprocess must add the
// new one to the same issue).
func TestReprocessChangesFingerprint(t *testing.T) {
	before := Input{Exceptions: []Exception{{Type: "StateError", Frames: []Frame{missingFrame("d1", "0x10")}}}}
	after := Input{Exceptions: []Exception{{Type: "StateError", Frames: []Frame{{Function: "Foo.bar", Filename: "package:app/foo.dart", InApp: true, Symbol: SymbolOK, DebugID: "d1", RelativeAddr: "0x10"}}}}}
	rb, ra := Compute(before), Compute(after)
	if rb.Fingerprint == ra.Fingerprint || !rb.Unsymbolicated || ra.Unsymbolicated {
		t.Fatalf("before %v %q, after %v %q", rb.Unsymbolicated, rb.Components, ra.Unsymbolicated, ra.Components)
	}
}

func TestExceptionChain(t *testing.T) {
	app := dart("Store.save", "package:app/store.dart", true)
	chain := Input{Exceptions: []Exception{
		{Type: "FileSystemException", Value: "Cannot write, path = '/x/1'", Frames: []Frame{app}},
		{Type: "OSError", Value: "OS Error: No space left on device, errno = 28"},
	}}
	r := Compute(chain)
	want := []string{"type:FileSystemException", "frame:package:app/store.dart|Store.save", "type:OSError", "value:OS Error: No space left on device, errno = 28"}
	if !slices.Equal(r.Components, want) {
		t.Fatalf("components %q", r.Components)
	}
	if r.Title != "OSError: OS Error: No space left on device, errno = 28" {
		t.Fatalf("title %q", r.Title)
	}
	// The cause's path varies, the grouping does not.
	chain.Exceptions[0].Value = "Cannot write, path = '/x/2'"
	if fp(chain) != r.Fingerprint {
		t.Fatal("cause value split a chain with frames")
	}
	// Dropping the cause is another issue.
	if fp(Input{Exceptions: chain.Exceptions[:1]}) == r.Fingerprint {
		t.Fatal("chain and single exception merged")
	}
	// Order matters (which one was thrown last).
	if fp(Input{Exceptions: []Exception{chain.Exceptions[1], chain.Exceptions[0]}}) == r.Fingerprint {
		t.Fatal("chain order ignored")
	}
}

func TestTitleAndCulprit(t *testing.T) {
	long := strings.Repeat("é", 250)
	tests := []struct {
		name           string
		in             Input
		title, culprit string
	}{
		{"exception", exc("StateError", "Bad state", dart("Ext.a", "package:ext/a.dart", false), dart("Player.play", "package:app/player.dart", true), dart("Ext.b", "package:ext/b.dart", false)),
			"StateError: Bad state", "package:app/player.dart in Player.play"},
		{"no in-app frame", exc("StateError", "Bad state", dart("Ext.a", "package:ext/a.dart", false), dart("Ext.b", "package:ext/b.dart", false)),
			"StateError: Bad state", "package:ext/b.dart in Ext.b"},
		{"java module", Input{Exceptions: []Exception{{Type: "IOException", Frames: []Frame{{Module: "com.a.Net", Function: "send", InApp: true}}}}},
			"IOException", "com.a.Net in send"},
		{"value only", exc("", "boom"), "boom", ""},
		{"message", Input{Message: Message{Template: "u %s", Formatted: "u 1"}}, "u 1", ""},
		{"transaction", Input{Transaction: "/pay"}, "/pay", "/pay"},
		{"nothing", Input{}, "<unlabeled event>", ""},
		{"truncated", exc("T", long), "T: " + strings.Repeat("é", 196) + "…", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := Compute(tc.in)
			if r.Title != tc.title || r.Culprit != tc.culprit {
				t.Fatalf("title %q culprit %q", r.Title, r.Culprit)
			}
		})
	}
	r := Compute(exc("StateError", "v", dart("Player.play", "package:app/player.dart", true)))
	if r.Metadata != (Metadata{Type: "StateError", Value: "v", Filename: "package:app/player.dart", Function: "Player.play"}) {
		t.Fatalf("metadata %+v", r.Metadata)
	}
}

func TestDeterministic(t *testing.T) {
	in := Input{
		Tags:        map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"},
		Fingerprint: []string{"{{ default }}", "{{ tags.c }}"},
		Exceptions:  []Exception{{Type: "E", Value: "v", Frames: []Frame{dart("f", "package:app/a.dart", true), missingFrame("d", "0x1")}}},
	}
	want := fp(in)
	for range 1000 {
		// Rebuild the map each time: iteration order must not matter.
		in.Tags = map[string]string{"d": "4", "c": "3", "b": "2", "a": "1"}
		if fp(in) != want {
			t.Fatal("fingerprint not deterministic")
		}
	}
}

func TestComputeNeverPanics(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	words := []string{"", " ", "{{", "}}", "{{ default }}", "{{ tags.x }}", "<", ">", "(", ")", "$1", "0x", "0xzz", "a", "<anonymous closure>", "+ 12", "é"}
	pick := func() string {
		var b strings.Builder
		for range r.IntN(4) {
			b.WriteString(words[r.IntN(len(words))])
		}
		return b.String()
	}
	frame := func() Frame {
		return Frame{Function: pick(), Module: pick(), Filename: pick(), Package: pick(), InApp: r.IntN(2) == 0,
			Symbol: []SymbolStatus{"", SymbolOK, SymbolMissing}[r.IntN(3)], RelativeAddr: pick(), InstructionAddr: pick(), ImageAddr: pick(), DebugID: pick()}
	}
	for range 3000 {
		in := Input{Fingerprint: []string{pick(), pick()}, Message: Message{Template: pick(), Formatted: pick()}, Transaction: pick()}
		for range r.IntN(3) {
			e := Exception{Type: pick(), Value: pick(), TypeObfuscated: r.IntN(5) == 0}
			for range r.IntN(5) {
				e.Frames = append(e.Frames, frame())
			}
			in.Exceptions = append(in.Exceptions, e)
		}
		for range r.IntN(3) {
			in.Threads = append(in.Threads, Thread{Crashed: r.IntN(3) == 0, Current: r.IntN(2) == 0, Frames: []Frame{frame()}})
		}
		if got := Compute(in); len(got.Fingerprint) != 64 || got.Title == "" {
			t.Fatalf("bad result %+v", got)
		}
	}
}
