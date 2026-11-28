package sentry

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// binaryBlob has newlines, NULs, CRs and bytes that are not UTF-8.
var binaryBlob = []byte("line1\nline2\r\n\x00\x01\xff\xfe\x80{\"type\":\"event\"}\n\n\xc3\x28end")

func TestParseShapes(t *testing.T) {
	bin := string(binaryBlob)
	cases := []struct {
		name  string
		in    string
		types []string
		pays  []string
	}{
		{"header only", `{}`, nil, nil},
		{"header only with newline", "{}\n", nil, nil},
		{"one item with length", "{\"event_id\":\"9ec79c33ec9942ab8353589fcb2e04dc\"}\n{\"type\":\"event\",\"length\":2}\n{}\n",
			[]string{"event"}, []string{"{}"}},
		{"no trailing newline", "{}\n{\"type\":\"event\",\"length\":2}\n{}", []string{"event"}, []string{"{}"}},
		{"implicit length", "{}\n{\"type\":\"event\"}\n{\"a\":1}\n{\"type\":\"session\"}\n{\"s\":2}", []string{"event", "session"}, []string{`{"a":1}`, `{"s":2}`}},
		{"implicit length keeps CR", "{}\n{\"type\":\"session\"}\n{\"s\":2}\r\n", []string{"session"}, []string{"{\"s\":2}\r"}},
		{"binary attachment", "{}\n{\"type\":\"attachment\",\"length\":" + itoa(len(bin)) + ",\"filename\":\"a.bin\"}\n" + bin + "\n",
			[]string{"attachment"}, []string{bin}},
		{"empty payload with length", "{}\n{\"type\":\"attachment\",\"length\":0}\n\n{\"type\":\"event\",\"length\":2}\n{}",
			[]string{"attachment", "event"}, []string{"", "{}"}},
		{"empty payload at EOF", "{}\n{\"type\":\"attachment\",\"length\":0}", []string{"attachment"}, []string{""}},
		{"empty implicit payload", "{}\n{\"type\":\"session\"}\n\n{\"type\":\"session\"}\n", []string{"session", "session"}, []string{"", ""}},
		{"multiple events", "{}\n{\"type\":\"event\",\"length\":7}\n{\"a\":1}\n{\"type\":\"event\",\"length\":7}\n{\"a\":2}\n",
			[]string{"event", "event"}, []string{`{"a":1}`, `{"a":2}`}},
		{"unknown type", "{}\n{\"type\":\"wat\",\"length\":3}\nabc\n", []string{"wat"}, []string{"abc"}},
		{"length null is implicit", "{}\n{\"type\":\"log\",\"length\":null}\nxyz\n", []string{"log"}, []string{"xyz"}},
		{"stray empty line between items", "{}\n{\"type\":\"log\",\"length\":1}\na\n\n{\"type\":\"log\",\"length\":1}\nb\n", []string{"log", "log"}, []string{"a", "b"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, err := Parse([]byte(c.in))
			if err != nil {
				t.Fatal(err)
			}
			if len(env.Items) != len(c.types) {
				t.Fatalf("items = %d, want %d", len(env.Items), len(c.types))
			}
			for i, it := range env.Items {
				if it.Type != c.types[i] || string(it.Payload) != c.pays[i] {
					t.Errorf("item %d = %q %q, want %q %q", i, it.Type, it.Payload, c.types[i], c.pays[i])
				}
			}
			// Encode → Parse is the identity on types and payloads.
			again, err := Parse(env.Encode())
			if err != nil {
				t.Fatalf("reparse: %v", err)
			}
			if len(again.Items) != len(env.Items) {
				t.Fatalf("reparse items = %d", len(again.Items))
			}
			for i := range env.Items {
				if again.Items[i].Type != env.Items[i].Type || !bytes.Equal(again.Items[i].Payload, env.Items[i].Payload) {
					t.Errorf("reparse item %d differs", i)
				}
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want error
	}{
		{"empty", "", ErrInvalidEnvelope},
		{"header not JSON", "hello\n{\"type\":\"event\"}\n{}", ErrInvalidEnvelope},
		{"header is array", "[]\n", ErrInvalidEnvelope},
		{"item header not JSON", "{}\nnope\n{}", ErrInvalidEnvelope},
		{"item without type", "{}\n{\"length\":2}\n{}", ErrInvalidEnvelope},
		{"type not string", "{}\n{\"type\":3}\n{}", ErrInvalidEnvelope},
		{"truncated payload", "{}\n{\"type\":\"event\",\"length\":10}\n{}", ErrInvalidEnvelope},
		{"length past EOF no newline", "{}\n{\"type\":\"event\",\"length\":5}", ErrInvalidEnvelope},
		{"payload not followed by newline", "{}\n{\"type\":\"event\",\"length\":1}\n{}\n", ErrInvalidEnvelope},
		{"negative length", "{}\n{\"type\":\"event\",\"length\":-1}\n{}", ErrInvalidEnvelope},
		{"float length", "{}\n{\"type\":\"event\",\"length\":1.5}\n{}", ErrInvalidEnvelope},
		{"huge length", "{}\n{\"type\":\"event\",\"length\":99999999999999}\n{}", ErrTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse([]byte(c.in)); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestParseLimits(t *testing.T) {
	var b strings.Builder
	b.WriteString("{}\n")
	for i := 0; i < 11; i++ {
		b.WriteString("{\"type\":\"session\",\"length\":2}\n{}\n")
	}
	if _, err := parse([]byte(b.String()), Limits{MaxItems: 10}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("item count: err = %v", err)
	}
	if _, err := parse([]byte(b.String()), Limits{MaxItems: 11}); err != nil {
		t.Fatalf("11 items under limit 11: %v", err)
	}
	big := "{}\n{\"type\":\"attachment\",\"length\":100}\n" + strings.Repeat("x", 100) + "\n"
	if _, err := parse([]byte(big), Limits{MaxItemBytes: 99}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("item size: err = %v", err)
	}
	implicit := "{}\n{\"type\":\"log\"}\n" + strings.Repeat("x", 100) + "\n"
	if _, err := parse([]byte(implicit), Limits{MaxItemBytes: 99}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("implicit item size: err = %v", err)
	}
}

func TestAttachmentsAccessor(t *testing.T) {
	in := "{}\n{\"type\":\"attachment\",\"length\":" + itoa(len(binaryBlob)) +
		",\"filename\":\"log.bin\",\"content_type\":\"application/octet-stream\"}\n" + string(binaryBlob) +
		"\n{\"type\":\"attachment\",\"length\":3,\"filename\":\"v.json\",\"attachment_type\":\"event.view_hierarchy\"}\nabc"
	env, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	as := env.Attachments()
	if len(as) != 2 {
		t.Fatalf("attachments = %d", len(as))
	}
	if as[0].Filename != "log.bin" || as[0].ContentType != "application/octet-stream" || as[0].AttachmentType != "event.attachment" || !bytes.Equal(as[0].Data, binaryBlob) {
		t.Errorf("attachment 0 = %+v", as[0])
	}
	if as[1].AttachmentType != "event.view_hierarchy" || string(as[1].Data) != "abc" {
		t.Errorf("attachment 1 = %+v", as[1])
	}
	if _, ok := env.Event(); ok {
		t.Error("Event() on an attachment-only envelope")
	}
}

func TestEncodeKeepsUnknownItemHeaderFields(t *testing.T) {
	env, err := Parse([]byte("{\"x\":1}\n{\"type\":\"attachment\",\"filename\":\"a\",\"future\":{\"k\":[1,2]}}\nhello\n"))
	if err != nil {
		t.Fatal(err)
	}
	out := string(env.Encode())
	want := "{\"x\":1}\n{\"type\":\"attachment\",\"filename\":\"a\",\"future\":{\"k\":[1,2]},\"length\":5}\nhello\n"
	if out != want {
		t.Fatalf("Encode =\n%q\nwant\n%q", out, want)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
