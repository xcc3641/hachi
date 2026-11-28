// Package crashlite imports a crashlite database (restored into the
// legacy_crashlite schema of hachi's Postgres by scripts/import-crashlite.sh)
// and its /data files into hachi (M5-1), and checks the result (M3-8).
// The mapping is in the code below; the cut-over runbook is not in this repo.
package crashlite

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/pipeline/crash"
	"github.com/xcc3641/hachi/internal/sentryevent"
	"github.com/xcc3641/hachi/internal/store/pg"
)

// Schema is where the crashlite dump is restored.
const Schema = "legacy_crashlite"

//go:embed sql/*.sql
var sqlFS embed.FS

// Options for Import.
type Options struct {
	// Events: include the event step; Since limits it to timestamp ≥ Since.
	Events bool
	Since  time.Time
	DryRun bool
	// Files: attachments are copied and symbol files stored (debugfiles.Put:
	// filtered, compressed, deduplicated) into DataDir from either SourceTar
	// (crashlite-data-*.tar.gz) or SourceDir (unpacked /data, or the
	// crashlite-data volume mounted read-only). Both empty: attachment index
	// rows only, no symbols at all.
	DataDir, SourceTar, SourceDir string
	// Filter decides which symbol files are kept; nil = debugfiles.FilterFromEnv.
	Filter *debugfiles.Filter
	// Scope (--since; zero = everything) limits the issues to those seen at
	// or after it (last_seen, or an event at or after it) with their
	// fingerprints, history and users, and the attachments to those received
	// since. Projects, keys, upload tokens, releases, short prefixes and
	// issue counters stay whole, so short IDs never collide. Events follow
	// Since (set it to Scope).
	Scope time.Time
	// SymbolSubset imports only the symbols SymbolSubset selects for Scope
	// (referenced by in-scope events + each project's SymbolBatches newest
	// upload batches).
	SymbolSubset  bool
	SymbolBatches int
}

// TableCount is the rows one step wrote.
type TableCount struct {
	Step string `json:"step"`
	Rows int64  `json:"rows"`
}

// EventStats is the event step.
type EventStats struct {
	Scanned  int `json:"scanned"`
	Inserted int `json:"inserted"`
	Existing int `json:"existing"` // already in crash_events (re-run)
	Bad      int `json:"bad"`      // payload hachi cannot parse; skipped
	NoIssue  int `json:"no_issue"` // crashlite event without issue
}

// FingerprintStats is the hachi-fingerprint registration (D5).
type FingerprintStats struct {
	Distinct   int                   `json:"distinct"`   // (project, fingerprint) pairs computed
	Registered int                   `json:"registered"` // new issue_fingerprints rows
	Existing   int                   `json:"existing"`   // already registered to the same issue
	Conflicts  []FingerprintConflict `json:"conflicts"`
}

// Report is Import's outcome. In a dry run every count is what a real run
// would write (the transaction is rolled back).
type Report struct {
	DryRun       bool             `json:"dry_run"`
	Tables       []TableCount     `json:"tables"`
	Events       EventStats       `json:"events"`
	Fingerprints FingerprintStats `json:"fingerprints"`
	Culprits     int              `json:"culprits"` // issues that got a culprit
	// IssuesOutOfScope: crashlite issues left out by Scope (not seen since).
	IssuesOutOfScope int64         `json:"issues_out_of_scope"`
	Files            *FileStats    `json:"files,omitempty"` // attachments
	FileIndex        int           `json:"file_index"`      // attachments in the index
	Symbols          *SymbolReport `json:"symbols"`
}

// Written is the total of new rows (0 on a re-run of the same dump).
func (r Report) Written() int64 {
	n := int64(r.Events.Inserted + r.Fingerprints.Registered + r.Culprits)
	for _, t := range r.Tables {
		n += t.Rows
	}
	return n
}

type step struct{ name, sql string }

