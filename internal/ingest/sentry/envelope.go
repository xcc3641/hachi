// Package sentry is the Sentry-compatible crash ingest endpoint:
// POST /api/{project}/envelope/ and /store/. It authenticates the DSN public
// key, decompresses, parses the envelope, keeps only event and attachment
// items (D2), strips client IP addresses (requirements P1, P3)
// and appends one record per envelope to the sentry disk queue (D4).
//
// Clean-room implementation from the public Sentry protocol documentation
// (develop.sentry.dev: Envelopes, Envelope Items, Authentication, Rate
// Limiting, Offline Caching).
package sentry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

var (
	// ErrInvalidEnvelope: the bytes are not a well-formed envelope (→ 400).
	ErrInvalidEnvelope = errors.New("sentry: invalid envelope")
	// ErrTooLarge: a size or count limit was exceeded (→ 413).
	ErrTooLarge = errors.New("sentry: envelope too large")
)

// Limits bounds what one request may carry. Zero fields take the default.
type Limits struct {
	MaxBodyBytes         int64 // request body as sent (compressed), default 20 MiB
	MaxDecompressedBytes int64 // after decompression, default 40 MiB
	MaxItems             int   // items per envelope, default 1000
	MaxItemBytes         int64 // one item payload, default 20 MiB
}

// DefaultLimits returns the production limits.
func DefaultLimits() Limits {
	return Limits{
		MaxBodyBytes:         20 << 20,
		MaxDecompressedBytes: 40 << 20,
		MaxItems:             1000,
		MaxItemBytes:         20 << 20,
	}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxBodyBytes <= 0 {
		l.MaxBodyBytes = d.MaxBodyBytes
	}
	if l.MaxDecompressedBytes <= 0 {
		l.MaxDecompressedBytes = d.MaxDecompressedBytes
	}
	if l.MaxItems <= 0 {
		l.MaxItems = d.MaxItems
	}
	if l.MaxItemBytes <= 0 {
		l.MaxItemBytes = d.MaxItemBytes
	}
	return l
}

// Envelope is a parsed envelope. Header and every Item.Payload alias the
// input of Parse; copy them if the input buffer is reused.
type Envelope struct {
	Header json.RawMessage // the header line, a JSON object
	Items  []Item
}

// Item is one envelope item.
type Item struct {
	Type           string          // item header "type"
	Filename       string          // attachment: item header "filename"
	ContentType    string          // item header "content_type"
	AttachmentType string          // attachment: item header "attachment_type"
	Header         json.RawMessage // the item header line as received
	Payload        []byte
}

// Attachment is an attachment item's metadata and bytes.
type Attachment struct {
	Filename       string
	ContentType    string
	AttachmentType string // "event.attachment" when the SDK did not say
	Data           []byte
}

type envelopeHeader struct {
	EventID string `json:"event_id"`
	DSN     string `json:"dsn"`
}

type itemHeader struct {
	Type           string          `json:"type"`
	Length         json.RawMessage `json:"length"`
	Filename       string          `json:"filename"`
	ContentType    string          `json:"content_type"`
	AttachmentType string          `json:"attachment_type"`
}

// Parse parses envelope bytes (already decompressed) with DefaultLimits.
func Parse(b []byte) (Envelope, error) { return parse(b, DefaultLimits()) }

