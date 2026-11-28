package sentry

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// Spool record (D4), one per accepted envelope, little endian:
//
//	offset size
//	0      1    version = 1
//	1      8    project id (int64, projects.id)
//	9      8    received at, Unix milliseconds (int64)
//	17     16   envelope event_id (zero = none)
//	33     …    envelope bytes: decompressed, IP-stripped, kept items only,
//	            every item with an explicit length (Envelope.Encode)
const (
	spoolRecordVersion = 1
	spoolHeaderLen     = 33
)

// ErrBadSpoolRecord: DecodeSpoolRecord got bytes it cannot read.
var ErrBadSpoolRecord = errors.New("sentry: bad spool record")

// SpoolRecord is what the crash consumer (M3-4) reads back.
type SpoolRecord struct {
	ProjectID  int64
	ReceivedAt time.Time // millisecond precision, UTC
	EventID    string    // 32 lowercase hex, "" when the envelope had none
	Envelope   []byte    // pass to Parse
}

// EncodeSpoolRecord serializes r. EventID must be "" or 32 hex characters.
func EncodeSpoolRecord(r SpoolRecord) ([]byte, error) {
	var id [16]byte
	if r.EventID != "" {
		if len(r.EventID) != 32 {
			return nil, fmt.Errorf("sentry: event id %q is not 32 hex", r.EventID)
		}
		if _, err := hex.Decode(id[:], []byte(r.EventID)); err != nil {
			return nil, fmt.Errorf("sentry: event id %q: %w", r.EventID, err)
		}
	}
	b := make([]byte, spoolHeaderLen+len(r.Envelope))
	b[0] = spoolRecordVersion
	binary.LittleEndian.PutUint64(b[1:9], uint64(r.ProjectID))
	binary.LittleEndian.PutUint64(b[9:17], uint64(r.ReceivedAt.UnixMilli()))
	copy(b[17:33], id[:])
	copy(b[33:], r.Envelope)
	return b, nil
}

// DecodeSpoolRecord parses a record. Envelope aliases b.
func DecodeSpoolRecord(b []byte) (SpoolRecord, error) {
	if len(b) < spoolHeaderLen {
		return SpoolRecord{}, fmt.Errorf("%w: %d bytes", ErrBadSpoolRecord, len(b))
	}
	if b[0] != spoolRecordVersion {
		return SpoolRecord{}, fmt.Errorf("%w: version %d", ErrBadSpoolRecord, b[0])
	}
	r := SpoolRecord{
		ProjectID:  int64(binary.LittleEndian.Uint64(b[1:9])),
		ReceivedAt: time.UnixMilli(int64(binary.LittleEndian.Uint64(b[9:17]))).UTC(),
		Envelope:   b[33:],
	}
	var zero [16]byte
	if [16]byte(b[17:33]) != zero {
		r.EventID = hex.EncodeToString(b[17:33])
	}
	return r, nil
}