func loadSteps() ([]step, error) {
	names, err := fs.Glob(sqlFS, "sql/*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var out []step
	for _, n := range names {
		b, err := sqlFS.ReadFile(n)
		if err != nil {
			return nil, err
		}
		base := strings.TrimSuffix(strings.TrimPrefix(n, "sql/"), ".sql")
		out = append(out, step{name: base, sql: string(b)})
	}
	return out, nil
}

// lockKey serializes imports ('hachi crashlite import').
const lockKey = 0x68636c696d706f72

// Import runs the whole conversion in one transaction (rolled back on
// dryRun), then copies files. Re-running with the same dump writes nothing;
// with a newer dump it adds what is new (issues, events, fingerprints,
// counters move forward) and never edits rows already imported.
func Import(ctx context.Context, pool *pgxpool.Pool, opt Options) (Report, error) {
	rep := Report{DryRun: opt.DryRun, Fingerprints: FingerprintStats{Conflicts: []FingerprintConflict{}}}
	steps, err := loadSteps()
	if err != nil {
		return rep, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(lockKey)); err != nil {
		return rep, err
	}
	if err := preflight(ctx, tx); err != nil {
		return rep, err
	}
	scope := nullTime(opt.Scope)
	run := func(s step) error {
		var args []any
		if strings.Contains(s.sql, "$1") { // the steps that take the scope
			args = append(args, scope)
		}
		tag, err := tx.Exec(ctx, s.sql, args...)
		if err != nil {
			return fmt.Errorf("step %s: %w", s.name, err)
		}
		rep.Tables = append(rep.Tables, TableCount{Step: s.name, Rows: tag.RowsAffected()})
		return nil
	}
	for _, s := range steps {
		if s.name >= "20" { // after the events
			break
		}
		if err := run(s); err != nil {
			return rep, err
		}
	}
	if !opt.Scope.IsZero() {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM legacy_crashlite.issues i
			JOIN projects p ON p.sentry_project = i.project_id::text WHERE NOT `+scopeSQL("$1::timestamptz"), scope).Scan(&rep.IssuesOutOfScope); err != nil {
			return rep, err
		}
	}
	if opt.Events {
		if err := importEvents(ctx, tx, opt.Since, &rep); err != nil {
			return rep, err
		}
		if !opt.Since.IsZero() {
			if err := importOlderUsers(ctx, tx, opt.Since, &rep); err != nil {
				return rep, err
			}
		}
	}
	for _, s := range steps {
		if s.name >= "20" {
			if err := run(s); err != nil {
				return rep, err
			}
		}
	}
	files, err := fileIndex(ctx, tx, opt.Scope)
	if err != nil {
		return rep, err
	}
	rep.FileIndex = len(files)
	syms, err := symIndex(ctx, tx)
	if err != nil {
		return rep, err
	}
	var subset *SubsetStats
	if opt.SymbolSubset {
		if opt.Scope.IsZero() {
			return rep, errors.New("a symbol subset needs a --since scope")
		}
		sel, st, err := SymbolSubset(ctx, tx, opt.Scope, opt.SymbolBatches)
		if err != nil {
			return rep, err
		}
		syms, subset = subsetIndex(syms, sel), &st
	}
	details, _ := json.Marshal(map[string]any{
		"tables": rep.Tables, "events": rep.Events.Inserted, "fingerprints": rep.Fingerprints.Registered,
		"conflicts": len(rep.Fingerprints.Conflicts),
	})
	if rep.Written() > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO audit_log (actor, action, object_type, details)
			VALUES ('system:import-crashlite', 'import.crashlite', 'import', $1::jsonb)`, string(details)); err != nil {
			return rep, err
		}
	}
	if !opt.DryRun {
		if err := tx.Commit(ctx); err != nil {
			return rep, err
		}
	}
	// Files after the commit: an attachment row whose file is not there yet
	// reads as missing until the copy finishes (or is re-run). Symbols get
	// their rows from Put, so they appear with their file.
	filter := debugfiles.FilterFromEnv(os.LookupEnv)
	if opt.Filter != nil {
		filter = *opt.Filter
	}
	switch {
	case opt.SourceTar != "":
		si := newSymImporter(ctx, opt.DataDir, pool, filter, opt.DryRun, syms, opt.SourceTar)
		st, err := copyFromTar(files, opt.SourceTar, opt.DataDir, opt.DryRun, si)
		rep.Files, rep.Symbols = &st, si.finish()
		rep.Symbols.Subset = subset
		if err != nil {
			return rep, err
		}
	case opt.SourceDir != "":
		st, err := CopyFromDir(files, opt.SourceDir, opt.DataDir, opt.DryRun)
		rep.Files = &st
		if err != nil {
			return rep, err
		}
		si := newSymImporter(ctx, opt.DataDir, pool, filter, opt.DryRun, syms, opt.SourceDir)
		err = si.importSymbolsFromDir(ctx, opt.SourceDir)
		rep.Symbols = si.finish()
		rep.Symbols.Subset = subset
		if err != nil {
			return rep, err
		}
	default:
		rep.Symbols = &SymbolReport{NotImported: true, Index: len(syms), Subset: subset}
	}
	return rep, nil
}

