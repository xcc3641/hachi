package importer

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5/pgxpool"
)

// VerifyOptions configures `hachi admin import verify`.
type VerifyOptions struct {
	CH     driver.Conn
	PG     *pgxpool.Pool
	Mapper *Mapper
	Files  []File
	// Recount re-reads every file instead of trusting the checkpoint's
	// per-file counts (it always re-reads files whose checksum or mapping
	// changed since they were imported).
	Recount bool
}

// VerifyDay is one Tokyo day of the comparison.
type VerifyDay struct {
	Day      string `json:"day"`
	FileRows int64  `json:"file_rows"` // rows in raw_<day>.parquet (footer)
	Skipped  int64  `json:"skipped"`   // unmapped / bad / duplicate / identity rows
	Expected int64  `json:"expected"`  // distinct events the import should have written
	InCH     int64  `json:"clickhouse"`
	Diff     int64  `json:"diff"` // clickhouse − expected
	Source   string `json:"source"`
}

// VerifyReport is the day table plus totals; OK when every Diff is 0.
type VerifyReport struct {
	Days     []VerifyDay `json:"days"`
	FileRows int64       `json:"file_rows"`
	Skipped  int64       `json:"skipped"`
	Expected int64       `json:"expected"`
	InCH     int64       `json:"clickhouse"`
	OK       bool        `json:"ok"`
}

// Verify compares, per Tokyo day (the lake's `date`), the events the files
// map to with `count() FINAL` of import_source = 'mixpanel' rows of the
// mapped projects in ClickHouse.
func Verify(ctx context.Context, o VerifyOptions) (*VerifyReport, error) {
	if len(o.Files) == 0 {
		return &VerifyReport{OK: true}, nil
	}
	cur := Cursor{Files: map[string]FileState{}}
	if o.PG != nil {
		c, err := LoadCursor(ctx, o.PG)
		if err != nil {
			return nil, err
		}
		cur = c
	}
	fp := o.Mapper.Fingerprint()
	days := map[string]*VerifyDay{}
	day := func(d string) *VerifyDay {
		v, ok := days[d]
		if !ok {
			v = &VerifyDay{Day: d}
			days[d] = v
		}
		return v
	}
	for _, f := range o.Files {
		st, ok := cur.Files[f.Name]
		src := "checkpoint"
		if ok && !o.Recount {
			sum, _, err := fileSum(f.Path)
			if err != nil {
				return nil, err
			}
			ok = sum == st.SHA256 && st.Fingerprint == fp
		}
		if !ok || o.Recount {
			src = "file"
			fr, err := importFile(ctx, Options{Mapper: o.Mapper, DryRun: true, BatchRows: DefaultBatchRows}, f, fp,
				Cursor{}, map[string]int64{}, newIdentity(), map[int64]string{}, map[string]int64{})
			if err != nil {
				return nil, err
			}
			st = FileState{Rows: fr.Rows, Imported: fr.Imported, Skipped: fr.Skipped, Days: fr.Days}
		}
		n, err := footerRows(f.Path)
		if err != nil {
			return nil, fmt.Errorf("importer: %s: %w", f.Name, err)
		}
		d := day(f.Day)
		d.FileRows += n
		d.Source = src
		for _, s := range st.Skipped {
			d.Skipped += s
		}
		for k, v := range st.Days {
			day(k).Expected += v
		}
	}

	ids := map[int64]bool{}
	for _, t := range o.Mapper.Targets {
		ids[t.ID] = true
	}
	var projects []int64
	for id := range ids {
		projects = append(projects, id)
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i] < projects[j] })

	var first, last string
	for d := range days {
		if first == "" || d < first {
			first = d
		}
		if d > last {
			last = d
		}
	}
	from, _ := time.ParseInLocation(time.DateOnly, first, tokyo)
	to, _ := time.ParseInLocation(time.DateOnly, last, tokyo)
	to = to.AddDate(0, 0, 1)
	qctx := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"max_threads": 2}))
	rows, err := o.CH.Query(qctx, `
SELECT toString(toDate(ts, 'Asia/Tokyo')) AS d, count() AS n
FROM events FINAL
WHERE import_source = 'mixpanel' AND project_id IN {p:Array(Int64)}
  AND ts >= {from:DateTime64(3, 'UTC')} AND ts < {to:DateTime64(3, 'UTC')}
GROUP BY d`, clickhouse.Named("p", projects), clickhouse.Named("from", from.UTC()), clickhouse.Named("to", to.UTC()))
	if err != nil {
		return nil, fmt.Errorf("importer: verify: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		var n uint64
		if err := rows.Scan(&d, &n); err != nil {
			return nil, fmt.Errorf("importer: verify: %w", err)
		}
		day(d).InCH = int64(n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("importer: verify: %w", err)
	}

	rep := &VerifyReport{OK: true}
	for _, d := range days {
		d.Diff = d.InCH - d.Expected
		if d.Diff != 0 {
			rep.OK = false
		}
		rep.FileRows += d.FileRows
		rep.Skipped += d.Skipped
		rep.Expected += d.Expected
		rep.InCH += d.InCH
		rep.Days = append(rep.Days, *d)
	}
	sort.Slice(rep.Days, func(i, j int) bool { return rep.Days[i].Day < rep.Days[j].Day })
	return rep, nil
}
