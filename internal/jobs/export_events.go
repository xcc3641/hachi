package jobs

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"
)

// Events export: one Parquet file per Tokyo day,
// <dir>/events/raw_YYYY-MM-DD.parquet, all projects in one file, columns
// aligned with the lake's Mixpanel raw files plus event_id, session_id,
// platform, app_version. Rows: deduplicated by event_id, Mixpanel history
// imports excluded, ordered by (time, event_id).

// Waiter is ch.Ready (Wait until ClickHouse migrations are applied).
type Waiter interface {
	Wait(ctx context.Context) error
}

// Export defaults.
const (
	DefaultExportDays     = 3
	DefaultRowGroupRows   = 65536
	DefaultShardRows      = 200_000
	DefaultQueryTimeout   = 5 * time.Minute
	DefaultQueryMaxMemory = int64(1 << 30)
)

// EventsOptions configure the events exporter.
type EventsOptions struct {
	CH    driver.Conn
	PG    *pgxpool.Pool // project names
	Ready Waiter        // nil: do not wait
	Log   *slog.Logger
	// Dir is the events directory (<export root>/events).
	Dir string
	// Days is the rewrite window of a scheduled run (DefaultExportDays).
	Days int
	// Today also exports the still-open current Tokyo day (partial).
	Today bool
	// RowGroupRows caps a Parquet row group (memory ∝ this).
	RowGroupRows int
	// ShardRows: a day is read in time slices of about this many rows each, so
	// the ClickHouse sort per query stays small.
	ShardRows int
	// QueryTimeout is max_execution_time per ClickHouse query.
	QueryTimeout time.Duration
	// MaxMemory is max_memory_usage per ClickHouse query.
	MaxMemory int64
	Now       func() time.Time
}

// EventsExporter writes the events files.
type EventsExporter struct{ o EventsOptions }

