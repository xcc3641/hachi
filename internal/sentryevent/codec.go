package sentryevent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
)

// Order-preserving object codec shared by every type in this package.
//
// Each struct has typed fields (with json tags) for the members hachi reads or
// writes, plus an embedded ext that remembers the original member order and
// keeps every other member as the exact bytes the SDK sent. A member whose
// value does not fit its typed field (wrong JSON type, null, a float where an
// int is expected) is kept raw too, so decoding never loses data and numbers
// never lose precision. Encoding walks the original order: typed members are
// re-encoded from the struct, the rest are written back byte for byte; typed
// members set after decoding are appended in struct order.

var errNotObject = errors.New("sentryevent: not a JSON object")

type ext struct {
	order []string                   // member keys as received (typed and raw)
	extra map[string]json.RawMessage // members kept raw
}

// has reports whether key was present (typed or raw) or was set raw.
func (x *ext) has(key string) bool {
	for _, k := range x.order {
		if k == key {
			return true
		}
	}
	return false
}

func (x *ext) raw(key string) (json.RawMessage, bool) {
	r, ok := x.extra[key]
	return r, ok
}

func (x *ext) setRaw(key string, raw json.RawMessage) {
	if x.extra == nil {
		x.extra = map[string]json.RawMessage{}
	}
	if !x.has(key) {
		x.order = append(x.order, key)
	}
	x.extra[key] = append(json.RawMessage(nil), raw...)
}

// drop forgets key entirely: its raw value and its position. The caller
// zeroes the typed field (if any) so the member is not written again.
func (x *ext) drop(key string) {
	delete(x.extra, key)
	for i, k := range x.order {
		if k == key {
			x.order = append(x.order[:i:i], x.order[i+1:]...)
			return
		}
	}
}

// markPresent records key as present so a typed zero value is still written
// (e.g. a copied `"package": ""`).
func (x *ext) markPresent(key string) {
	if !x.has(key) {
		x.order = append(x.order, key)
	}
}

func (x ext) clone() ext {
	c := ext{order: append([]string(nil), x.order...)}
	if x.extra != nil {
		c.extra = make(map[string]json.RawMessage, len(x.extra))
		for k, v := range x.extra {
			c.extra[k] = v // raw values are never mutated in place
		}
	}
	return c
}

// copyKeys copies the presence and raw values of keys from src to dst; the
// caller copies the typed fields.
func copyKeys(dst, src *ext, keys ...string) {
	for _, k := range keys {
		if !src.has(k) {
			continue
		}
		if r, ok := src.extra[k]; ok {
			dst.setRaw(k, r)
		} else {
			dst.markPresent(k)
		}
	}
}

// holder is implemented by every modeled type (extp returns its ext).
type holder interface{ extp() *ext }

type fieldInfo struct {
	name  string
	index int
}

type structInfo struct {
	fields []fieldInfo
	byName map[string]int // json name -> position in fields
	ext    int            // field index of the ext
}

var (
	extType   = reflect.TypeOf(ext{})
	infoCache sync.Map // reflect.Type -> *structInfo
)

func infoOf(t reflect.Type) *structInfo {
	if v, ok := infoCache.Load(t); ok {
		return v.(*structInfo)
	}
	si := &structInfo{byName: map[string]int{}, ext: -1}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Type == extType {
			si.ext = i
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		si.byName[tag] = len(si.fields)
		si.fields = append(si.fields, fieldInfo{name: tag, index: i})
	}
	if si.ext < 0 {
		panic(fmt.Sprintf("sentryevent: %s has no ext field", t))
	}
	infoCache.Store(t, si)
	return si
}

type member struct {
	key string
	raw json.RawMessage
}

func parseMembers(b []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errNotObject
	}
	var out []member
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
		out = append(out, member{key, raw})
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("sentryevent: trailing data after object")
	}
	return out, nil
}

var nullJSON = []byte("null")

// decodeObject fills the struct v points to from the JSON object b.
func decodeObject(b []byte, v any) error {
	members, err := parseMembers(b)
	if err != nil {
		return err
	}
	rv := reflect.ValueOf(v).Elem()
	si := infoOf(rv.Type())
	x := v.(holder).extp()
	*x = ext{}
	for _, m := range members {
		if x.has(m.key) { // duplicate key: last one wins, first position kept
			delete(x.extra, m.key)
		} else {
			x.order = append(x.order, m.key)
		}
		pos, typed := si.byName[m.key]
		if typed && !bytes.Equal(bytes.TrimSpace(m.raw), nullJSON) {
			fv := rv.Field(si.fields[pos].index)
			nv := reflect.New(fv.Type())
			if json.Unmarshal(m.raw, nv.Interface()) == nil {
				fv.Set(nv.Elem())
				continue
			}
			fv.Set(reflect.Zero(fv.Type()))
		}
		if x.extra == nil {
			x.extra = map[string]json.RawMessage{}
		}
		x.extra[m.key] = m.raw
	}
	return nil
}

// encodeObject writes the struct v points to as a JSON object.
func encodeObject(v any) ([]byte, error) {
	rv := reflect.ValueOf(v).Elem()
	si := infoOf(rv.Type())
	x := v.(holder).extp()

	var buf bytes.Buffer
	buf.WriteByte('{')
	n := 0
	write := func(key string, val []byte) {
		if n > 0 {
			buf.WriteByte(',')
		}
		n++
		k, _ := marshal(key)
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(val)
	}
	done := make(map[string]bool, len(x.order))
	for _, key := range x.order {
		if done[key] {
			continue
		}
		done[key] = true
		if pos, typed := si.byName[key]; typed {
			fv := rv.Field(si.fields[pos].index)
			_, isRaw := x.extra[key]
			// A typed value set after decoding wins over the raw original.
			if !fv.IsZero() || !isRaw {
				b, err := marshal(fv.Interface())
				if err != nil {
					return nil, fmt.Errorf("%s: %w", key, err)
				}
				write(key, b)
				continue
			}
		}
		if raw, ok := x.extra[key]; ok {
			write(key, raw)
		}
	}
	for _, f := range si.fields {
		if done[f.name] {
			continue
		}
		fv := rv.Field(f.index)
		if fv.IsZero() {
			continue
		}
		b, err := marshal(fv.Interface())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.name, err)
		}
		write(f.name, b)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// marshal is json.Marshal without HTML escaping, so "<redacted>" stays as is.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// isArray reports whether b (after whitespace) starts a JSON array.
func isArray(b []byte) bool {
	t := bytes.TrimLeft(b, " \t\r\n")
	return len(t) > 0 && t[0] == '['
}
