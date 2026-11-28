package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

// --- /v1/batch request headers and limits (D3) ---

const (
	HeaderHachi         = "X-Hachi"          // "1" on every origin response
	HeaderBatchID       = "X-Hachi-Batch-Id" // segment UUID
	HeaderSentAt        = "X-Hachi-Sent-At"  // send time, Unix ms
	HeaderRetryAfter    = "Retry-After"      // seconds
	ContentTypeNDJSON   = "application/x-ndjson"
	ContentTypeJSON     = "application/json"
	HachiHeaderValue    = "1"
	AuthorizationPrefix = "Bearer "
)

const (
	MaxBatchLines        = 2000            // lines per batch; more → 413 too_large
	MaxBatchCompressed   = 1 << 20         // bytes on the wire; more → 413
	MaxBatchDecompressed = 8 << 20         // bytes after gunzip; more → 413
	MaxLineBytes         = 64 << 10        // one line; more → that record rejected too_large
	MaxNameRunes         = 128             // track n, in Unicode code points
	MaxProps             = 255             // keys in p
	MaxPropsBytes        = 32 << 10        // PropsSize(p)
	MaxRecordAgeMs       = 31 * 86_400_000 // ts older than now−31 d → bad_timestamp
	MaxRecordFutureMs    = 86_400_000      // ts newer than now+1 d → bad_timestamp
	SkewThresholdMs      = 10 * 60_000     // |skew| below this is not corrected
)

// RecordType is the "t" of a batch line.
type RecordType string

const (
	RecordCtx           RecordType = "ctx"
	RecordTrack         RecordType = "track"
	RecordIdentify      RecordType = "identify"
	RecordPeopleSet     RecordType = "people_set"
	RecordPeopleSetOnce RecordType = "people_set_once"
	RecordPeopleUnset   RecordType = "people_unset"
	RecordSDKStats      RecordType = "sdk_stats"
)

// Valid reports whether t is a known record type.
func (t RecordType) Valid() bool {
	switch t {
	case RecordCtx, RecordTrack, RecordIdentify, RecordPeopleSet, RecordPeopleSetOnce, RecordPeopleUnset, RecordSDKStats:
		return true
	}
	return false
}

// DeviceContext is the payload of a ctx record. It applies to every record
// after it in the same batch until the next ctx.
type DeviceContext struct {
	Platform    string `json:"platform,omitempty"` // ios | android
	OS          string `json:"os,omitempty"`
	OSVersion   string `json:"os_version,omitempty"`
	AppVersion  string `json:"app_version,omitempty"`
	Build       string `json:"build,omitempty"`
	DeviceModel string `json:"device_model,omitempty"`
	Locale      string `json:"locale,omitempty"`
	TZOffset    *int   `json:"tz_offset,omitempty"` // minutes east of UTC; pointer because 0 is meaningful
	SDK         string `json:"sdk,omitempty"`       // e.g. "hachi_flutter/0.1.0"
	Env         string `json:"env,omitempty"`       // production | staging | debug
}

// Record is one NDJSON line of /v1/batch. It is a flat union: which fields
// apply depends on T (see docs/wire.md). Unknown fields are ignored.
//
// Property values are kept as json.RawMessage so the server stores them
// byte-for-byte: no float64 rounding of big integers, no re-typing, and keys
// stay addressable for counting and enrichment.
type Record struct {
	T RecordType `json:"t"`

	ID string `json:"id,omitempty"` // UUID; every type except ctx
	TS int64  `json:"ts,omitempty"` // Unix ms; every type except ctx

	N string                     `json:"n,omitempty"` // track: event name
	D string                     `json:"d,omitempty"` // track, identify, people_*: distinct_id
	S string                     `json:"s,omitempty"` // track: session_id
	A string                     `json:"a,omitempty"` // identify: anonymous id being merged into d
	P map[string]json.RawMessage `json:"p,omitempty"` // track, people_set, people_set_once
	K []string                   `json:"k,omitempty"` // people_unset: keys to delete

	Dropped map[string]int64 `json:"dropped,omitempty"` // sdk_stats: reason → count

	DeviceContext // ctx
}

// SDK drop reasons used as keys of Record.Dropped. The server stores any key;
// these are the ones hachi_flutter sends.
const (
	DropExpired      = "expired"       // segment older than 14 days deleted
	DropOverCapacity = "over_capacity" // oldest segment deleted, queue over 5 MB
	DropDeadLetter   = "dead_letter"   // dead-letter segment deleted (over 20)
	DropCorruptLine  = "corrupt_line"  // unreadable line skipped while sealing / sending
	DropTruncated    = "truncated"     // name or props truncated to the limits (record kept)
	DropStateReset   = "state_reset"   // state.json unreadable, new anonymous id
)

// RejectReason is the stable per-record rejection enum of BatchResponse.
type RejectReason string

const (
	RejectInvalidJSON  RejectReason = "invalid_json"   // not a JSON object, or a field has the wrong JSON type
	RejectUnknownType  RejectReason = "unknown_type"   // t is not one of RecordType
	RejectMissingField RejectReason = "missing_field"  // a required field is absent or empty
	RejectNameTooLong  RejectReason = "name_too_long"  // n over MaxNameRunes
	RejectTooLarge     RejectReason = "too_large"      // line over MaxLineBytes or p over MaxPropsBytes
	RejectTooManyProps RejectReason = "too_many_props" // p over MaxProps keys
	RejectBadTimestamp RejectReason = "bad_timestamp"  // ts outside [now−31 d, now+1 d]
	RejectBadID        RejectReason = "bad_id"         // id is not a UUID
)

