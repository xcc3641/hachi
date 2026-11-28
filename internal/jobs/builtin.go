package jobs

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Job names.
const (
	EventsExportJob = "events-export"
	CrashExportJob  = "crash-export"
)

// ExportConfig is the exporters' configuration (HACHI_EXPORT_*).
type ExportConfig struct {
	Root         string // HACHI_EXPORT_DIR, default <data>/export
	Days         int    // HACHI_EXPORT_DAYS, default 3
	Today        bool   // HACHI_EXPORT_TODAY=1: also the open current day
	RowGroupRows int    // HACHI_EXPORT_ROW_GROUP, default 65536
	ShardRows    int    // HACHI_EXPORT_SHARD_ROWS, default 200000
	Hour, Minute int    // HACHI_EXPORT_AT (HH:MM Asia/Tokyo), default 00:20
	DataDir      string // HACHI_DATA_DIR (the retention job: attachments, debug files)
}

// EventsDir is <root>/events (mounted as the lake's data/hachi/raw).
func (c ExportConfig) EventsDir() string { return filepath.Join(c.Root, "events") }

// IssuesDir is <root>/issues.
func (c ExportConfig) IssuesDir() string { return filepath.Join(c.Root, "issues") }

// CrashEventsDir is <root>/crash_events.
func (c ExportConfig) CrashEventsDir() string { return filepath.Join(c.Root, "crash_events") }

// ExportConfigFromEnv reads HACHI_EXPORT_*; dataDir is HACHI_DATA_DIR.
func ExportConfigFromEnv(lookup func(string) (string, bool), dataDir string) (ExportConfig, error) {
	c := ExportConfig{Root: filepath.Join(dataDir, "export"), Days: DefaultExportDays,
		RowGroupRows: DefaultRowGroupRows, ShardRows: DefaultShardRows, Hour: 0, Minute: 20, DataDir: dataDir}
	if v, ok := lookup("HACHI_EXPORT_DIR"); ok && v != "" {
		c.Root = v
	}
	ints := []struct {
		key string
		dst *int
		min int
	}{{"HACHI_EXPORT_DAYS", &c.Days, 1}, {"HACHI_EXPORT_ROW_GROUP", &c.RowGroupRows, 1}, {"HACHI_EXPORT_SHARD_ROWS", &c.ShardRows, 1000}}
	for _, it := range ints {
		v, ok := lookup(it.key)
		if !ok || v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < it.min {
			return c, fmt.Errorf("config: %s=%q: want an integer ≥ %d", it.key, v, it.min)
		}
		*it.dst = n
	}
	if v, ok := lookup("HACHI_EXPORT_TODAY"); ok && v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c, fmt.Errorf("config: HACHI_EXPORT_TODAY=%q: want 0 or 1", v)
		}
		c.Today = b
	}
	if v, ok := lookup("HACHI_EXPORT_AT"); ok && v != "" {
		t, err := time.Parse("15:04", v)
		if err != nil {
			return c, fmt.Errorf("config: HACHI_EXPORT_AT=%q: want HH:MM", v)
		}
		c.Hour, c.Minute = t.Hour(), t.Minute()
	}
	return c, nil
}

// Deps are the stores the built-in jobs use.
type Deps struct {
	PG    *pgxpool.Pool
	CH    driver.Conn
	Ready Waiter // ch.Ready in serve; nil in the CLI
	Log   *slog.Logger
}

// Events builds the events exporter of c.
func (c ExportConfig) Events(d Deps) *EventsExporter {
	return NewEventsExporter(EventsOptions{CH: d.CH, PG: d.PG, Ready: d.Ready, Log: d.Log, Dir: c.EventsDir(),
		Days: c.Days, Today: c.Today, RowGroupRows: c.RowGroupRows, ShardRows: c.ShardRows})
}

// Crash builds the crash exporter of c.
func (c ExportConfig) Crash(d Deps) *CrashExporter {
	return NewCrashExporter(CrashOptions{PG: d.PG, Log: d.Log, IssuesDir: c.IssuesDir(), EventsDir: c.CrashEventsDir(),
		Days: c.Days, Today: c.Today, RowGroupRows: c.RowGroupRows})
}

// Builtin is every job `hachi serve` runs (and `hachi admin jobs` knows).
func Builtin(d Deps, c ExportConfig) []Job {
	ev, cr := c.Events(d), c.Crash(d)
	crashAt := (c.Hour*60 + c.Minute + 5) % (24 * 60) // five minutes after the events export
	return []Job{
		{Name: EventsExportJob, Schedule: DailyAt(c.Hour, c.Minute, Tokyo), Timeout: time.Hour, Run: ev.Run, Startup: ev.Sweep},
		{Name: CrashExportJob, Schedule: DailyAt(crashAt/60, crashAt%60, Tokyo), Timeout: 30 * time.Minute, Run: cr.Run, Startup: cr.Sweep},
		{Name: RetentionJob, Schedule: DailyAt(3, 30, Tokyo), Timeout: 30 * time.Minute, Run: NewRetention(RetentionOptions{PG: d.PG, CH: d.CH, Ready: d.Ready, DataDir: c.DataDir,
			ExportDirs: []string{c.EventsDir(), c.CrashEventsDir()}, Log: d.Log}).Run},
	}
}
