package jobs

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"
)

// Crash summary export: a full snapshot of issues and
// one file per Tokyo day of crash event summaries, so the lake can join
// crashes with revenue. No payload.

// CrashOptions configure the crash exporter.
type CrashOptions struct {
	PG  *pgxpool.Pool
	Log *slog.Logger
	// IssuesDir gets issues.parquet; EventsDir gets raw_YYYY-MM-DD.parquet.
	IssuesDir, EventsDir string
	Days                 int
	Today                bool
	RowGroupRows         int
	QueryTimeout         time.Duration
	Now                  func() time.Time
}

// CrashExporter writes the crash files.
type CrashExporter struct{ o CrashOptions }

// IssuesFile is the snapshot's file name.
const IssuesFile = "issues.parquet"

// NewCrashExporter fills defaults.
func NewCrashExporter(o CrashOptions) *CrashExporter {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Days <= 0 {
		o.Days = DefaultExportDays
	}
	if o.RowGroupRows <= 0 {
		o.RowGroupRows = DefaultRowGroupRows
	}
	if o.QueryTimeout <= 0 {
		o.QueryTimeout = DefaultQueryTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &CrashExporter{o: o}
}

// Run is the crash-export job.
func (x *CrashExporter) Run(ctx context.Context) error {
	res, err := x.Export(ctx, RecentDays(x.o.Now(), x.o.Days, x.o.Today))
	_ = SetCursor(ctx, map[string]any{"files": res})
	return err
}

// Sweep removes temporary files left by a killed run (Job.Startup).
func (x *CrashExporter) Sweep(ctx context.Context) error {
	for _, d := range []string{x.o.IssuesDir, x.o.EventsDir} {
		if _, err := sweepTemp(d); err != nil {
			return err
		}
	}
	return nil
}

// Export writes the issues snapshot, then the crash event files of days.
func (x *CrashExporter) Export(ctx context.Context, days []Day) ([]FileResult, error) {
	if err := x.Sweep(ctx); err != nil {
		return nil, err
	}
	r, err := x.ExportIssues(ctx)
	if err != nil {
		return nil, fmt.Errorf("export issues: %w", err)
	}
	out := []FileResult{r}
	for _, d := range days {
		r, err := x.ExportDay(ctx, d)
		if err != nil {
			return out, fmt.Errorf("export crash events %s: %w", d, err)
		}
		out = append(out, r)
	}
	for _, r := range out {
		x.o.Log.Info("export: wrote", "file", r.File, "rows", r.Rows, "bytes", r.Bytes, "duration_ms", r.DurationMs)
	}
	return out, nil
}

type issueRow struct {
	ProjectID    *int64  `parquet:"project_id"`
	ProjectName  *string `parquet:"project_name"`
	ShortID      *string `parquet:"short_id"`
	Title        *string `parquet:"title"`
	Culprit      *string `parquet:"culprit"`
	Level        *string `parquet:"level"`
	Status       *string `parquet:"status"`
	FirstSeen    *int64  `parquet:"first_seen,timestamp(millisecond)"`
	LastSeen     *int64  `parquet:"last_seen,timestamp(millisecond)"`
	FirstRelease *string `parquet:"first_release"`
	LastRelease  *string `parquet:"last_release"`
	EventCount   *int64  `parquet:"event_count"`
	UserCount    *int64  `parquet:"user_count"`
}

// issuesSQL: status in the contract's words (D11): regressed is
// unresolved + substatus regressed.
const issuesSQL = `
SELECT i.project_id, p.name, p.short_prefix || '-' || i.short_number, i.title, i.culprit, i.level,
       CASE WHEN i.substatus = 'regressed' THEN 'regressed' ELSE i.status END,
       i.first_seen, i.last_seen, i.first_release, i.last_release, i.event_count, i.user_count
FROM issues i JOIN projects p ON p.id = i.project_id
ORDER BY i.project_id, i.short_number`

// ExportIssues replaces issues.parquet with a full snapshot.
func (x *CrashExporter) ExportIssues(ctx context.Context) (FileResult, error) {
	began := time.Now()
	qctx, cancel := context.WithTimeout(ctx, x.o.QueryTimeout)
	defer cancel()
	var rows int64
	n, err := writeAtomic(x.o.IssuesDir, IssuesFile, func(w io.Writer) error {
		pw := parquet.NewGenericWriter[issueRow](w, parquet.Compression(&parquet.Zstd),
			parquet.MaxRowsPerRowGroup(int64(x.o.RowGroupRows)), parquet.CreatedBy("hachi", "", ""))
		rs, err := x.o.PG.Query(qctx, issuesSQL)
		if err != nil {
			return err
		}
		defer rs.Close()
		buf := make([]issueRow, 0, 1024)
		for rs.Next() {
			var (
				r                   issueRow
				pid, events, users  int64
				pname, short, title string
				level, status       string
				first, last         time.Time
			)
			if err := rs.Scan(&pid, &pname, &short, &title, &r.Culprit, &level, &status, &first, &last,
				&r.FirstRelease, &r.LastRelease, &events, &users); err != nil {
				return err
			}
			fm, lm := first.UnixMilli(), last.UnixMilli()
			r.ProjectID, r.ProjectName, r.ShortID, r.Title = &pid, &pname, &short, &title
			r.Level, r.Status, r.FirstSeen, r.LastSeen = &level, &status, &fm, &lm
			r.EventCount, r.UserCount = &events, &users
			if buf = append(buf, r); len(buf) == cap(buf) {
				if _, err := pw.Write(buf); err != nil {
					return err
				}
				rows += int64(len(buf))
				buf = buf[:0]
			}
		}
		if err := rs.Err(); err != nil {
			return err
		}
		if _, err := pw.Write(buf); err != nil {
			return err
		}
		rows += int64(len(buf))
		return pw.Close()
	})
	if err != nil {
		return FileResult{}, err
	}
	return FileResult{File: filepath.Join(x.o.IssuesDir, IssuesFile), Rows: rows, Bytes: n,
		DurationMs: time.Since(began).Milliseconds(), GeneratedMs: x.o.Now().UnixMilli()}, nil
}

type crashEventRow struct {
	Date          *int32  `parquet:"date,date"`
	Time          *int64  `parquet:"time,timestamp(millisecond)"`
	ProjectID     *int64  `parquet:"project_id"`
	ProjectName   *string `parquet:"project_name"`
	EventID       *string `parquet:"event_id"`
	IssueShortID  *string `parquet:"issue_short_id"`
	Release       *string `parquet:"release"`
	Environment   *string `parquet:"environment"`
	Platform      *string `parquet:"platform"`
	Level         *string `parquet:"level"`
	DistinctID    *string `parquet:"distinct_id"`
	OS            *string `parquet:"os"`
	DeviceModel   *string `parquet:"device_model"`
	Symbolication *string `parquet:"symbolication"`
}

// crashEventsSQL: (project_id, event_id, ts) is the primary key, so rows are
// already unique; no payload column is read.
const crashEventsSQL = `
SELECT ce.ts, ce.project_id, p.name, ce.event_id::text,
       CASE WHEN i.id IS NULL THEN NULL ELSE p.short_prefix || '-' || i.short_number END,
       ce.release, ce.environment, ce.platform, ce.level, ce.distinct_id, ce.os, ce.device_model, ce.symbolication
FROM crash_events ce
LEFT JOIN projects p ON p.id = ce.project_id
LEFT JOIN issues i ON i.id = ce.issue_id
WHERE ce.ts >= $1 AND ce.ts < $2
ORDER BY ce.ts, ce.event_id`

// ExportDay rewrites one day's crash events file.
func (x *CrashExporter) ExportDay(ctx context.Context, d Day) (FileResult, error) {
	began := time.Now()
	qctx, cancel := context.WithTimeout(ctx, x.o.QueryTimeout)
	defer cancel()
	var rows int64
	n, err := writeAtomic(x.o.EventsDir, d.FileName(), func(w io.Writer) error {
		pw := parquet.NewGenericWriter[crashEventRow](w, parquet.Compression(&parquet.Zstd),
			parquet.MaxRowsPerRowGroup(int64(x.o.RowGroupRows)), parquet.CreatedBy("hachi", "", ""))
		rs, err := x.o.PG.Query(qctx, crashEventsSQL, d.Start(), d.End())
		if err != nil {
			return err
		}
		defer rs.Close()
		date := d.Epoch()
		buf := make([]crashEventRow, 0, 1024)
		for rs.Next() {
			var (
				r        crashEventRow
				ts       time.Time
				pid      int64
				pname    *string
				eventID  string
				tsMs     int64
				dateCopy = date
			)
			if err := rs.Scan(&ts, &pid, &pname, &eventID, &r.IssueShortID, &r.Release, &r.Environment,
				&r.Platform, &r.Level, &r.DistinctID, &r.OS, &r.DeviceModel, &r.Symbolication); err != nil {
				return err
			}
			if pname == nil {
				s := projectName(nil, pid)
				pname = &s
			}
			tsMs = ts.UnixMilli()
			r.Date, r.Time, r.ProjectID, r.ProjectName, r.EventID = &dateCopy, &tsMs, &pid, pname, &eventID
			if buf = append(buf, r); len(buf) == cap(buf) {
				if _, err := pw.Write(buf); err != nil {
					return err
				}
				rows += int64(len(buf))
				buf = buf[:0]
			}
		}
		if err := rs.Err(); err != nil {
			return err
		}
		if _, err := pw.Write(buf); err != nil {
			return err
		}
		rows += int64(len(buf))
		return pw.Close()
	})
	if err != nil {
		return FileResult{}, err
	}
	return FileResult{Day: d.String(), File: filepath.Join(x.o.EventsDir, d.FileName()), Rows: rows, Bytes: n,
		DurationMs: time.Since(began).Milliseconds(), GeneratedMs: x.o.Now().UnixMilli()}, nil
}