// Rejection is one rejected line.
type Rejection struct {
	ID     string       `json:"id,omitempty"` // record id, when it could be read
	Line   int          `json:"line"`         // 1-based line number in the decompressed body
	Reason RejectReason `json:"reason"`
}

// BatchResponse is the 200 body of /v1/batch, also when some lines were
// rejected. accepted + len(rejected) = number of non-blank lines.
type BatchResponse struct {
	Accepted int         `json:"accepted"`
	Rejected []Rejection `json:"rejected"`
}

var errNotObject = errors.New("api: batch line is not a JSON object")

// DecodeLine decodes one NDJSON line. Unknown fields are ignored. It does not
// validate; use ValidateRecord (or ValidateLine for both).
func DecodeLine(line []byte) (Record, error) {
	var r Record
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return r, errNotObject
	}
	err := json.Unmarshal(line, &r)
	return r, err
}

// EncodeLine encodes r as one compact JSON line without the trailing newline.
// HTML characters are not escaped, so sizes match what other JSON encoders
// (Dart's jsonEncode) produce.
func EncodeLine(r Record) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// EncodeBatch encodes records as an NDJSON body (one line each, "\n"-terminated).
func EncodeBatch(records []Record) ([]byte, error) {
	var buf bytes.Buffer
	for _, r := range records {
		b, err := EncodeLine(r)
		if err != nil {
			return nil, err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// PropsSize is the size MaxPropsBytes is checked against: the compact JSON
// encoding of p without HTML escaping. Raw values count as sent (compacted).
func PropsSize(p map[string]json.RawMessage) int {
	if p == nil {
		return 0
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return MaxPropsBytes + 1 // invalid raw value: treat as too large
	}
	return buf.Len() - 1 // trailing newline
}

// ValidateLine is the server's per-line check: size, decode, then
// ValidateRecord. ok is true when the record is accepted. r is returned even
// on rejection so the caller can report r.ID. Blank lines must be skipped by
// the caller before calling this.
func ValidateLine(line []byte, nowMs int64) (r Record, reason RejectReason, ok bool) {
	if len(line) > MaxLineBytes {
		r, _ = DecodeLine(line) // best effort, for the id
		return r, RejectTooLarge, false
	}
	r, err := DecodeLine(line)
	if err != nil {
		return r, RejectInvalidJSON, false
	}
	reason, ok = ValidateRecord(&r, nowMs)
	return r, reason, ok
}

// ValidateRecord checks a decoded record. It is pure. r.TS must already be
// clock-corrected (see ClockCorrection). Checks run in a fixed order, so a
// record breaking several rules always gets the same reason:
// type → required fields → id → timestamp → name → props count → props size.
func ValidateRecord(r *Record, nowMs int64) (RejectReason, bool) {
	if r.T == "" {
		return RejectMissingField, false
	}
	if !r.T.Valid() {
		return RejectUnknownType, false
	}
	if r.T == RecordCtx {
		return "", true
	}
	if r.ID == "" || r.TS == 0 {
		return RejectMissingField, false
	}
	switch r.T {
	case RecordTrack:
		if r.N == "" || r.D == "" {
			return RejectMissingField, false
		}
	case RecordIdentify:
		if r.D == "" || r.A == "" {
			return RejectMissingField, false
		}
	case RecordPeopleSet, RecordPeopleSetOnce:
		if r.D == "" || len(r.P) == 0 {
			return RejectMissingField, false
		}
	case RecordPeopleUnset:
		if r.D == "" || len(r.K) == 0 {
			return RejectMissingField, false
		}
	case RecordSDKStats:
		if len(r.Dropped) == 0 {
			return RejectMissingField, false
		}
	}
	if !IsUUID(r.ID) {
		return RejectBadID, false
	}
	if r.TS < nowMs-MaxRecordAgeMs || r.TS > nowMs+MaxRecordFutureMs {
		return RejectBadTimestamp, false
	}
	if r.T == RecordTrack && utf8.RuneCountInString(r.N) > MaxNameRunes {
		return RejectNameTooLong, false
	}
	if len(r.P) > MaxProps {
		return RejectTooManyProps, false
	}
	if PropsSize(r.P) > MaxPropsBytes {
		return RejectTooLarge, false
	}
	return "", true
}

// ClockCorrection returns the ms to add to every ts of a batch (D3):
// skew = received − sentAt; |skew| < 10 min → 0; otherwise skew rounded to
// the nearest minute. sentAtMs ≤ 0 (header missing) → 0.
func ClockCorrection(receivedMs, sentAtMs int64) int64 {
	if sentAtMs <= 0 {
		return 0
	}
	skew := receivedMs - sentAtMs
	if skew > -SkewThresholdMs && skew < SkewThresholdMs {
		return 0
	}
	const minute = 60_000
	if skew >= 0 {
		return (skew + minute/2) / minute * minute
	}
	return -((-skew + minute/2) / minute * minute)
}

// IsUUID reports whether s is a UUID in 8-4-4-4-12 hex form (any case).
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !isHex(c) {
				return false
			}
		}
	}
	return true
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}
