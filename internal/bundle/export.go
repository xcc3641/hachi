package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/pkg/api"
)

// ExportOptions configure `hachi admin export bundle`.
type ExportOptions struct {
	CH      driver.Conn
	PG      *pgxpool.Pool
	Slug    string
	Filter  Filter
	Out     string // bundle path; its directory holds the temporary entries
	Aliases bool   // include the project's Postgres aliases
	Hachi   string // git sha for the manifest
	Log     *slog.Logger
	Now     func() time.Time
}

// ExportReport is the written manifest plus file facts.
type ExportReport struct {
	Path       string   `json:"path"`
	Bytes      int64    `json:"bytes"`
	DurationMs int64    `json:"duration_ms"`
	Manifest   Manifest `json:"manifest"`
}

// readQuerySettings: rows leave ClickHouse at two threads (an export runs
// next to the live instance), JSON numbers stay numbers.
func readCtx(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_threads": 2,
		"output_format_json_quote_64bit_integers": 0,
		"output_format_json_quote_64bit_floats":   0,
		"output_format_json_quote_decimals":       0,
	}))
}

// Time bounds are bound as Unix ms: the driver sends a time.Time parameter
// in whole seconds, which would cut off the last millisecond-precision row.
const (
	tsAtLeast = "ts >= fromUnixTimestamp64Milli(toInt64(?), 'UTC')"
	tsBefore  = "ts < fromUnixTimestamp64Milli(toInt64(?), 'UTC')"
)

// where builds the events condition of a filter for project.
func (f Filter) where(project int64) (string, []any, error) {
	from, to, err := f.Check()
	if err != nil {
		return "", nil, err
	}
	conds := []string{"project_id = ?"}
	args := []any{project}
	if !from.IsZero() {
		conds, args = append(conds, tsAtLeast), append(args, from.UnixMilli())
	}
	if !to.IsZero() {
		conds, args = append(conds, tsBefore), append(args, to.UnixMilli())
	}
	if v, ok := f.importSourceValue(); ok {
		conds, args = append(conds, "import_source = ?"), append(args, v)
	}
	switch f.Source {
	case api.SourceWeb:
		conds = append(conds, "platform = 'web'")
	case api.SourceApp:
		conds = append(conds, "platform != 'web'")
	}
	return strings.Join(conds, " AND "), args, nil
}

// optionalColumns are events columns an older instance may lack, with what
// to read instead.
var optionalColumns = map[string]string{"variant": "''"}

