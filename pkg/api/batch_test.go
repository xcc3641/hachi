package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const (
	testNow  = int64(1795749165123)
	testUUID = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

func trackLine(extra string) string {
	return `{"t":"track","id":"` + testUUID + `","ts":1795748400123,"n":"export_done","d":"u1"` + extra + `}`
}

// propsOfSize returns a p object whose PropsSize is exactly n (n ≥ 8).
func propsOfSize(n int) string {
	return `{"x":"` + strings.Repeat("a", n-8) + `"}`
}

// propsWithKeys returns a p object with n keys.
func propsWithKeys(n int) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"k%d":%d`, i, i)
	}
	b.WriteByte('}')
	return b.String()
}

// unsetLineOfSize returns a valid people_unset line of exactly n bytes.
func unsetLineOfSize(n int) string {
	head := `{"t":"people_unset","id":"` + testUUID + `","ts":1795748400123,"d":"u1","k":["`
	tail := `"]}`
	return head + strings.Repeat("k", n-len(head)-len(tail)) + tail
}

func TestValidateLine(t *testing.T) {
	const day = int64(86_400_000)
	tsLine := func(ts int64) string {
		return fmt.Sprintf(`{"t":"track","id":"%s","ts":%d,"n":"e","d":"u1"}`, testUUID, ts)
	}
	cases := []struct {
		name string
		line string
		want RejectReason // "" = accepted
	}{
		{"track ok", trackLine(`,"s":"s1","p":{"a":1}`), ""},
		{"track without p", trackLine(""), ""},
		{"ctx ok without id and ts", `{"t":"ctx","platform":"ios","tz_offset":0}`, ""},
		{"identify ok", `{"t":"identify","id":"` + testUUID + `","ts":1795748400123,"d":"u1","a":"anon"}`, ""},
		{"people_set ok", `{"t":"people_set","id":"` + testUUID + `","ts":1795748400123,"d":"u1","p":{"x":1}}`, ""},
		{"people_set_once ok", `{"t":"people_set_once","id":"` + testUUID + `","ts":1795748400123,"d":"u1","p":{"x":1}}`, ""},
		{"people_unset ok", `{"t":"people_unset","id":"` + testUUID + `","ts":1795748400123,"d":"u1","k":["x"]}`, ""},
		{"sdk_stats ok", `{"t":"sdk_stats","id":"` + testUUID + `","ts":1795748400123,"dropped":{"expired":3}}`, ""},
		{"unknown field ignored", trackLine(`,"zz":{"a":[1]}`), ""},
		{"uppercase uuid ok", strings.Replace(trackLine(""), testUUID, strings.ToUpper(testUUID), 1), ""},

		{"not json", `hello`, RejectInvalidJSON},
		{"array", `[1,2]`, RejectInvalidJSON},
		{"truncated", `{"t":"track","id":`, RejectInvalidJSON},
		{"ts wrong type", `{"t":"track","id":"` + testUUID + `","ts":"now","n":"e","d":"u1"}`, RejectInvalidJSON},
		{"p not object", trackLine(`,"p":[1]`), RejectInvalidJSON},
		{"ts float", `{"t":"track","id":"` + testUUID + `","ts":1.5,"n":"e","d":"u1"}`, RejectInvalidJSON},

		{"missing t", `{"id":"` + testUUID + `","ts":1795748400123}`, RejectMissingField},
		{"unknown t", `{"t":"page_view","id":"` + testUUID + `","ts":1795748400123}`, RejectUnknownType},

		{"track missing id", `{"t":"track","ts":1795748400123,"n":"e","d":"u1"}`, RejectMissingField},
		{"track missing ts", `{"t":"track","id":"` + testUUID + `","n":"e","d":"u1"}`, RejectMissingField},
		{"track missing n", `{"t":"track","id":"` + testUUID + `","ts":1795748400123,"d":"u1"}`, RejectMissingField},
		{"track missing d", `{"t":"track","id":"` + testUUID + `","ts":1795748400123,"n":"e"}`, RejectMissingField},
		{"identify missing a", `{"t":"identify","id":"` + testUUID + `","ts":1795748400123,"d":"u1"}`, RejectMissingField},
		{"people_set empty p", `{"t":"people_set","id":"` + testUUID + `","ts":1795748400123,"d":"u1","p":{}}`, RejectMissingField},
		{"people_set_once missing d", `{"t":"people_set_once","id":"` + testUUID + `","ts":1795748400123,"p":{"x":1}}`, RejectMissingField},
		{"people_unset empty k", `{"t":"people_unset","id":"` + testUUID + `","ts":1795748400123,"d":"u1","k":[]}`, RejectMissingField},
		{"sdk_stats empty dropped", `{"t":"sdk_stats","id":"` + testUUID + `","ts":1795748400123,"dropped":{}}`, RejectMissingField},

		{"bad id", strings.Replace(trackLine(""), testUUID, "not-a-uuid", 1), RejectBadID},
		{"uuid without dashes", strings.Replace(trackLine(""), testUUID, strings.ReplaceAll(testUUID, "-", ""), 1), RejectBadID},

		{"ts oldest allowed", tsLine(testNow - 31*day), ""},
		{"ts 1 ms too old", tsLine(testNow - 31*day - 1), RejectBadTimestamp},
		{"ts newest allowed", tsLine(testNow + day), ""},
		{"ts 1 ms too new", tsLine(testNow + day + 1), RejectBadTimestamp},
		{"ts negative", tsLine(-5), RejectBadTimestamp},

		{"name 128 runes", strings.Replace(trackLine(""), `"n":"export_done"`, `"n":"`+strings.Repeat("あ", 128)+`"`, 1), ""},
		{"name 129 runes", strings.Replace(trackLine(""), `"n":"export_done"`, `"n":"`+strings.Repeat("あ", 129)+`"`, 1), RejectNameTooLong},
		{"name limit only on track", `{"t":"identify","id":"` + testUUID + `","ts":1795748400123,"d":"u1","a":"x","n":"` + strings.Repeat("x", 200) + `"}`, ""},

		{"255 props", trackLine(`,"p":` + propsWithKeys(255)), ""},
		{"256 props", trackLine(`,"p":` + propsWithKeys(256)), RejectTooManyProps},
		{"256 props on people_set", `{"t":"people_set","id":"` + testUUID + `","ts":1795748400123,"d":"u1","p":` + propsWithKeys(256) + `}`, RejectTooManyProps},
		{"props 32768 bytes", trackLine(`,"p":` + propsOfSize(MaxPropsBytes)), ""},
		{"props 32769 bytes", trackLine(`,"p":` + propsOfSize(MaxPropsBytes+1)), RejectTooLarge},

		{"line 65536 bytes", unsetLineOfSize(MaxLineBytes), ""},
		{"line 65537 bytes", unsetLineOfSize(MaxLineBytes + 1), RejectTooLarge},

		{"order: missing field before bad id", `{"t":"track","id":"bad","ts":1795748400123,"d":"u1"}`, RejectMissingField},
		{"order: bad id before bad ts", `{"t":"track","id":"bad","ts":5,"n":"e","d":"u1"}`, RejectBadID},
		{"order: bad ts before long name", `{"t":"track","id":"` + testUUID + `","ts":5,"n":"` + strings.Repeat("x", 129) + `","d":"u1"}`, RejectBadTimestamp},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, reason, ok := ValidateLine([]byte(c.line), testNow)
			if c.want == "" {
				if !ok {
					t.Fatalf("rejected with %q, want accepted", reason)
				}
				return
			}
			if ok || reason != c.want {
				t.Fatalf("got (%q, ok=%v), want %q", reason, ok, c.want)
			}
		})
	}
}

