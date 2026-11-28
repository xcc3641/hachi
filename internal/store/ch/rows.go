package ch

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Write primitives. Other packages never spell out INSERT column lists: they
// fill these rows and call Insert*. All inserts are synchronous native-protocol
// batches (async_insert off), one part per call, so callers should batch
// (the events consumer: 1 s or 1000 rows).

// EventRow is one row of `events`. Times are stored with millisecond
// precision in UTC.
type EventRow struct {
	ProjectID  int64
	EventID    string    // UUID text
	TS         time.Time // corrected event time
	ClientTS   time.Time // as sent by the SDK; equal to TS when not corrected
	ReceivedAt time.Time // ReplacingMergeTree version: the newest delivery wins

	Name       string
	DistinctID string
	SessionID  string

	// Promoted device context (api.DeviceContext); "" when absent.
	Platform    string
	OS          string
	OSVersion   string
	AppVersion  string
	Build       string
	DeviceModel string
	Locale      string
	Environment string
	Country     string
	TZOffset    *int // minutes east of UTC; nil when the batch had no ctx
	SDK         string

	// Props is the event's property object as JSON text ("" or "{}" = none).
	Props string
	// ImportSource is "" for live SDK events, "mixpanel" for history imports.
	ImportSource string
	// Variant is the App variant (D34), "" for none.
	Variant string
}

const eventColumns = `project_id, event_id, ts, client_ts, received_at, name, distinct_id, session_id,
platform, os, os_version, app_version, build, device_model, locale, environment, country, tz_offset, sdk,
props, import_source, variant`

// InsertEvents writes rows to `events` in one batch. Re-inserting an event_id
// is harmless: ReplacingMergeTree collapses it on merge (until then
// the duplicate is visible; queries account for it).
func InsertEvents(ctx context.Context, conn driver.Conn, rows []EventRow) error {
	if len(rows) == 0 {
		return nil
	}
	b, err := conn.PrepareBatch(syncInsert(ctx), "INSERT INTO events ("+eventColumns+")")
	if err != nil {
		return fmt.Errorf("ch: insert events: %w", err)
	}
	defer func() { _ = b.Abort() }()
	for i := range rows {
		r := &rows[i]
		var tz *int16
		if r.TZOffset != nil {
			v := int16(*r.TZOffset)
			tz = &v
		}
		if err := b.Append(r.ProjectID, r.EventID, r.TS, orTS(r.ClientTS, r.TS), r.ReceivedAt, r.Name, r.DistinctID, r.SessionID,
			r.Platform, r.OS, r.OSVersion, r.AppVersion, r.Build, r.DeviceModel, r.Locale, r.Environment, r.Country, tz, r.SDK,
			propsValue(r.Props), r.ImportSource, r.Variant); err != nil {
			return fmt.Errorf("ch: insert events: row %d (%s): %w", i, r.EventID, err)
		}
	}
	if err := b.Send(); err != nil {
		return fmt.Errorf("ch: insert events: %w", err)
	}
	return nil
}

// ProfileRow is one row of `profiles`, the ClickHouse projection of a
// Postgres profile. Write the whole row on every change; the newest
// UpdatedAt wins.
type ProfileRow struct {
	ProjectID  int64
	DistinctID string
	Props      string // JSON object text
	FirstSeen  time.Time
	LastSeen   time.Time
	IsDeleted  bool
	UpdatedAt  time.Time
}

// InsertProfiles writes rows to `profiles` in one batch.
func InsertProfiles(ctx context.Context, conn driver.Conn, rows []ProfileRow) error {
	if len(rows) == 0 {
		return nil
	}
	b, err := conn.PrepareBatch(syncInsert(ctx), "INSERT INTO profiles (project_id, distinct_id, props, first_seen, last_seen, is_deleted, updated_at)")
	if err != nil {
		return fmt.Errorf("ch: insert profiles: %w", err)
	}
	defer func() { _ = b.Abort() }()
	for i := range rows {
		r := &rows[i]
		del := uint8(0)
		if r.IsDeleted {
			del = 1
		}
		if err := b.Append(r.ProjectID, r.DistinctID, propsValue(r.Props), r.FirstSeen, r.LastSeen, del, r.UpdatedAt); err != nil {
			return fmt.Errorf("ch: insert profiles: row %d: %w", i, err)
		}
	}
	if err := b.Send(); err != nil {
		return fmt.Errorf("ch: insert profiles: %w", err)
	}
	return nil
}

