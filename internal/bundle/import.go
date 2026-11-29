package bundle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/ext"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/internal/importer"
	"github.com/xcc3641/hachi/internal/store/ch"
)

// Defaults of an import's write pace (as the Mixpanel importer).
const (
	DefaultBatchRows = 10000
	DefaultPause     = 200 * time.Millisecond
)

// ImportOptions configure `hachi admin import bundle`.
type ImportOptions struct {
	CH     driver.Conn
	PG     *pgxpool.Pool
	File   *File
	Target Target // Slug (and variant) from TargetSlug; ID is looked up
	// DryRun reads, checks and compares, writes nothing.
	DryRun bool
	// Overwrite writes rows the target already has too (same event_id on
	// the same UTC day); by default they are skipped, so the target's copy
	// stays as it is.
	Overwrite bool
	BatchRows int
	Pause     time.Duration // after each insert; < 0 = none
	Log       *slog.Logger
}

// WeekRow is one Tokyo week of the comparison.
type WeekRow struct {
	Week   string `json:"week"`
	Bundle int64  `json:"bundle"` // rows in the bundle
	// Before / After: target rows of the bundle's filter (project, time
	// range, import_source, source), FINAL.
	Before int64 `json:"before"`
	After  int64 `json:"after,omitempty"`
	// Present: bundle event ids already in the target before the import
	// (same UTC day, the dedup key); Found: after it. Found = Bundle is the
	// check.
	Present int64 `json:"present"`
	Found   int64 `json:"found,omitempty"`
	Diff    int64 `json:"diff"` // dry run: Present − Bundle; else Found − Bundle
}

// ImportReport is what an import did (or, dry, would do).
type ImportReport struct {
	DryRun     bool      `json:"dry_run"`
	Path       string    `json:"path"`
	From       Project   `json:"from"`
	To         Project   `json:"to"`
	Variant    *string   `json:"variant,omitempty"` // set when every row's variant was replaced
	Filter     Filter    `json:"filter"`
	Rows       int64     `json:"rows"`     // events in the bundle
	New        int64     `json:"new"`      // of those, not in the target before
	Inserted   int64     `json:"inserted"` // rows written (0 on a dry run)
	Skipped    int64     `json:"skipped"`  // rows the target already had, not written (no --overwrite)
	Aliases    int64     `json:"aliases"`
	Sources    []string  `json:"sources_added,omitempty"`
	Weeks      []WeekRow `json:"weeks"`
	OK         bool      `json:"ok"` // every week: Found (dry run: nothing to check) = Bundle
	DurationMs int64     `json:"duration_ms"`
}

// dayIDs are the bundle's event ids per UTC day (the dedup key's day,
// days since 1970).
type dayIDs map[int32][]uuid.UUID

// dayID is one row's place in the dedup key, as far as a bundle can tell.
type dayID struct {
	day int32
	id  uuid.UUID
}

type idSet map[dayID]struct{}

func utcDay(ms int64) int32 { return int32(ms / (24 * 3600 * 1000)) }