func TestValidateLineKeepsIDOnRejection(t *testing.T) {
	r, reason, _ := ValidateLine([]byte(unsetLineOfSize(MaxLineBytes+10)), testNow)
	if reason != RejectTooLarge || r.ID != testUUID {
		t.Fatalf("got reason %q id %q", reason, r.ID)
	}
	r, reason, _ = ValidateLine([]byte(`{"t":"track","id":"`+testUUID+`","ts":"x"}`), testNow)
	if reason != RejectInvalidJSON || r.ID != testUUID {
		t.Fatalf("got reason %q id %q", reason, r.ID)
	}
}

func TestPropsSizeMatchesHelper(t *testing.T) {
	var p map[string]json.RawMessage
	if err := json.Unmarshal([]byte(propsOfSize(MaxPropsBytes)), &p); err != nil {
		t.Fatal(err)
	}
	if got := PropsSize(p); got != MaxPropsBytes {
		t.Fatalf("PropsSize = %d, want %d", got, MaxPropsBytes)
	}
	// No HTML escaping: < > & count as one byte each.
	if got := PropsSize(map[string]json.RawMessage{"a": json.RawMessage(`"<&>"`)}); got != len(`{"a":"<&>"}`) {
		t.Fatalf("PropsSize with html chars = %d", got)
	}
	if PropsSize(nil) != 0 {
		t.Fatal("nil props must be 0")
	}
}