// AliasRow maps an anonymous id to the person it was identified as
// (single hop). dict_alias picks the row with the newest UpdatedAt.
type AliasRow struct {
	ProjectID  int64
	AnonID     string
	DistinctID string
	UpdatedAt  time.Time
}

// InsertAliases writes rows to `aliases` in one batch. dict_alias sees them
// within its refresh interval (≤ 60 s) or after ReloadAliases.
func InsertAliases(ctx context.Context, conn driver.Conn, rows []AliasRow) error {
	if len(rows) == 0 {
		return nil
	}
	b, err := conn.PrepareBatch(syncInsert(ctx), "INSERT INTO aliases (project_id, anon_id, distinct_id, updated_at)")
	if err != nil {
		return fmt.Errorf("ch: insert aliases: %w", err)
	}
	defer func() { _ = b.Abort() }()
	for i := range rows {
		r := &rows[i]
		if err := b.Append(r.ProjectID, r.AnonID, r.DistinctID, r.UpdatedAt); err != nil {
			return fmt.Errorf("ch: insert aliases: row %d: %w", i, err)
		}
	}
	if err := b.Send(); err != nil {
		return fmt.Errorf("ch: insert aliases: %w", err)
	}
	return nil
}

// ReloadAliases makes dict_alias pick up new aliases now instead of within
// 60 s. Only for tests and admin tools; it reloads this database's dictionary
// only.
func ReloadAliases(ctx context.Context, conn driver.Conn) error {
	for _, d := range []string{"dict_alias", "dict_alias_key"} {
		if err := conn.Exec(ctx, "SYSTEM RELOAD DICTIONARY "+d); err != nil {
			return fmt.Errorf("ch: reload %s: %w", d, err)
		}
	}
	return nil
}

// syncInsert: one part per call (async inserts are on in the server profile),
// and JSON props keep strings as strings — without the two infer settings
// "2026-11-27" would be stored as a Date and miss props.k.:String filters.
func syncInsert(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"async_insert":                     0,
		"input_format_try_infer_dates":     0,
		"input_format_try_infer_datetimes": 0,
	}))
}

func orTS(t, def time.Time) time.Time {
	if t.IsZero() {
		return def
	}
	return t
}

// propsValue converts JSON object text to what the JSON props column takes.
func propsValue(p string) any {
	if strings.TrimSpace(p) == "" {
		return "{}"
	}
	return fixNumbers(p)
}

// fixNumbers quotes JSON numbers ClickHouse's JSON type cannot hold (integers
// outside Int64/UInt64, floats outside float64): one such value would fail the
// whole INSERT. They are kept as strings with the original digits. The common
// case (nothing to fix) returns p without allocating.
func fixNumbers(p string) string {
	var out []byte
	last := 0
	for i := 0; i < len(p); {
		c := p[i]
		switch {
		case c == '"':
			i++
			for i < len(p) {
				if p[i] == '\\' {
					i += 2
					continue
				}
				i++
				if p[i-1] == '"' {
					break
				}
			}
		case c == '-' || (c >= '0' && c <= '9'):
			j := i + 1
			for j < len(p) && strings.IndexByte("0123456789.eE+-", p[j]) >= 0 {
				j++
			}
			if !numberFits(p[i:j]) {
				out = append(out, p[last:i]...)
				out = strconv.AppendQuote(out, p[i:j])
				last = j
			}
			i = j
		default:
			i++
		}
	}
	if out == nil {
		return p
	}
	return string(append(out, p[last:]...))
}

func numberFits(n string) bool {
	if strings.ContainsAny(n, ".eE") {
		f, err := strconv.ParseFloat(n, 64)
		return err == nil && !math.IsInf(f, 0)
	}
	if _, err := strconv.ParseInt(n, 10, 64); err == nil {
		return true
	}
	_, err := strconv.ParseUint(n, 10, 64)
	return err == nil
}
