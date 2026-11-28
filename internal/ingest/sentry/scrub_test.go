package sentry

import (
	"encoding/json"
	"strings"
	"testing"
)

var testIPs = []string{"203.0.113.77", "198.51.100.23", "2001:db8::1234", "192.0.2.55"}

const dirtyEvent = `{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc","big":12345678901234567890123,"f":1.000000000000000000001,` +
	`"user":{"id":"u1","ip_address":"{{auto}}","geo":{"country_code":"JP"}},` +
	`"request":{"url":"https://x.test/a","env":{"REMOTE_ADDR":"203.0.113.77","SERVER_NAME":"x","HTTP_X_FORWARDED_FOR":"198.51.100.23"},` +
	`"headers":{"User-Agent":"ua","X-Forwarded-For":"198.51.100.23, 203.0.113.77","x-real-ip":"192.0.2.55","CF-Connecting-IP":"2001:db8::1234"}},` +
	`"sdk":{"name":"sentry.dart","client_ip":"192.0.2.55"},"tags":{"k":"<&>"}}`

func scrubString(t *testing.T, s string) string {
	t.Helper()
	ms, err := parseObject([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	ms, _ = scrubEvent(ms)
	return string(writeObject(ms))
}

func TestScrubEvent(t *testing.T) {
	out := scrubString(t, dirtyEvent)
	for _, ip := range testIPs {
		if strings.Contains(out, ip) {
			t.Errorf("%s survived: %s", ip, out)
		}
	}
	for _, gone := range []string{"ip_address", "{{auto}}", "REMOTE_ADDR", "X-Forwarded-For", "x-real-ip", "CF-Connecting-IP", "client_ip"} {
		if strings.Contains(out, gone) {
			t.Errorf("%s survived", gone)
		}
	}
	// Everything else is byte-for-byte what came in, in the same order.
	for _, kept := range []string{
		`"big":12345678901234567890123`, `"f":1.000000000000000000001`, `"user":{"id":"u1","geo":{"country_code":"JP"}}`,
		`"env":{"SERVER_NAME":"x"}`, `"headers":{"User-Agent":"ua"}`, `"sdk":{"name":"sentry.dart"}`, `"tags":{"k":"<&>"}`,
	} {
		if !strings.Contains(out, kept) {
			t.Errorf("missing %s in %s", kept, out)
		}
	}
	if !strings.HasPrefix(out, `{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc","big":`) {
		t.Errorf("member order changed: %s", out)
	}
	if !json.Valid([]byte(out)) {
		t.Fatal("invalid JSON")
	}
}

func TestScrubHeaderPairs(t *testing.T) {
	out := scrubString(t, `{"request":{"headers":[["X-Forwarded-For","203.0.113.77"],["Accept","*/*"],["True-Client-IP","192.0.2.55"]]}}`)
	if out != `{"request":{"headers":[["Accept","*/*"]]}}` {
		t.Fatalf("got %s", out)
	}
}

func TestScrubLeavesCleanEventUntouched(t *testing.T) {
	in := `{"user":{"id":"u"},"request":{"headers":{"A":"b"}},"sdk":{"name":"n"}}`
	ms, _ := parseObject([]byte(in))
	if _, changed := scrubEvent(ms); changed {
		t.Fatal("clean event reported as changed")
	}
}

func TestPrepareEnvelopeEventID(t *testing.T) {
	cases := []struct {
		name, header, event, wantID string
		wantNew                     bool
	}{
		{"header id wins", `{"event_id":"9ec79c33-ec99-42ab-8353-589fcb2e04dc"}`, `{"event_id":"11111111111111111111111111111111"}`, "9ec79c33ec9942ab8353589fcb2e04dc", false},
		{"from payload", `{}`, `{"event_id":"11111111111111111111111111111111"}`, "11111111111111111111111111111111", false},
		{"generated", `{}`, `{"message":"x"}`, "", true},
		{"bad header id replaced", `{"event_id":"nope"}`, `{"event_id":"22222222222222222222222222222222"}`, "22222222222222222222222222222222", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := Envelope{Header: json.RawMessage(c.header), Items: []Item{{Type: "event", Header: json.RawMessage(`{"type":"event"}`), Payload: []byte(c.event)}}}
			id, err := prepareEnvelope(&env, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if c.wantNew {
				if len(id) != 32 {
					t.Fatalf("generated id %q", id)
				}
			} else if id != c.wantID {
				t.Fatalf("id = %q, want %q", id, c.wantID)
			}
			if env.EventID() != id {
				t.Errorf("header event_id = %q, want %q", env.EventID(), id)
			}
			if c.wantNew && !strings.Contains(string(env.Items[0].Payload), `"event_id":"`+id+`"`) {
				t.Errorf("payload did not get the id: %s", env.Items[0].Payload)
			}
		})
	}
	env := Envelope{Header: json.RawMessage(`{"event_id":"nope","forwarded_for":"203.0.113.77"}`)}
	id, err := prepareEnvelope(&env, "", "")
	if err != nil || id != "" || string(env.Header) != `{}` {
		t.Fatalf("attachment-only, bad id: id=%q header=%s err=%v", id, env.Header, err)
	}
}

func TestTagCountry(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"a":1}`, `{"a":1,"tags":{"country":"JP"}}`},
		{`{"tags":null}`, `{"tags":{"country":"JP"}}`},
		{`{"tags":{"x":"y"}}`, `{"tags":{"x":"y","country":"JP"}}`},
		{`{"tags":{"country":"US"}}`, `{"tags":{"country":"US"}}`},
		{`{"tags":[["x","y"]]}`, `{"tags":[["x","y"],["country","JP"]]}`},
		{`{"tags":[["country","US"]]}`, `{"tags":[["country","US"]]}`},
		{`{"tags":"junk"}`, `{"tags":"junk"}`},
	}
	for _, tc := range cases {
		ms, err := parseObject([]byte(tc.in))
		if err != nil {
			t.Fatal(err)
		}
		ms, _ = setTag(ms, CountryTag, "JP")
		if got := string(writeObject(ms)); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestScrubUserPersonal(t *testing.T) {
	in := `{"user":{"id":"inst-1","Username":"N","email":"a@example.com","data":{"plan":"pro","contact":"b@example.com",` +
		`"n":{"x":" c@example.com ","k":1},"list":["d@example.com","keep",2]}},"extra":{"e":"kept@example.com"}}`
	out := scrubString(t, in)
	want := `{"user":{"id":"inst-1","data":{"plan":"pro","n":{"k":1},"list":["keep",2]}},"extra":{"e":"kept@example.com"}}`
	if out != want {
		t.Fatalf("got  %s\nwant %s", out, want)
	}
	// Nothing to remove: bytes unchanged.
	clean := `{"user":{"id":"inst-1","data":{"plan":"pro","at":"a@b"}}}`
	if got := scrubString(t, clean); got != clean {
		t.Fatalf("clean event changed: %s", got)
	}
}