// NewEventsExporter fills defaults.
func NewEventsExporter(o EventsOptions) *EventsExporter {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Days <= 0 {
		o.Days = DefaultExportDays
	}
	if o.RowGroupRows <= 0 {
		o.RowGroupRows = DefaultRowGroupRows
	}
	if o.ShardRows <= 0 {
		o.ShardRows = DefaultShardRows
	}
	if o.QueryTimeout <= 0 {
		o.QueryTimeout = DefaultQueryTimeout
	}
	if o.MaxMemory <= 0 {
		o.MaxMemory = DefaultQueryMaxMemory
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &EventsExporter{o: o}
}

// FileResult is one written file (job cursor, manifest, CLI output).
type FileResult struct {
	Day         string `json:"day,omitempty"`
	File        string `json:"file"`
	Rows        int64  `json:"rows"`
	Bytes       int64  `json:"bytes"`
	DurationMs  int64  `json:"duration_ms"`
	Shards      int    `json:"shards,omitempty"`
	GeneratedMs int64  `json:"generated_ms"`
}

// Run is the events-export job: rewrite the recent window, record the
// results as the job cursor.
func (x *EventsExporter) Run(ctx context.Context) error {
	days := RecentDays(x.o.Now(), x.o.Days, x.o.Today)
	res, err := x.Export(ctx, days)
	_ = SetCursor(ctx, map[string]any{"files": res})
	return err
}

// Sweep removes temporary files left by a killed run (Job.Startup).
func (x *EventsExporter) Sweep(ctx context.Context) error {
	n, err := sweepTemp(x.o.Dir)
	if n > 0 {
		x.o.Log.Info("export: removed leftover temporary files", "dir", x.o.Dir, "n", n)
	}
	return err
}

// Export rewrites the files of days, then the manifest. It stops at the first
// failing day; files already written stay (each is complete).
func (x *EventsExporter) Export(ctx context.Context, days []Day) ([]FileResult, error) {
	if x.o.Ready != nil {
		if err := x.o.Ready.Wait(ctx); err != nil {
			return nil, fmt.Errorf("export: clickhouse not ready: %w", err)
		}
	}
	if err := x.Sweep(ctx); err != nil {
		return nil, err
	}
	names, err := projectNames(ctx, x.o.PG)
	if err != nil {
		return nil, err
	}
	var out []FileResult
	for _, d := range days {
		r, err := x.ExportDay(ctx, d, names)
		if err != nil {
			if len(out) > 0 {
				_ = updateManifest(x.o.Dir, out, x.o.Now())
			}
			return out, fmt.Errorf("export %s: %w", d, err)
		}
		x.o.Log.Info("export: wrote", "file", r.File, "rows", r.Rows, "bytes", r.Bytes, "duration_ms", r.DurationMs, "shards", r.Shards)
		out = append(out, r)
	}
	if err := updateManifest(x.o.Dir, out, x.o.Now()); err != nil {
		return out, err
	}
	return out, nil
}

// eventRow is the Parquet schema. Pointers make every column OPTIONAL,
// exactly like the pyarrow-written Mixpanel files; we never write a null.
type eventRow struct {
	Date        *int32  `parquet:"date,date"`
	Time        *int64  `parquet:"time,timestamp(millisecond)"`
	ProjectID   *int64  `parquet:"project_id"`
	ProjectName *string `parquet:"project_name"`
	DistinctID  *string `parquet:"distinct_id"`
	EventName   *string `parquet:"event_name"`
	Properties  *string `parquet:"properties"`
	EventID     *string `parquet:"event_id"`
	SessionID   *string `parquet:"session_id"`
	Platform    *string `parquet:"platform"`
	AppVersion  *string `parquet:"app_version"`
}

// eventVals backs one eventRow: one allocation per row instead of eleven.
type eventVals struct {
	date                                                    int32
	time, projectID                                         int64
	projectName, distinctID, name, props, id, session, plat string
	appVersion                                              string
}

func (v *eventVals) row() eventRow {
	return eventRow{&v.date, &v.time, &v.projectID, &v.projectName, &v.distinctID, &v.name, &v.props,
		&v.id, &v.session, &v.plat, &v.appVersion}
}

// liveOnly is the export filter: Mixpanel and Umami history imports are
// already in the lake as the original files.
const liveOnly = "import_source NOT IN ('mixpanel', 'umami')"

const dayBounds = "ts >= fromUnixTimestamp64Milli({from:Int64}, 'UTC') AND ts < fromUnixTimestamp64Milli({to:Int64}, 'UTC')"

// ExportDay rewrites one day's file. names maps project_id → name.
func (x *EventsExporter) ExportDay(ctx context.Context, d Day, names map[int64]string) (FileResult, error) {
	began := time.Now()
	from, to := d.Start().UnixMilli(), d.End().UnixMilli()
	total, err := x.count(ctx, from, to)
	if err != nil {
		return FileResult{}, err
	}
	shards := shardCount(total, x.o.ShardRows)
	var cross map[string]bool
	if shards > 1 {
		if cross, err = x.crossShard(ctx, from, to, shardLen(from, to, shards)); err != nil {
			return FileResult{}, err
		}
	}

	var rows int64
	n, err := writeAtomic(x.o.Dir, d.FileName(), func(w io.Writer) error {
		pw := parquet.NewGenericWriter[eventRow](w,
			parquet.Compression(&parquet.Zstd),
			parquet.MaxRowsPerRowGroup(int64(x.o.RowGroupRows)),
			parquet.CreatedBy("hachi", "", ""))
		seen := map[string]bool{}
		buf := make([]eventRow, 0, 1024)
		flush := func() error {
			if len(buf) == 0 {
				return nil
			}
			_, err := pw.Write(buf)
			rows += int64(len(buf))
			buf = buf[:0]
			return err
		}
		step := shardLen(from, to, shards)
		for lo := from; lo < to; lo += step {
			hi := min(lo+step, to)
			err := x.each(ctx, eventsSQL, clickhouse.Parameters{"from": i64(lo), "to": i64(hi)}, func(r driver.Rows) error {
				v := &eventVals{date: d.Epoch()}
				if err := r.Scan(&v.time, &v.projectID, &v.distinctID, &v.name, &v.props, &v.id, &v.session, &v.plat, &v.appVersion); err != nil {
					return err
				}
				if cross[v.id] {
					// Same event_id in an earlier slice with an earlier ts: keep the first.
					if seen[v.id] {
						return nil
					}
					seen[v.id] = true
				}
				v.projectName = projectName(names, v.projectID)
				buf = append(buf, v.row())
				if len(buf) == cap(buf) {
					return flush()
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		if err := flush(); err != nil {
			return err
		}
		return pw.Close()
	})
	if err != nil {
		return FileResult{}, err
	}
	return FileResult{
		Day: d.String(), File: filepath.Join(x.o.Dir, d.FileName()), Rows: rows, Bytes: n,
		DurationMs: time.Since(began).Milliseconds(), Shards: shards, GeneratedMs: x.o.Now().UnixMilli(),
	}, nil
}

// eventsSQL reads one time slice, deduplicated and ordered. Within a slice
// LIMIT 1 BY keeps, per event_id, the earliest ts and, for identical ts (the
// normal duplicate: a resend), the newest delivery — what ReplacingMergeTree
// keeps after its merge.
const eventsSQL = `
SELECT toUnixTimestamp64Milli(ts), project_id, distinct_id, toString(name), toJSONString(props),
       toString(event_id) AS id, session_id, toString(platform), toString(app_version)
FROM events
WHERE ` + dayBounds + ` AND ` + liveOnly + `
ORDER BY ts, id, received_at DESC
LIMIT 1 BY id`

func (x *EventsExporter) count(ctx context.Context, from, to int64) (uint64, error) {
	var n uint64
	err := x.each(ctx, "SELECT count() FROM events WHERE "+dayBounds+" AND "+liveOnly,
		clickhouse.Parameters{"from": i64(from), "to": i64(to)},
		func(r driver.Rows) error { return r.Scan(&n) })
	return n, err
}

// crossShard lists event_ids whose rows fall in more than one slice of the
// day (same id, different ts — rare: a resend with a different clock
// correction). Only those need cross-slice dedup, so memory stays small.
func (x *EventsExporter) crossShard(ctx context.Context, from, to, step int64) (map[string]bool, error) {
	out := map[string]bool{}
	err := x.each(ctx, `
SELECT toString(event_id) FROM events WHERE `+dayBounds+` AND `+liveOnly+`
GROUP BY event_id
HAVING min(intDiv(toUnixTimestamp64Milli(ts) - {from:Int64}, {step:Int64})) != max(intDiv(toUnixTimestamp64Milli(ts) - {from:Int64}, {step:Int64}))`,
		clickhouse.Parameters{"from": i64(from), "to": i64(to), "step": i64(step)},
		func(r driver.Rows) error {
			var id string
			if err := r.Scan(&id); err != nil {
				return err
			}
			out[id] = true
			return nil
		})
	return out, err
}

// shardCount splits a day of total rows into slices of about per rows (1–96).
func shardCount(total uint64, per int) int {
	n := int((total + uint64(per) - 1) / uint64(per))
	return max(1, min(n, 96))
}

// shardLen is the slice length in ms; whole seconds so boundaries are tidy.
func shardLen(from, to int64, shards int) int64 {
	step := (to - from + int64(shards) - 1) / int64(shards)
	return (step + 999) / 1000 * 1000
}

// each runs one ClickHouse query and scans every row. Per D24 the query ctx
// carries no deadline (clickhouse-go would rewrite max_execution_time); a
// timer cancels it 5 s after the server-side limit instead.
func (x *EventsExporter) each(parent context.Context, sql string, params clickhouse.Parameters, scan func(driver.Rows) error) error {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	defer cancel()
	stopParent := context.AfterFunc(parent, cancel)
	defer stopParent()
	timer := time.AfterFunc(x.o.QueryTimeout+5*time.Second, cancel)
	defer timer.Stop()
	qctx := clickhouse.Context(ctx,
		clickhouse.WithSettings(clickhouse.Settings{
			"max_execution_time": max(1, int(x.o.QueryTimeout/time.Second)),
			"max_memory_usage":   x.o.MaxMemory,
			"max_block_size":     8192,
		}),
		clickhouse.WithParameters(params))
	rows, err := x.o.CH.Query(qctx, sql)
	if err != nil {
		return ctxErr(parent, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return ctxErr(parent, err)
		}
	}
	return ctxErr(parent, rows.Err())
}

func ctxErr(parent context.Context, err error) error {
	if err != nil && parent.Err() != nil {
		return fmt.Errorf("%w (%v)", parent.Err(), err)
	}
	return err
}

func i64(v int64) string { return strconv.FormatInt(v, 10) }

// projectNames maps every project id to its display name.
func projectNames(ctx context.Context, pg *pgxpool.Pool) (map[int64]string, error) {
	out := map[int64]string{}
	if pg == nil {
		return out, nil
	}
	rows, err := pg.Query(ctx, `SELECT id, name FROM projects`)
	if err != nil {
		return nil, fmt.Errorf("export: project names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// projectName falls back to the id, as the lake's Mixpanel extractor does.
func projectName(names map[int64]string, id int64) string {
	if n, ok := names[id]; ok {
		return n
	}
	return strconv.FormatInt(id, 10)
}
