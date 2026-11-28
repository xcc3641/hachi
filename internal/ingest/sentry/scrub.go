package sentry

import (
	"encoding/json"
	"strings"
)

// IP stripping (requirements P1, P3). Runs before the envelope is written to
// the disk queue. The list is below
// («剥离清单»); keep the two in sync.

// clientAddrHeaders are request headers that carry a client address.
var clientAddrHeaders = []string{
	"x-forwarded-for", "x-real-ip", "cf-connecting-ip", "true-client-ip",
	"x-client-ip", "x-cluster-client-ip", "fastly-client-ip", "forwarded",
	"forwarded-for", "x-forwarded", "x-original-forwarded-for", "client-ip",
	"remote-addr", "x-envoy-external-address", "cf-pseudo-ipv4", "x-appengine-user-ip",
}

// ipFields is matched case-insensitively against member names of: the
// envelope header, event.user, event.sdk, event.request.env and
// event.request.headers.
var ipFields = func() map[string]bool {
	m := map[string]bool{
		"ip_address": true, "ip": true, "client_ip": true, "remote_ip": true,
		"remote_addr": true, "remote_host": true, "forwarded_for": true,
	}
	for _, h := range clientAddrHeaders {
		u := strings.ReplaceAll(h, "-", "_")
		m[h] = true         // X-Forwarded-For
		m[u] = true         // x_forwarded_for
		m["http_"+u] = true // CGI env: HTTP_X_FORWARDED_FOR
	}
	return m
}()

// scrubObject removes ipFields members from a JSON object. Non-objects are
// returned unchanged.
func scrubObject(raw json.RawMessage) (json.RawMessage, bool) {
	ms, err := parseObject(raw)
	if err != nil {
		return raw, false
	}
	ms, removed := deleteMembers(ms, ipFields)
	if !removed {
		return raw, false
	}
	return writeObject(ms), true
}

// scrubHeaders handles request.headers in both shapes Sentry accepts:
// {"Name":"value"} and [["Name","value"], …].
func scrubHeaders(raw json.RawMessage) (json.RawMessage, bool) {
	if out, changed := scrubObject(raw); changed {
		return out, true
	}
	var pairs []json.RawMessage
	if json.Unmarshal(raw, &pairs) != nil {
		return raw, false
	}
	kept := pairs[:0:0]
	for _, p := range pairs {
		var kv []json.RawMessage
		var name string
		if json.Unmarshal(p, &kv) == nil && len(kv) >= 1 && json.Unmarshal(kv[0], &name) == nil && ipFields[strings.ToLower(name)] {
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == len(pairs) {
		return raw, false
	}
	out := []byte{'['}
	for i, p := range kept {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, p...)
	}
	return append(out, ']'), true
}

// scrubRequest strips request.env address keys and address headers.
func scrubRequest(raw json.RawMessage) (json.RawMessage, bool) {
	ms, err := parseObject(raw)
	if err != nil {
		return raw, false
	}
	changed := false
	for i, m := range ms {
		var out json.RawMessage
		var c bool
		switch strings.ToLower(m.key) {
		case "env":
			out, c = scrubObject(m.raw)
		case "headers":
			out, c = scrubHeaders(m.raw)
		default:
			continue
		}
		if c {
			ms[i].raw, changed = out, true
		}
	}
	if !changed {
		return raw, false
	}
	return writeObject(ms), true
}

// scrubEvent strips client addresses from a parsed event object: user,
// request and sdk.
func scrubEvent(ms []member) ([]member, bool) {
	changed := false
	for i, m := range ms {
		var out json.RawMessage
		var c bool
		switch m.key {
		case "user", "sdk":
			out, c = scrubObject(m.raw)
		case "request":
			out, c = scrubRequest(m.raw)
		default:
			continue
		}
		if c {
			ms[i].raw, changed = out, true
		}
	}
	return ms, changed
}

// CountryTag is the event tag that carries the request's CF-IPCountry
// (D33); the crash pipeline lifts it into the $exception country column.
const CountryTag = "country"

// VariantTag carries the DSN key's App variant (D34).
const VariantTag = "hachi.variant"

// setTag adds tags[tag] to an event's members unless the event already has
// that tag. Tags come as {"k":"v"} or [["k","v"], …]; anything else is left
// alone.
func setTag(ms []member, tag, value string) ([]member, bool) {
	raw, ok := getMember(ms, "tags")
	if !ok || string(raw) == "null" {
		return setMember(ms, "tags", writeObject([]member{{tag, encodeString(value)}})), true
	}
	if tms, err := parseObject(raw); err == nil {
		if _, has := getMember(tms, tag); has {
			return ms, false
		}
		return setMember(ms, "tags", writeObject(append(tms, member{tag, encodeString(value)}))), true
	}
	var pairs []json.RawMessage
	if json.Unmarshal(raw, &pairs) != nil {
		return ms, false
	}
	for _, p := range pairs {
		var kv []string
		if json.Unmarshal(p, &kv) == nil && len(kv) > 0 && kv[0] == tag {
			return ms, false
		}
	}
	pair, _ := json.Marshal([]string{tag, value})
	out, err := json.Marshal(append(pairs, pair))
	if err != nil {
		return ms, false
	}
	return setMember(ms, "tags", out), true
}