// Import checks the bundle (a full read: size, checksum, rows), compares it
// with the target, then (unless dry) writes events and aliases and compares
// again per week.
func Import(ctx context.Context, o ImportOptions) (*ImportReport, error) {
	start := time.Now()
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.BatchRows <= 0 {
		o.BatchRows = DefaultBatchRows
	}
	if o.Pause == 0 {
		o.Pause = DefaultPause
	}
	m := &o.File.Manifest
	rep := &ImportReport{DryRun: o.DryRun, Path: o.File.Path, From: m.Project, Filter: m.Filter, Rows: m.Events.Rows}
	if err := o.PG.QueryRow(ctx, `SELECT id FROM projects WHERE slug = $1`, o.Target.Slug).Scan(&o.Target.ID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("bundle: no project with slug %q here (hachi admin project create)", o.Target.Slug)
		}
		return nil, err
	}
	rep.To = Project{Slug: o.Target.Slug, ID: o.Target.ID}
	if o.Target.Override {
		v := o.Target.Variant
		rep.Variant = &v
	}

	// Pass 1: read everything (the checksum is known good only at the end)
	// and collect the ids for the comparison.
	ids := dayIDs{}
	if err := o.File.ReadEvents(func(l *EventLine) error {
		id, err := uuid.Parse(l.EventID)
		if err != nil {
			return err
		}
		d := utcDay(l.TS)
		ids[d] = append(ids[d], id)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := o.File.ReadAliases(func(*AliasLine) error { return nil }); err != nil {
		return nil, err
	}
	o.Log.Info("bundle checked", "rows", m.Events.Rows, "aliases", m.Aliases.Rows)

	before, err := filterWeeks(ctx, o.CH, m, o.Target.ID)
	if err != nil {
		return nil, err
	}
	present, have, err := presentWeeks(ctx, o.CH, o.Target.ID, ids, !o.Overwrite)
	if err != nil {
		return nil, err
	}
	var presentAll int64
	for _, n := range present {
		presentAll += n
	}
	rep.New = m.Events.Rows - presentAll

	if !o.DryRun {
		if err := o.write(ctx, rep, have); err != nil {
			return rep, err
		}
	}

	var after, found weekTally
	if !o.DryRun {
		if after, err = filterWeeks(ctx, o.CH, m, o.Target.ID); err != nil {
			return rep, err
		}
		if found, _, err = presentWeeks(ctx, o.CH, o.Target.ID, ids, false); err != nil {
			return rep, err
		}
	}
	rep.Weeks, rep.OK = compareWeeks(m.Weeks, before, present, after, found, o.DryRun)
	rep.DurationMs = time.Since(start).Milliseconds()
	return rep, nil
}

// write is pass 2: the project's sources, events in batches (minus the
// rows in have), then aliases.
func (o ImportOptions) write(ctx context.Context, rep *ImportReport, have idSet) error {
	m := &o.File.Manifest
	for _, s := range sourcesOf(m) {
		tag, err := o.PG.Exec(ctx, auth.AddSourceSQL, o.Target.ID, string(s))
		if err != nil {
			return fmt.Errorf("bundle: add source %s: %w", s, err)
		}
		if tag.RowsAffected() > 0 {
			rep.Sources = append(rep.Sources, string(s))
		}
	}
	batch := make([]ch.EventRow, 0, o.BatchRows)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := ch.InsertEvents(ctx, o.CH, batch); err != nil {
			return err
		}
		rep.Inserted += int64(len(batch))
		batch = batch[:0]
		if rep.Inserted%200000 < int64(o.BatchRows) {
			o.Log.Info("import", "rows", rep.Inserted, "of", m.Events.Rows)
		}
		if o.Pause > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(o.Pause):
			}
		}
		return nil
	}
	if err := o.File.ReadEvents(func(l *EventLine) error {
		if have != nil {
			id, err := uuid.Parse(l.EventID)
			if err != nil {
				return err
			}
			if _, ok := have[dayID{utcDay(l.TS), id}]; ok {
				rep.Skipped++
				return nil
			}
		}
		r := l.Row(o.Target.ID)
		if o.Target.Override {
			r.Variant = o.Target.Variant
		}
		batch = append(batch, r)
		if len(batch) >= o.BatchRows {
			return flush()
		}
		return nil
	}); err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	var als []importer.Alias
	if err := o.File.ReadAliases(func(a *AliasLine) error {
		als = append(als, importer.Alias{ProjectID: o.Target.ID, AnonID: a.AnonID, DistinctID: a.DistinctID,
			TS: time.UnixMicro(a.TS).UTC(), RecordID: a.RecordID})
		return nil
	}); err != nil {
		return err
	}
	if len(als) > 0 {
		if err := importer.WriteAliases(ctx, o.PG, o.CH, als); err != nil {
			return err
		}
	}
	rep.Aliases = int64(len(als))
	return nil
}

