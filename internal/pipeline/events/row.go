// Package events is the analytics events consumer (architecture §4 step 6):
// it reads the `analytics` disk queue as consumer "events", maps every track
// record to a ClickHouse `events` row, inserts in batches (1000 records or
// 1 s) and advances its checkpoint only after the insert succeeded. Other
// record kinds belong to the people consumer and are skipped.
//
// Delivery is at least once: a replay re-inserts rows that are identical
// (event_id, ts and received_at all come from the queued record), and the
// ReplacingMergeTree collapses them.
package events

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/store/ch"
)

// ErrNotTrack is returned by ToRow for records that are not events.
var ErrNotTrack = errors.New("events: not a track record")

// maxTZOffset bounds tz_offset (minutes). The column is Int16; anything past
// a day is not a real offset and is stored as unknown (NULL).
const maxTZOffset = 24 * 60

// ToRow maps a track record to its `events` row. It is a pure function of r,
// so replaying a record yields the same row (same event_id, ts, received_at).
//
// Props stay as the SDK sent them: every value is copied byte for byte
// (compacted only), so big integers keep all digits; keys are sorted.
// Environment comes from the record's env, ImportSource is "" (live SDK).
func ToRow(r analytics.Record) (ch.EventRow, error) {
	if r.Kind != analytics.KindTrack {
		return ch.EventRow{}, fmt.Errorf("%w: %q", ErrNotTrack, r.Kind)
	}
	if r.ProjectID <= 0 {
		return ch.EventRow{}, fmt.Errorf("events: project_id %d", r.ProjectID)
	}
	if _, err := uuid.Parse(r.ID); err != nil {
		return ch.EventRow{}, fmt.Errorf("events: id is not a UUID")
	}
	if r.Name == "" {
		return ch.EventRow{}, fmt.Errorf("events: empty name")
	}
	props, err := encodeProps(r.Props)
	if err != nil {
		return ch.EventRow{}, err
	}
	var tz *int
	if r.TZOffset != nil && *r.TZOffset >= -maxTZOffset && *r.TZOffset <= maxTZOffset {
		v := *r.TZOffset
		tz = &v
	}
	return ch.EventRow{
		ProjectID:   r.ProjectID,
		EventID:     r.ID,
		TS:          time.UnixMilli(r.TS).UTC(),
		ClientTS:    time.UnixMilli(r.ClientTS).UTC(),
		ReceivedAt:  time.UnixMilli(r.ReceivedAt).UTC(),
		Name:        r.Name,
		DistinctID:  r.DistinctID,
		SessionID:   r.SessionID,
		Platform:    r.Platform,
		OS:          r.OS,
		OSVersion:   r.OSVersion,
		AppVersion:  r.AppVersion,
		Build:       r.Build,
		DeviceModel: r.DeviceModel,
		Locale:      r.Locale,
		Environment: r.Env,
		Country:     r.Country,
		Variant:     r.Variant,
		TZOffset:    tz,
		SDK:         r.SDK,
		Props:       props,
	}, nil
}

// encodeProps writes p as a JSON object with sorted keys and the values'
// own bytes. "" for no properties (InsertEvents stores {}). An invalid value
// is an error; the message names neither the key nor the value.
func encodeProps(p map[string]json.RawMessage) (string, error) {
	if len(p) == 0 {
		return "", nil
	}
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := enc.Encode(k); err != nil {
			return "", fmt.Errorf("events: props key: %w", err)
		}
		buf.Truncate(buf.Len() - 1) // Encode's newline
		buf.WriteByte(':')
		v := p[k]
		if len(bytes.TrimSpace(v)) == 0 {
			return "", fmt.Errorf("events: props: empty value")
		}
		if err := json.Compact(&buf, v); err != nil {
			return "", fmt.Errorf("events: props: invalid value")
		}
	}
	buf.WriteByte('}')
	return buf.String(), nil
}