func TestDecodeEncodeLinePreservesValues(t *testing.T) {
	in := trackLine(`,"p":{"order_id":12345678901234567890,"price":1.10,"html":"<b>&</b>","nested":{"a":[1,{"b":null}]}}`)
	r, err := DecodeLine([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	out, err := EncodeLine(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`12345678901234567890`, `1.10`, `"<b>&</b>"`, `{"a":[1,{"b":null}]}`} {
		if !bytes.Contains(out, []byte(want)) {
			t.Errorf("encoded line lost %s: %s", want, out)
		}
	}
	if bytes.HasSuffix(out, []byte("\n")) {
		t.Error("EncodeLine must not add a newline")
	}
}

func TestEncodeBatch(t *testing.T) {
	tz := 540
	body, err := EncodeBatch([]Record{
		{T: RecordCtx, DeviceContext: DeviceContext{Platform: "ios", TZOffset: &tz}},
		{T: RecordTrack, ID: testUUID, TS: 1, N: "e", D: "u"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"t":"ctx","platform":"ios","tz_offset":540}` + "\n" + `{"t":"track","id":"` + testUUID + `","ts":1,"n":"e","d":"u"}` + "\n"
	if string(body) != want {
		t.Fatalf("got\n%s\nwant\n%s", body, want)
	}
	zero := 0
	b, _ := EncodeLine(Record{T: RecordCtx, DeviceContext: DeviceContext{TZOffset: &zero}})
	if string(b) != `{"t":"ctx","tz_offset":0}` {
		t.Fatalf("UTC offset 0 must survive: %s", b)
	}
}

func TestClockCorrection(t *testing.T) {
	const m = int64(60_000)
	recv := int64(1_800_000_000_000)
	cases := []struct {
		name  string
		skew  int64 // received − sent
		sent0 bool
		want  int64
	}{
		{"no skew", 0, false, 0},
		{"just under threshold", 10*m - 1, false, 0},
		{"just under threshold negative", -(10*m - 1), false, 0},
		{"threshold", 10 * m, false, 10 * m},
		{"round down", 10*m + 29_999, false, 10 * m},
		{"round up", 10*m + 30_000, false, 11 * m},
		{"negative round", -(15*m + 20_000), false, -15 * m},
		{"negative round away", -(15*m + 30_000), false, -16 * m},
		{"one day", 24 * 60 * m, false, 24 * 60 * m},
		{"no header", 999 * m, true, 0},
	}
	for _, c := range cases {
		sent := recv - c.skew
		if c.sent0 {
			sent = 0
		}
		if got := ClockCorrection(recv, sent); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestIsUUID(t *testing.T) {
	for s, want := range map[string]bool{
		testUUID:                               true,
		strings.ToUpper(testUUID):              true,
		"":                                     false,
		"0f8fad5b-d9cb-469f-a165-70867728950":  false,
		"0f8fad5b-d9cb-469f-a165-70867728950g": false,
		"0f8fad5bxd9cb-469f-a165-70867728950e": false,
	} {
		if IsUUID(s) != want {
			t.Errorf("IsUUID(%q) = %v", s, !want)
		}
	}
}