// preflight refuses to run without the legacy schema, or when a project the
// import would write into already has hachi-native issues (shadow traffic):
// their short numbers would collide. Runbook: clear those first.
func preflight(ctx context.Context, tx pgx.Tx) error {
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('legacy_crashlite.projects') IS NOT NULL`).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("schema legacy_crashlite not found: restore the dump first (scripts/import-crashlite.sh)")
	}
	rows, err := tx.Query(ctx, `
		SELECT p.slug, count(*) FROM legacy_crashlite.projects lp
		JOIN projects p ON p.sentry_project = lp.id::text OR p.slug = lp.slug
		JOIN issues i ON i.project_id = p.id AND i.legacy_id IS NULL
		GROUP BY p.slug ORDER BY p.slug`)
	if err != nil {
		return err
	}
	var bad []string
	for rows.Next() {
		var slug string
		var n int64
		if err := rows.Scan(&slug, &n); err != nil {
			rows.Close()
			return err
		}
		bad = append(bad, fmt.Sprintf("%s (%d)", slug, n))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(bad) > 0 {
		return fmt.Errorf("projects already have issues not imported from crashlite: %s; clear their crash data first",
			strings.Join(bad, ", "))
	}
	return nil
}

// fileIndex lists crashlite's attachments received at or after scope (zero =
// all), like sql/13_attachments.sql.
func fileIndex(ctx context.Context, tx pgx.Tx, scope time.Time) ([]FileEntry, error) {
	rows, err := tx.Query(ctx, `
		SELECT 'attachments/' || project_id || '/' || id, size FROM legacy_crashlite.crashlite_attachments
		WHERE $1::timestamptz IS NULL OR created_at >= $1
		ORDER BY 1`, nullTime(scope))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (FileEntry, error) {
		var e FileEntry
		err := r.Scan(&e.RelPath, &e.Size)
		return e, err
	})
}

// issueRef is an imported issue.
type issueRef struct {
	ID, ProjectID, ShortNumber int64
	ShortID                    string
	FirstSeen                  time.Time
}

func loadIssues(ctx context.Context, q pg.Querier) (map[string]issueRef, error) {
	rows, err := q.Query(ctx, `
		SELECT i.legacy_id::text, i.id, i.project_id, i.short_number, p.short_prefix, i.first_seen
		FROM issues i JOIN projects p ON p.id = i.project_id WHERE i.legacy_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]issueRef{}
	for rows.Next() {
		var legacy, prefix string
		var r issueRef
		if err := rows.Scan(&legacy, &r.ID, &r.ProjectID, &r.ShortNumber, &prefix, &r.FirstSeen); err != nil {
			return nil, err
		}
		r.ShortID = fmt.Sprintf("%s-%d", prefix, r.ShortNumber)
		out[legacy] = r
	}
	return out, rows.Err()
}