func parse(b []byte, lim Limits) (Envelope, error) {
	lim = lim.withDefaults()
	var env Envelope
	line, pos, _ := nextLine(b, 0)
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' || !json.Valid(line) {
		return env, fmt.Errorf("%w: header is not a JSON object", ErrInvalidEnvelope)
	}
	env.Header = line
	for pos < len(b) {
		hdr, next, sawNL := nextLine(b, pos)
		if len(hdr) == 0 && sawNL {
			pos = next // tolerate an empty line where an item header is expected
			continue
		}
		if len(env.Items) >= lim.MaxItems {
			return env, fmt.Errorf("%w: more than %d items", ErrTooLarge, lim.MaxItems)
		}
		var ih itemHeader
		if len(hdr) == 0 || hdr[0] != '{' || json.Unmarshal(hdr, &ih) != nil {
			return env, fmt.Errorf("%w: item %d header is not a JSON object", ErrInvalidEnvelope, len(env.Items))
		}
		if ih.Type == "" {
			return env, fmt.Errorf("%w: item %d has no type", ErrInvalidEnvelope, len(env.Items))
		}
		pos = next
		it := Item{Type: ih.Type, Filename: ih.Filename, ContentType: ih.ContentType,
			AttachmentType: ih.AttachmentType, Header: hdr}
		n, hasLen, err := parseLength(ih.Length)
		if err != nil {
			return env, fmt.Errorf("%w: item %d: %v", ErrInvalidEnvelope, len(env.Items), err)
		}
		switch {
		case hasLen:
			if n > lim.MaxItemBytes {
				return env, fmt.Errorf("%w: item %d is %d bytes", ErrTooLarge, len(env.Items), n)
			}
			if !sawNL {
				if n > 0 {
					return env, fmt.Errorf("%w: item %d truncated", ErrInvalidEnvelope, len(env.Items))
				}
				break
			}
			if int64(len(b)-pos) < n {
				return env, fmt.Errorf("%w: item %d truncated: length %d, %d bytes left", ErrInvalidEnvelope, len(env.Items), n, len(b)-pos)
			}
			it.Payload = b[pos : pos+int(n)]
			pos += int(n)
			if pos < len(b) {
				if b[pos] != '\n' {
					return env, fmt.Errorf("%w: item %d payload not followed by newline", ErrInvalidEnvelope, len(env.Items))
				}
				pos++
			}
		case sawNL:
			p, nx, _ := nextLine(b, pos)
			if int64(len(p)) > lim.MaxItemBytes {
				return env, fmt.Errorf("%w: item %d is %d bytes", ErrTooLarge, len(env.Items), len(p))
			}
			it.Payload, pos = p, nx
		}
		if it.Payload == nil {
			it.Payload = []byte{}
		}
		env.Items = append(env.Items, it)
	}
	return env, nil
}

// nextLine returns b[from:] up to the next '\n' (exclusive), the position
// after that newline, and whether a newline was found (false = ran to EOF).
func nextLine(b []byte, from int) (line []byte, next int, sawNL bool) {
	i := bytes.IndexByte(b[from:], '\n')
	if i < 0 {
		return b[from:], len(b), false
	}
	return b[from : from+i], from + i + 1, true
}

func parseLength(raw json.RawMessage) (n int64, ok bool, err error) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false, nil
	}
	n, err = strconv.ParseInt(string(raw), 10, 64)
	if err != nil || n < 0 {
		return 0, false, fmt.Errorf("bad length %s", raw)
	}
	return n, true, nil
}

// EventID is the envelope header's event_id ("" when absent). Envelopes that
// went through the handler carry it as 32 lowercase hex.
func (e *Envelope) EventID() string {
	var h envelopeHeader
	_ = json.Unmarshal(e.Header, &h)
	return h.EventID
}

// Event returns the first event item's JSON payload.
func (e *Envelope) Event() ([]byte, bool) {
	for _, it := range e.Items {
		if it.Type == "event" {
			return it.Payload, true
		}
	}
	return nil, false
}

// Attachments returns every attachment item in envelope order.
func (e *Envelope) Attachments() []Attachment {
	var out []Attachment
	for _, it := range e.Items {
		if it.Type != "attachment" {
			continue
		}
		at := it.AttachmentType
		if at == "" {
			at = "event.attachment"
		}
		out = append(out, Attachment{Filename: it.Filename, ContentType: it.ContentType, AttachmentType: at, Data: it.Payload})
	}
	return out
}

// Encode serializes the envelope. Every item header gets an explicit
// "length" equal to its payload, so binary payloads round-trip; all other
// header attributes are kept as received.
func (e *Envelope) Encode() []byte {
	size := len(e.Header) + 1
	for _, it := range e.Items {
		size += len(it.Header) + 32 + len(it.Payload)
	}
	buf := make([]byte, 0, size)
	buf = append(buf, e.Header...)
	buf = append(buf, '\n')
	for _, it := range e.Items {
		buf = append(buf, itemHeaderWithLength(it)...)
		buf = append(buf, '\n')
		buf = append(buf, it.Payload...)
		buf = append(buf, '\n')
	}
	return buf
}

func itemHeaderWithLength(it Item) []byte {
	length := json.RawMessage(strconv.Itoa(len(it.Payload)))
	ms, err := parseObject(it.Header)
	if err != nil {
		// Only items built by hand can get here; emit a minimal header.
		t, _ := json.Marshal(it.Type)
		return []byte(`{"type":` + string(t) + `,"length":` + string(length) + `}`)
	}
	ms = setMember(ms, "length", length)
	return writeObject(ms)
}