// filterWeeks counts the target's rows of the bundle's filter per week. A
// filter without days is bounded by the bundle's first and last event.
func filterWeeks(ctx context.Context, conn driver.Conn, m *Manifest, project int64) (weekTally, error) {
	f := m.Filter
	from, to, err := f.Check()
	if err != nil {
		return nil, err
	}
	out := weekTally{}
	if m.MinTS == "" {
		return out, nil
	}
	if from.IsZero() {
		if from, err = time.Parse(time.RFC3339Nano, m.MinTS); err != nil {
			return nil, err
		}
	}
	if to.IsZero() {
		if to, err = time.Parse(time.RFC3339Nano, m.MaxTS); err != nil {
			return nil, err
		}
		to = to.Add(time.Millisecond)
	}
	f.From, f.To = "", ""
	where, args, err := f.where(project)
	if err != nil {
		return nil, err
	}
	args = append(args, from.UnixMilli(), to.UnixMilli())
	rows, err := conn.Query(readCtx(ctx), `SELECT toString(toMonday(ts, '`+TZ+`')) AS w, count()
		FROM events FINAL WHERE `+where+` AND `+tsAtLeast+` AND `+tsBefore+` GROUP BY w`, args...)
	if err != nil {
		return nil, fmt.Errorf("bundle: count target: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var w string
		var n uint64
		if err := rows.Scan(&w, &n); err != nil {
			return nil, err
		}
		out[w] = int64(n)
	}
	return out, rows.Err()
}

// presentWeeks counts, per week, the bundle's event ids that the target
// project has on the same UTC day (ids sent as an external table, a day at a
// time); with collect it also returns them.
func presentWeeks(ctx context.Context, conn driver.Conn, project int64, ids dayIDs, collect bool) (weekTally, idSet, error) {
	days := make([]int32, 0, len(ids))
	for d := range ids {
		days = append(days, d)
	}
	sort.Slice(days, func(i, j int) bool { return days[i] < days[j] })
	out := weekTally{}
	var have idSet
	if collect {
		have = idSet{}
	}
	for _, d := range days {
		t, err := ext.NewTable("bundle_ids", ext.Column("id", "UUID"))
		if err != nil {
			return nil, nil, err
		}
		for _, id := range ids[d] {
			if err := t.Append(id); err != nil {
				return nil, nil, err
			}
		}
		qctx := clickhouse.Context(readCtx(ctx), clickhouse.WithExternalTable(t))
		day := time.Unix(int64(d)*24*3600, 0).UTC().Format(time.DateOnly)
		rows, err := conn.Query(qctx, `SELECT DISTINCT toString(toMonday(ts, '`+TZ+`')) AS w, event_id
			FROM events WHERE project_id = ? AND toDate(ts) = toDate(?) AND event_id IN (SELECT id FROM bundle_ids)`,
			project, day)
		if err != nil {
			return nil, nil, fmt.Errorf("bundle: find ids: %w", err)
		}
		for rows.Next() {
			var w string
			var id uuid.UUID
			if err := rows.Scan(&w, &id); err != nil {
				rows.Close()
				return nil, nil, err
			}
			out[w]++
			if collect {
				have[dayID{d, id}] = struct{}{}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	return out, have, nil
}

// compareWeeks builds the week table. OK: a real import found every bundle
// row in every week; a dry run is OK when nothing is off in the bundle
// itself (it checks nothing in the target).
func compareWeeks(bundle []WeekCount, before, present, after, found weekTally, dry bool) ([]WeekRow, bool) {
	weeks := weekTally{}
	for _, w := range bundle {
		weeks[w.Week] = w.Rows
	}
	all := map[string]bool{}
	for _, t := range []weekTally{weeks, before, present, after, found} {
		for w := range t {
			all[w] = true
		}
	}
	keys := make([]string, 0, len(all))
	for w := range all {
		keys = append(keys, w)
	}
	sort.Strings(keys)
	ok := true
	out := make([]WeekRow, 0, len(keys))
	for _, w := range keys {
		r := WeekRow{Week: w, Bundle: weeks[w], Before: before[w], Present: present[w], After: after[w], Found: found[w]}
		if dry {
			r.Diff = r.Present - r.Bundle
		} else {
			r.Diff = r.Found - r.Bundle
			if r.Diff != 0 {
				ok = false
			}
		}
		out = append(out, r)
	}
	return out, ok
}
