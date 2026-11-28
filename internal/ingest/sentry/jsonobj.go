package sentry

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Order-preserving JSON object surgery. Values stay as the exact bytes the
// client sent (numbers keep their precision, unknown fields are untouched);
// only the members we change are re-encoded.

type member struct {
	key string
	raw json.RawMessage
}

var errNotObject = errors.New("not a JSON object")

func parseObject(b []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errNotObject
	}
	var ms []member
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, errNotObject
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		ms = append(ms, member{key, raw})
	}
	if _, err := dec.Token(); err != nil { // closing '}'
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after JSON object")
	}
	return ms, nil
}

func writeObject(ms []member) []byte {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, m := range ms {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(encodeString(m.key))
		buf.WriteByte(':')
		buf.Write(m.raw)
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

func encodeString(s string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func getMember(ms []member, key string) (json.RawMessage, bool) {
	for _, m := range ms {
		if m.key == key {
			return m.raw, true
		}
	}
	return nil, false
}

// setMember replaces every member named key (keeping the first position) or
// appends one.
func setMember(ms []member, key string, raw json.RawMessage) []member {
	out := ms[:0:0]
	done := false
	for _, m := range ms {
		if m.key == key {
			if done {
				continue
			}
			m.raw, done = raw, true
		}
		out = append(out, m)
	}
	if !done {
		out = append(out, member{key, raw})
	}
	return out
}

// deleteMembers drops members whose lowercased key is in keys. It reports
// whether anything was removed.
func deleteMembers(ms []member, keys map[string]bool) ([]member, bool) {
	out := ms[:0:0]
	removed := false
	for _, m := range ms {
		if keys[strings.ToLower(m.key)] {
			removed = true
			continue
		}
		out = append(out, m)
	}
	return out, removed
}
