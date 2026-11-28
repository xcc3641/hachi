// Package analytics is the /v1/batch ingest handler (D3) and the
// internal record format it writes to the analytics disk queue (D4).
//
// One HTTP batch is validated line by line with pkg/api, enriched (receive
// time, clock correction, project, batch id, device context, country) and
// appended to the queue in one atomic Append. The events (M1-2) and people
// (M1-3) consumers read the queue with Decode.
package analytics

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Version is the "v" of every Record this package writes. It changes only on
// an incompatible change; new optional fields do not bump it.
const Version = 1

// Kind is the record type. Values equal the wire "t" (ctx never reaches the
// queue: it is folded into the records after it).
type Kind string

const (
	KindTrack         Kind = "track"
	KindIdentify      Kind = "identify"
	KindPeopleSet     Kind = "people_set"
	KindPeopleSetOnce Kind = "people_set_once"
	KindPeopleUnset   Kind = "people_unset"
	KindSDKStats      Kind = "sdk_stats"
)

// Record is one validated, enriched record in the analytics queue. JSON
// encoded, one queue payload per record.
type Record struct {
	V          int    `json:"v"`           // format version, = Version
	Kind       Kind   `json:"kind"`        //
	ProjectID  int64  `json:"project_id"`  // projects.id of the ingest key
	ID         string `json:"id"`          // record UUID, lower case; idempotency key
	TS         int64  `json:"ts"`          // Unix ms, clock-corrected
	ClientTS   int64  `json:"client_ts"`   // Unix ms as the SDK sent it
	ReceivedAt int64  `json:"received_at"` // Unix ms, server receive time of the batch
	BatchID    string `json:"batch_id"`    // X-Hachi-Batch-Id, lower case

	Name       string                     `json:"name,omitempty"`        // track: event name
	DistinctID string                     `json:"distinct_id,omitempty"` // every kind but sdk_stats
	AnonID     string                     `json:"anon_id,omitempty"`     // identify: anonymous id merged into distinct_id
	SessionID  string                     `json:"session_id,omitempty"`  // track
	Props      map[string]json.RawMessage `json:"props,omitempty"`       // track, people_set(_once): values byte-for-byte, IP keys stripped
	UnsetKeys  []string                   `json:"unset_keys,omitempty"`  // people_unset
	Dropped    map[string]int64           `json:"dropped,omitempty"`     // sdk_stats: reason → count

	// Device context of the last ctx line before this record in its batch;
	// empty when there was none.
	Platform    string `json:"platform,omitempty"`
	OS          string `json:"os,omitempty"`
	OSVersion   string `json:"os_version,omitempty"`
	AppVersion  string `json:"app_version,omitempty"`
	Build       string `json:"build,omitempty"`
	DeviceModel string `json:"device_model,omitempty"`
	Locale      string `json:"locale,omitempty"`
	TZOffset    *int   `json:"tz_offset,omitempty"` // minutes east of UTC; nil = unknown (0 is meaningful)
	SDK         string `json:"sdk,omitempty"`
	Env         string `json:"env,omitempty"`

	Country string `json:"country,omitempty"` // CF-IPCountry, only for projects with geo on
	Variant string `json:"variant,omitempty"` // App variant of the ingest key (D34)
}

// ErrVersion is returned by Decode for a record whose "v" this build does
// not understand.
var ErrVersion = errors.New("analytics: unknown record version")

// Encode returns the queue payload for r: compact JSON, HTML characters not
// escaped, no trailing newline.
func Encode(r Record) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Decode parses a queue payload. Props values stay json.RawMessage, so big
// integers keep every digit. Unknown fields are ignored; a "v" other than
// Version returns ErrVersion.
func Decode(b []byte) (Record, error) {
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, fmt.Errorf("analytics: decode record: %w", err)
	}
	if r.V != Version {
		return Record{}, fmt.Errorf("%w: %d", ErrVersion, r.V)
	}
	return r, nil
}

// eventStripped are property keys removed from every record before it
// reaches the queue: client IPs (privacy rule P1) and contact fields (e-mail,
// phone), whatever an app version sends. "name" stays: events use it for
// page and step names. Compared case-insensitively, top level of props only.
var eventStripped = []string{
	"$ip", "ip", "ip_address", "$ip_address",
	"$email", "email", "$phone", "phone",
}

// peopleStripped adds the person's display name, which only profiles carry.
var peopleStripped = append(append([]string{}, eventStripped...), "$name")

// StripPersonal deletes IP-carrying and personal keys from p in place and
// reports whether it removed any; people selects the profile list. Both the
// SDK batch and the web tracker call it before a record is queued; a people
// record left empty is dropped.
func StripPersonal(p map[string]json.RawMessage, people bool) bool {
	keys := eventStripped
	if people {
		keys = peopleStripped
	}
	removed := false
	for k := range p {
		for _, s := range keys {
			if strings.EqualFold(k, s) {
				delete(p, k)
				removed = true
				break
			}
		}
	}
	return removed
}