// Export writes one project's events (FINAL: one row per event) and aliases
// to o.Out.
func Export(ctx context.Context, o ExportOptions) (*ExportReport, error) {
	start := time.Now()
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	var pid int64
	if err := o.PG.QueryRow(ctx, `SELECT id FROM projects WHERE slug = $1`, o.Slug).Scan(&pid); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("bundle: no project with slug %q", o.Slug)
		}
		return nil, err
	}
	where, args, err := o.Filter.where(pid)
	if err != nil {
		return nil, err
	}
	cols, err := eventSelect(ctx, o.CH)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(o.Out)
	ev, err := newEntryWriter(dir)
	if err != nil {
		return nil, err
	}
	defer ev.discard()
	al, err := newEntryWriter(dir)
	if err != nil {
		return nil, err
	}
	defer al.discard()

	m := Manifest{Format: Format, Version: Version, CreatedAt: o.Now().UTC().Format(time.RFC3339), Hachi: o.Hachi,
		Project: Project{Slug: o.Slug, ID: pid}, Filter: o.Filter,
		Sources: map[api.Source]int64{}, ImportSources: map[string]int64{}}
	weeks := weekTally{}
	var minTS, maxTS time.Time
	rows, err := o.CH.Query(readCtx(ctx), `SELECT `+cols+` FROM events FINAL WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("bundle: read events: %w", err)
	}
	for rows.Next() {
		var l EventLine
		var ts, cts, rts time.Time
		var tz *int16
		var props string
		if err := rows.Scan(&l.EventID, &ts, &cts, &rts, &l.Name, &l.DistinctID, &l.SessionID, &l.Platform, &l.OS, &l.OSVersion,
			&l.AppVersion, &l.Build, &l.DeviceModel, &l.Locale, &l.Environment, &l.Country, &tz, &l.SDK, &props,
			&l.ImportSource, &l.Variant); err != nil {
			rows.Close()
			return nil, fmt.Errorf("bundle: read events: %w", err)
		}
		l.TS, l.ClientTS, l.ReceivedAt = ts.UnixMilli(), cts.UnixMilli(), rts.UnixMilli()
		if tz != nil {
			v := int(*tz)
			l.TZOffset = &v
		}
		if props != "" && props != "{}" {
			l.Props = json.RawMessage(props)
		}
		if err := ev.write(&l); err != nil {
			rows.Close()
			return nil, err
		}
		weeks[WeekOf(ts)]++
		m.Sources[api.SourceOfPlatform(l.Platform)]++
		m.ImportSources[l.ImportSource]++
		if minTS.IsZero() || ts.Before(minTS) {
			minTS = ts
		}
		if ts.After(maxTS) {
			maxTS = ts
		}
		if ev.rows%200000 == 0 {
			o.Log.Info("export", "rows", ev.rows)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bundle: read events: %w", err)
	}
	// The stream and a count of the same condition must agree (a merge
	// between the two only collapses rows FINAL already collapsed).
	var n uint64
	if err := o.CH.QueryRow(readCtx(ctx), `SELECT count() FROM events FINAL WHERE `+where, args...).Scan(&n); err != nil {
		return nil, fmt.Errorf("bundle: count events: %w", err)
	}
	if int64(n) != ev.rows {
		return nil, fmt.Errorf("bundle: read %d events, count says %d; nothing written", ev.rows, n)
	}

	if o.Aliases {
		arows, err := o.PG.Query(ctx, `SELECT anon_id, distinct_id, ts, record_id::text FROM aliases WHERE project_id = $1 ORDER BY anon_id`, pid)
		if err != nil {
			return nil, fmt.Errorf("bundle: read aliases: %w", err)
		}
		for arows.Next() {
			var a AliasLine
			var ts time.Time
			if err := arows.Scan(&a.AnonID, &a.DistinctID, &ts, &a.RecordID); err != nil {
				arows.Close()
				return nil, fmt.Errorf("bundle: read aliases: %w", err)
			}
			a.TS = ts.UnixMicro()
			if err := al.write(&a); err != nil {
				arows.Close()
				return nil, err
			}
		}
		arows.Close()
		if err := arows.Err(); err != nil {
			return nil, fmt.Errorf("bundle: read aliases: %w", err)
		}
	}

	if m.Events, err = ev.finish(EventsName); err != nil {
		return nil, err
	}
	if m.Aliases, err = al.finish(AliasesName); err != nil {
		return nil, err
	}
	m.Weeks = weeks.list()
	if !minTS.IsZero() {
		m.MinTS, m.MaxTS = minTS.UTC().Format(time.RFC3339Nano), maxTS.UTC().Format(time.RFC3339Nano)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := writeTar(o.Out, &m, ev, al); err != nil {
		return nil, fmt.Errorf("bundle: write %s: %w", o.Out, err)
	}
	b, err := Open(o.Out)
	if err != nil {
		return nil, err
	}
	return &ExportReport{Path: o.Out, Bytes: b.Size, DurationMs: time.Since(start).Milliseconds(), Manifest: m}, nil
}

// eventSelect is the SELECT list in EventLine scan order.
func eventSelect(ctx context.Context, conn driver.Conn) (string, error) {
	rows, err := conn.Query(ctx, `SELECT name FROM system.columns WHERE database = currentDatabase() AND table = 'events'`)
	if err != nil {
		return "", fmt.Errorf("bundle: events columns: %w", err)
	}
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return "", err
		}
		have[n] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	want := []string{"toString(event_id)", "ts", "client_ts", "received_at", "name", "distinct_id", "session_id", "platform", "os",
		"os_version", "app_version", "build", "device_model", "locale", "environment", "country", "tz_offset", "sdk",
		"toJSONString(props)", "import_source", "variant"}
	for i, c := range want {
		if strings.Contains(c, "(") {
			continue
		}
		if !have[c] {
			def, ok := optionalColumns[c]
			if !ok {
				return "", fmt.Errorf("bundle: events has no column %s", c)
			}
			want[i] = def + " AS " + c
		}
	}
	return strings.Join(want, ", "), nil
}
