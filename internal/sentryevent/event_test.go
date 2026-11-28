package sentryevent

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// semantic decodes b keeping numbers as text, for comparisons that ignore key
// order and whitespace but not number precision.
func semantic(t testing.TB, b []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return v
}

func roundTrip(t testing.TB, in []byte) []byte {
	t.Helper()
	ev, err := Parse(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ev.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(semantic(t, in), semantic(t, out)) {
		t.Fatalf("round trip changed the event:\n in: %s\nout: %s", in, out)
	}
	return out
}

func TestRoundTripEdgeCases(t *testing.T) {
	for _, in := range []string{
		`{}`,
		// numbers beyond float64/int64 precision, typed and raw
		`{"extra":{"big":123456789012345678901234567890,"f":1.50,"e":1e400},"timestamp":1732700000.123456789}`,
		// unknown members everywhere
		`{"x_top":1,"exception":{"x_list":true,"values":[{"x_exc":[1,2],"type":"E","stacktrace":{"x_st":null,"frames":[{"x_frame":{"a":1},"function":"f","vars":{"k":"v"},"pre_context":["a"],"data":{"x_data":2,"symbolicator_status":"missing"}}]}}]}}`,
		// typed members with the wrong JSON type or null are kept raw
		`{"platform":7,"level":null,"fingerprint":"not-a-list","user":{"id":42},"exception":{"values":[{"type":1,"stacktrace":{"frames":[{"lineno":"12","colno":3.5,"in_app":"yes","instruction_addr":true,"function":null}]}}]}}`,
		// bare-list forms are kept as lists
		`{"exception":[{"type":"A"}],"threads":[{"id":1,"stacktrace":{"frames":[]}}],"breadcrumbs":[{"message":"m","timestamp":1.5}]}`,
		// html-ish characters and escapes
		`{"exception":{"values":[{"stacktrace":{"frames":[{"function":"<redacted>","filename":"a&b.dart","abs_path":"é\n"}]}}]}}`,
		// list members that are not objects make that member raw, not the event
		`{"exception":{"values":[1,"x"]},"debug_meta":{"images":[null,{"type":"elf"}]}}`,
		// duplicate keys: last one wins
		`{"release":"a","release":"b"}`,
	} {
		ev, err := Parse([]byte(in))
		if err != nil {
			t.Fatalf("Parse(%s): %v", in, err)
		}
		out, err := ev.Encode()
		if err != nil {
			t.Fatalf("Encode(%s): %v", in, err)
		}
		want := semantic(t, []byte(in))
		if strings.Contains(in, `"release":"a","release":"b"`) {
			want = map[string]any{"release": "b"}
		}
		if !reflect.DeepEqual(want, semantic(t, out)) {
			t.Errorf("round trip changed\n in: %s\nout: %s", in, out)
		}
	}
	if _, err := Parse([]byte(`[1]`)); err == nil {
		t.Error("Parse accepted a non-object")
	}
	if _, err := Parse([]byte(`not json`)); err == nil {
		t.Error("Parse accepted garbage")
	}
}

func TestRawBytesSurviveFrameRewrite(t *testing.T) {
	in := `{"extra":{"big":123456789012345678901234567890,"f":1.50},"exception":{"values":[{"type":"Dz","stacktrace":{"frames":[{"platform":"native","instruction_addr":"0x0000007b1f2c","x":1.0},{"function":"keep","lineno":3}]}}]},"contexts":{"app":{"app_identifier":"com.a"}}}`
	ev, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	st := ev.Exceptions()[0].Stacktrace
	nf := &Frame{Function: "main", Platform: "dart", InstructionAddr: st.Frames[0].InstructionAddr}
	nf.EnsureData().SymbolicatorStatus = StatusSymbolicated
	st.Frames[0] = nf
	ev.Exceptions()[0].Type = "StateError"
	out, err := ev.Encode()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"extra":{"big":123456789012345678901234567890,"f":1.50},"exception":{"values":[{"type":"StateError","stacktrace":{"frames":[{"function":"main","instruction_addr":"0x0000007b1f2c","platform":"dart","data":{"symbolicator_status":"symbolicated"}},{"function":"keep","lineno":3}]}}]},"contexts":{"app":{"app_identifier":"com.a"}}}`
	if string(out) != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
}

func TestDropAndOverride(t *testing.T) {
	ev, _ := Parse([]byte(`{"exception":{"values":[{"module":"a.b","type":"c","stacktrace":{"frames":[{"lineno":"7","data":{"symbolicator_status":"missing","debug_id":"x","keep":1}}]}}]}}`))
	exc := ev.Exceptions()[0]
	exc.DropModule()
	f := exc.Stacktrace.Frames[0]
	if n, ok := f.Line(); !ok || n != 7 {
		t.Fatalf("Line() = %d, %v", n, ok)
	}
	f.Lineno = 9 // typed value set later wins over the raw original
	f.Data.Drop("symbolicator_status")
	f.Data.Drop("debug_id")
	out, _ := ev.Encode()
	if want := `{"exception":{"values":[{"type":"c","stacktrace":{"frames":[{"lineno":9,"data":{"keep":1}}]}}]}}`; string(out) != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
	f.Data.Drop("keep")
	if !f.Data.Empty() {
		t.Fatal("data not empty")
	}
	f.DropData()
	out, _ = ev.Encode()
	if want := `{"exception":{"values":[{"type":"c","stacktrace":{"frames":[{"lineno":9}]}}]}}`; string(out) != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
}

func TestCloneAndCopyFrom(t *testing.T) {
	ev, _ := Parse([]byte(`{"exception":{"values":[{"stacktrace":{"frames":[{"package":"","in_app":false,"image_addr":"0x10","vars":{"a":1},"data":{"inlined":true}}]}}]}}`))
	src := ev.Exceptions()[0].Stacktrace.Frames[0]
	c := src.Clone()
	*c.InApp = true
	c.Data.Inlined = false
	if *src.InApp || !src.Data.Inlined {
		t.Fatal("Clone shares state")
	}
	dst := &Frame{}
	dst.CopyFrom(src, "package", "in_app", "image_addr", "symbol_addr", "vars")
	b, _ := dst.MarshalJSON()
	if want := `{"package":"","in_app":false,"image_addr":"0x10","vars":{"a":1}}`; string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}

func TestAccessors(t *testing.T) {
	ev, err := Parse([]byte(`{
		"event_id":"0123456789abcdef0123456789abcdef","timestamp":"2026-11-21T10:41:58.349Z","platform":"other",
		"release":"com.acme.tide@1.5.1+27","dist":"27","environment":"production","level":"error",
		"logger":"l","transaction":"/home","fingerprint":["a","b"],
		"message":{"formatted":"hello 1","message":"hello %s"},
		"tags":[["os","android"],["n",3]],
		"user":{"id":42,"username":"u"},
		"contexts":{"app":{"app_identifier":"com.acme.tide","app_build":"27"},"os":{"name":"Android","version":"14"},"device":{"model":"Pixel","archs":["arm64-v8a"]}},
		"breadcrumbs":{"values":[{"timestamp":1732700000.5,"category":"nav","message":"m"}]},
		"sdk":{"name":"sentry.dart.flutter","version":"9.30.1","packages":[{"name":"pub:sentry","version":"9.30.1"}],"integrations":["a"]},
		"exception":{"values":[{"type":"StateError","value":"x","mechanism":{"type":"onError","handled":false},
			"stacktrace":{"frames":[{"instruction_addr":"0x7750c51010","in_app":true}]}}]},
		"threads":{"values":[{"id":"main","crashed":true,"stacktrace":{"frames":[{"function":"t"}]}}]},
		"debug_meta":{"images":[{"type":"elf","debug_id":"0a559bde-17e4-e1b5-1b4c-f71f4b808ac7","code_id":"c","code_file":"/a.apk","image_addr":"0x7750c51000","image_size":15142912,"arch":"arm64"},{"type":"proguard","uuid":"0b84dfb7-f1c4-3818-8982-02141de04ac6"}]}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if ts, ok := ev.Time(); !ok || !ts.Equal(time.Date(2026, 11, 21, 10, 41, 58, 349e6, time.UTC)) {
		t.Errorf("Time = %v %v", ts, ok)
	}
	if ev.MessageText() != "hello 1" {
		t.Errorf("MessageText = %q", ev.MessageText())
	}
	if tags := ev.TagMap(); tags["os"] != "android" || tags["n"] != "3" {
		t.Errorf("TagMap = %v", tags)
	}
	if ev.User.UserID() != "42" || ev.User.Username != "u" {
		t.Errorf("user = %+v", ev.User)
	}
	if app := ev.Contexts.App(); app.AppIdentifier != "com.acme.tide" || app.AppBuild != "27" {
		t.Errorf("app = %+v", app)
	}
	if ev.Contexts.OS().Version != "14" || ev.Contexts.Device().Archs[0] != "arm64-v8a" {
		t.Errorf("os/device")
	}
	if got := ev.Contexts.Names(); !reflect.DeepEqual(got, []string{"app", "os", "device"}) {
		t.Errorf("Names = %v", got)
	}
	if ev.Breadcrumbs.Values[0].Category != "nav" || ev.SDK.Packages[0].Version != "9.30.1" {
		t.Errorf("breadcrumbs/sdk")
	}
	exc := ev.Exceptions()[0]
	if exc.Mechanism.Type != "onError" || *exc.Mechanism.Handled {
		t.Errorf("mechanism = %+v", exc.Mechanism)
	}
	f := exc.Stacktrace.Frames[0]
	if a, ok := f.InstructionAddr.Uint64(); !ok || a != 0x7750c51010 {
		t.Errorf("instruction_addr = %x %v", a, ok)
	}
	img := ev.Images()[0]
	if sz, ok := img.ImageSize.Uint64(); !ok || sz != 15142912 || img.Arch != "arm64" {
		t.Errorf("image = %+v", img)
	}
	if ev.Images()[1].UUID == "" || !*ev.ThreadValues()[0].Crashed {
		t.Errorf("proguard image / thread")
	}
	if n := len(ev.AllStacktraces()); n != 2 {
		t.Errorf("AllStacktraces = %d", n)
	}
	var unix Event
	unix.Timestamp = json.RawMessage(`1732700000.25`)
	if ts, ok := unix.Time(); !ok || ts.Unix() != 1732700000 || ts.Nanosecond() != 250e6 {
		t.Errorf("unix Time = %v", ts)
	}
}

func TestAddr(t *testing.T) {
	for in, want := range map[string]uint64{`"0x10"`: 16, `"0X1F"`: 31, `"42"`: 42, `42`: 42, `" 0x0000007b "`: 0x7b} {
		if got, ok := Addr(in).Uint64(); !ok || got != want {
			t.Errorf("Addr(%s) = %d %v", in, got, ok)
		}
	}
	for _, in := range []string{``, `"zz"`, `1.5`, `"-1"`} {
		if _, ok := Addr(in).Uint64(); ok {
			t.Errorf("Addr(%s) parsed", in)
		}
	}
	if string(HexAddr(0xc6f67)) != `"0xc6f67"` {
		t.Error("HexAddr")
	}
}