func loadProjects(ctx context.Context, q pg.Querier) (map[string]int64, error) {
	rows, err := q.Query(ctx, `SELECT lp.id::text, p.id FROM legacy_crashlite.projects lp JOIN projects p ON p.sentry_project = lp.id::text`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var k string
		var v int64
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// legacyEvent is one crashlite event, payload with user.ip_address removed.
type legacyEvent struct {
	Project, EventID, Issue string
	TS, Received            time.Time
	Payload                 []byte
}

const pageSize = 200

// legacyEvents pages through legacy_crashlite.events with since ≤ timestamp
// < until (zero = unbounded), oldest first; fn gets each page.
func legacyEvents(ctx context.Context, q pg.Querier, since, until time.Time, fn func([]legacyEvent) error) error {
	var afterTS time.Time
	afterID := "00000000-0000-0000-0000-000000000000"
	sinceArg, untilArg := nullTime(since), nullTime(until)
	for {
		rows, err := q.Query(ctx, `
			SELECT e.id::text, e.project_id::text, e.event_id, COALESCE(e.issue_id::text, ''), e."timestamp", e.received_at,
			       (e.payload #- '{user,ip_address}')::text
			FROM legacy_crashlite.events e
			WHERE e.event_id IS NOT NULL AND ($1::timestamptz IS NULL OR e."timestamp" >= $1)
			  AND ($5::timestamptz IS NULL OR e."timestamp" < $5)
			  AND (e."timestamp", e.id) > ($2, $3::uuid)
			ORDER BY e."timestamp", e.id LIMIT $4`, sinceArg, afterTS, afterID, pageSize, untilArg)
		if err != nil {
			return err
		}
		var page []legacyEvent
		for rows.Next() {
			var id, payload string
			var e legacyEvent
			if err := rows.Scan(&id, &e.Project, &e.EventID, &e.Issue, &e.TS, &e.Received, &payload); err != nil {
				rows.Close()
				return err
			}
			e.Payload = []byte(payload)
			page = append(page, e)
			afterTS, afterID = e.TS, id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		if err := fn(page); err != nil {
			return err
		}
		if len(page) < pageSize {
			return nil
		}
	}
}

// groupEvent runs hachi's grouping on a stored (already symbolicated) payload.
func groupEvent(payload []byte) (*sentryevent.Event, grouping.Result, error) {
	ev, err := sentryevent.Parse(payload)
	if err != nil {
		return nil, grouping.Result{}, err
	}
	in, err := grouping.ParseSentryEvent(payload)
	if err != nil {
		return nil, grouping.Result{}, err
	}
	return ev, grouping.Compute(in), nil
}

func fingerprintSource(r grouping.Result) string {
	if r.Variant == grouping.VariantCustom {
		return "custom"
	}
	return "computed"
}

// importEvents converts legacy events into crash_events (promoted columns by
// crash.Promote, the pipeline's own code), registers each event's hachi
// fingerprint on its old issue, and fills missing culprits.
func importEvents(ctx context.Context, tx pgx.Tx, since time.Time, rep *Report) error {
	projects, err := loadProjects(ctx, tx)
	if err != nil {
		return err
	}
	issues, err := loadIssues(ctx, tx)
	if err != nil {
		return err
	}
	var lo, hi *time.Time
	if err := tx.QueryRow(ctx, `SELECT min("timestamp"), max("timestamp") FROM legacy_crashlite.events
		WHERE event_id IS NOT NULL AND ($1::timestamptz IS NULL OR "timestamp" >= $1)`, nullTime(since)).Scan(&lo, &hi); err != nil {
		return err
	}
	if lo == nil {
		return nil
	}
	if _, err := pg.EnsureCrashEventPartitions(ctx, tx, *lo, *hi); err != nil {
		return err
	}
	type culprit struct {
		ts time.Time
		g  grouping.Result
	}
	newest := map[int64]culprit{}
	var claims []Claim
	err = legacyEvents(ctx, tx, since, time.Time{}, func(page []legacyEvent) error {
		for _, e := range page {
			rep.Events.Scanned++
			pid, ok := projects[e.Project]
			if !ok {
				continue
			}
			ev, g, err := groupEvent(e.Payload)
			if err != nil {
				rep.Events.Bad++
				continue
			}
			var issueID *int64
			ref, hasIssue := issues[e.Issue]
			if hasIssue {
				issueID = &ref.ID
			} else {
				rep.Events.NoIssue++
			}
			p := crash.Promote(ev)
			sym := crash.SymbolicationState(ev)
			tag, err := tx.Exec(ctx, `
				INSERT INTO crash_events (project_id, event_id, ts, received_at, issue_id, fingerprint, release, dist,
					environment, platform, level, distinct_id, session_id, os, os_version, device_model, app_version, build,
					sdk_name, sdk_version, symbolication, payload)
				SELECT $1, $2::uuid, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, ''), NULLIF($10, ''), $11,
					NULLIF($12, ''), NULLIF($13, ''), NULLIF($14, ''), NULLIF($15, ''), NULLIF($16, ''), NULLIF($17, ''),
					NULLIF($18, ''), NULLIF($19, ''), NULLIF($20, ''), NULLIF($21, ''), $22::jsonb
				WHERE NOT EXISTS (SELECT 1 FROM crash_events WHERE project_id = $1 AND event_id = $2::uuid)
				ON CONFLICT DO NOTHING`,
				pid, e.EventID, e.TS, e.Received, issueID, g.Fingerprint, p.Release, p.Dist, p.Environment, p.Platform,
				p.Level, p.DistinctID, p.SessionID, p.OS, p.OSVersion, p.DeviceModel, p.AppVersion, p.Build,
				p.SDKName, p.SDKVersion, sym, string(e.Payload))
			if err != nil {
				return fmt.Errorf("event %s: %w", e.EventID, err)
			}
			if tag.RowsAffected() == 1 {
				rep.Events.Inserted++
			} else {
				rep.Events.Existing++
			}
			if !hasIssue {
				continue
			}
			claims = append(claims, Claim{
				ProjectID: pid, Fingerprint: g.Fingerprint, Source: fingerprintSource(g), IssueID: ref.ID,
				ShortID: ref.ShortID, FirstSeen: ref.FirstSeen, ShortNumber: ref.ShortNumber,
			})
			if crash.Readable(sym) && g.Culprit != "" {
				if c, ok := newest[ref.ID]; !ok || !e.TS.Before(c.ts) {
					newest[ref.ID] = culprit{e.TS, g}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := registerFingerprints(ctx, tx, claims, issues, rep); err != nil {
		return err
	}
	for id, c := range newest {
		md, err := json.Marshal(c.g.Metadata)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE issues SET culprit = $2, metadata = $3::jsonb || metadata
			WHERE id = $1 AND culprit IS NULL`, id, c.g.Culprit, string(md))
		if err != nil {
			return err
		}
		rep.Culprits += int(tag.RowsAffected())
	}
	return nil
}

// issueInScope is the Scope rule for a crashlite issue i (sql/08_issues.sql
// has the same): seen at or after :since, or holding an event that is.
const issueInScope = `(:since IS NULL OR i.last_seen >= :since
	OR EXISTS (SELECT 1 FROM legacy_crashlite.events e WHERE e.issue_id = i.id AND e."timestamp" >= :since))`

func scopeSQL(arg string) string { return strings.ReplaceAll(issueInScope, ":since", arg) }

// importOlderUsers: when only the events since `before` are imported, an
// imported issue's affected users still come from all its crashlite events,
// so user_count keeps crashlite's cumulative number (event_count and
// first_seen are copied as they are) and a user seen before the window is not
// counted as new when it crashes again. The pipeline's own rule: user.id.
func importOlderUsers(ctx context.Context, tx pgx.Tx, before time.Time, rep *Report) error {
	issues, err := loadIssues(ctx, tx)
	if err != nil {
		return err
	}
	var n int64
	err = legacyEvents(ctx, tx, time.Time{}, before, func(page []legacyEvent) error {
		for _, e := range page {
			ref, ok := issues[e.Issue]
			if !ok {
				continue
			}
			ev, err := sentryevent.Parse(e.Payload)
			if err != nil {
				continue
			}
			id := crash.Promote(ev).DistinctID
			if id == "" {
				continue
			}
			tag, err := tx.Exec(ctx, `INSERT INTO issue_users (issue_id, distinct_id, first_seen) VALUES ($1, $2, $3)
				ON CONFLICT (issue_id, distinct_id) DO UPDATE SET first_seen = EXCLUDED.first_seen
				WHERE issue_users.first_seen > EXCLUDED.first_seen`, ref.ID, id, e.TS)
			if err != nil {
				return err
			}
			n += tag.RowsAffected()
		}
		return nil
	})
	if err != nil {
		return err
	}
	rep.Tables = append(rep.Tables, TableCount{Step: "20_issue_users_older_events", Rows: n})
	return nil
}

func registerFingerprints(ctx context.Context, tx pgx.Tx, claims []Claim, issues map[string]issueRef, rep *Report) error {
	winners, conflicts := ResolveClaims(claims)
	rep.Fingerprints.Distinct = len(winners)
	rep.Fingerprints.Conflicts = append(rep.Fingerprints.Conflicts, conflicts...)
	shortByID := map[int64]string{}
	for _, r := range issues {
		shortByID[r.ID] = r.ShortID
	}
	for _, w := range winners {
		var owner int64
		err := tx.QueryRow(ctx, `
			INSERT INTO issue_fingerprints (project_id, fingerprint, issue_id, source) VALUES ($1, $2, $3, $4)
			ON CONFLICT (project_id, fingerprint) DO NOTHING RETURNING issue_id`,
			w.ProjectID, w.Fingerprint, w.IssueID, w.Source).Scan(&owner)
		switch {
		case err == nil:
			rep.Fingerprints.Registered++
			continue
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT issue_id FROM issue_fingerprints WHERE project_id = $1 AND fingerprint = $2`,
			w.ProjectID, w.Fingerprint).Scan(&owner); err != nil {
			return err
		}
		if owner == w.IssueID {
			rep.Fingerprints.Existing++
			continue
		}
		kept := shortByID[owner]
		if kept == "" {
			kept = fmt.Sprintf("issue %d", owner)
		}
		rep.Fingerprints.Conflicts = append(rep.Fingerprints.Conflicts, FingerprintConflict{
			ProjectID: w.ProjectID, Fingerprint: w.Fingerprint, Kept: kept, Lost: w.ShortID, Events: w.Events,
			Reason: "fingerprint already registered in hachi to another issue",
		})
	}
	return nil
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
