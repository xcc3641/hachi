// Package privacy deletes one person (M6-1): their analytics events,
// profiles and aliases (ClickHouse + Postgres), their crash events with
// attachments and issue_users rows, and optionally rewrites the Parquet
// exports that held them. Raw ids never leave this package into storage:
// tombstones (deleted_users), the audit row and ClickHouse predicates use
// IDHash.
package privacy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/jobs"
	"github.com/xcc3641/hachi/internal/store/ch"
)

// Deps are the stores. CH nil = the ClickHouse half fails (reported, the
// Postgres half still runs; re-run later). Export nil = no --rewrite-exports.
type Deps struct {
	PG      *pgxpool.Pool
	CH      driver.Conn
	DataDir string             // HACHI_DATA_DIR (attachment files)
	Export  *jobs.ExportConfig // HACHI_EXPORT_*
	Log     *slog.Logger
}

// Options of one deletion.
type Options struct {
	DryRun         bool          // count only
	IncludeTarget  bool          // see IDRule
	RewriteExports bool          // re-export the Tokyo days (and issues snapshot) that held the person
	Actor          string        // audit_log.actor; default "cli:server"
	Timeout        time.Duration // ClickHouse mutation wait; default 5 minutes
}

// Report is what was (or, with DryRun, would be) deleted.
type Report struct {
	Project       string   `json:"project"`
	DryRun        bool     `json:"dry_run"`
	Rule          string   `json:"rule"`
	IDs           []string `json:"ids"` // printed to the operator only, never stored
	Target        string   `json:"target,omitempty"`
	GivenSHA256   string   `json:"distinct_id_sha256"`
	IncludeTarget bool     `json:"include_target"`

	ClickHouse CHCounts `json:"clickhouse"`
	Postgres   PGCounts `json:"postgres"`

	// Tokyo days whose export files held the person (Mixpanel imports are
	// never exported). FirstMs / LastMs: their events' ts range.
	EventDays []string `json:"event_days"`
	CrashDays []string `json:"crash_days"`
	FirstMs   int64    `json:"first_ms,omitempty"`
	LastMs    int64    `json:"last_ms,omitempty"`
	Rewritten []string `json:"rewritten,omitempty"`

	Manual      []string `json:"manual"`       // 需人工处理: copies hachi does not own
	KnownLimits []string `json:"known_limits"` // what this deletion cannot do
	AuditID     int64    `json:"audit_id,omitempty"`
	Errors      []string `json:"errors,omitempty"`
}

// CHCounts: rows matched in ClickHouse. Events counts distinct event_id.
type CHCounts struct {
	Events          uint64 `json:"events"`
	MixpanelEvents  uint64 `json:"mixpanel_imported_events"` // part of Events
	ProfileRows     uint64 `json:"profile_rows"`
	AliasRows       uint64 `json:"alias_rows"`
	RemainingEvents uint64 `json:"remaining_events"` // after the delete (should be 0)
}

// PGCounts: rows matched in Postgres, plus attachment files.
type PGCounts struct {
	Profiles        int64 `json:"profiles"`
	Aliases         int64 `json:"aliases"`
	CrashEvents     int64 `json:"crash_events"`
	IssueUsers      int64 `json:"issue_users"`
	Issues          int64 `json:"issues_user_count_fixed"`
	Attachments     int64 `json:"attachments"`
	AttachmentBytes int64 `json:"attachment_bytes"`
	Tombstones      int64 `json:"tombstones"`
}

var manual = []string{
	"data-lake: any copy of hachi's export files (data/hachi/raw is a mount of <export>/events and is rewritten in place only with --rewrite-exports; copies or snapshots elsewhere are not)",
	"data-lake: the original Mixpanel files (data/mixpanel/raw) still hold the person's Mixpanel-era events",
	"Mixpanel itself (the project's data there) and the old crashlite database / dumps",
	"backups of hachi's Postgres / ClickHouse / data dir taken before this deletion",
}

var knownLimits = []string{
	"daily_users (active-user rollup) keeps uniq states: a hash sketch per hour bucket, not ids; one person cannot be removed from it or read back from it",
	"records still waiting in the disk queues (≤ 24 h) are written after this: profile operations and identifies older than the deletion are dropped by the deleted_users tombstones, but analytics / crash events land again — run the same delete-user once the queues have drained (it reuses this run's id hashes from audit_log)",
	"issues keep event_count (cumulative, like retention); user_count is corrected; issues themselves stay",
	"a later `hachi admin import mixpanel` of the same history brings the Mixpanel-era events back",
}

// DeleteUser deletes (or with DryRun counts) one person of project (slug or
// id). Postgres goes first in one transaction (rows, tombstones, audit row);
// then ClickHouse mutations, waited for; then, if asked, the exports. An
// error after the Postgres commit is in Report.Errors and returned: re-run
// the same command to finish.
func DeleteUser(ctx context.Context, d Deps, project, distinctID string, o Options) (Report, error) {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if o.Actor == "" {
		o.Actor = "cli:server"
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Minute
	}
	rep := Report{DryRun: o.DryRun, Rule: IDRule, GivenSHA256: IDHash(distinctID), IncludeTarget: o.IncludeTarget,
		Manual: manual, KnownLimits: knownLimits}
	if distinctID == "" {
		return rep, errors.New("privacy: empty distinct id")
	}
	pid, slug, err := resolveProject(ctx, d.PG, project)
	if err != nil {
		return rep, err
	}
	rep.Project = slug

	set, err := loadIDSet(ctx, d.PG, pid, distinctID, o.IncludeTarget)
	if err != nil {
		return rep, err
	}
	rep.IDs, rep.Target = set.IDs, set.Target
	hashes, err := withPriorHashes(ctx, d.PG, pid, rep.GivenSHA256, Hashes(set.IDs))
	if err != nil {
		return rep, err
	}

	crashIDs, crashDays, err := pgCount(ctx, d.PG, pid, set.IDs, &rep.Postgres)
	if err != nil {
		return rep, err
	}
	rep.CrashDays = crashDays
	chErr := chCount(ctx, d.CH, pid, hashes, &rep)
	if chErr != nil {
		rep.Errors = append(rep.Errors, "clickhouse count: "+chErr.Error())
	}
	if o.DryRun {
		return rep, nil
	}

	if err := pgDelete(ctx, d, pid, set, hashes, crashIDs, o, &rep); err != nil {
		return rep, err
	}
	if err := chDelete(ctx, d.CH, pid, hashes, o.Timeout, &rep); err != nil {
		rep.Errors = append(rep.Errors, "clickhouse delete: "+err.Error())
	}
	if o.RewriteExports && len(rep.Errors) == 0 {
		if err := rewriteExports(ctx, d, &rep); err != nil {
			rep.Errors = append(rep.Errors, "rewrite exports: "+err.Error())
		}
	}
	if err := finishAudit(ctx, d.PG, &rep); err != nil {
		rep.Errors = append(rep.Errors, "audit: "+err.Error())
	}
	if len(rep.Errors) > 0 {
		return rep, fmt.Errorf("privacy: incomplete, re-run to finish: %s", strings.Join(rep.Errors, "; "))
	}
	return rep, nil
}

func resolveProject(ctx context.Context, pool *pgxpool.Pool, ref string) (int64, string, error) {
	var id int64
	var slug string
	err := pool.QueryRow(ctx, `SELECT id, slug FROM projects WHERE slug = $1 OR id::text = $1 ORDER BY slug = $1 DESC LIMIT 1`, ref).Scan(&id, &slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", fmt.Errorf("privacy: no project %q", ref)
	}
	return id, slug, err
}

func loadIDSet(ctx context.Context, pool *pgxpool.Pool, pid int64, given string, includeTarget bool) (IDSet, error) {
	load := func(ids []string) ([]AliasRow, error) {
		rows, err := pool.Query(ctx, `SELECT anon_id, distinct_id FROM aliases
WHERE project_id = $1 AND (anon_id = ANY($2) OR distinct_id = ANY($2)) ORDER BY anon_id`, pid, ids)
		if err != nil {
			return nil, fmt.Errorf("privacy: aliases: %w", err)
		}
		return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AliasRow, error) {
			var a AliasRow
			return a, r.Scan(&a.Anon, &a.Distinct)
		})
	}
	rows, err := load([]string{given})
	if err != nil {
		return IDSet{}, err
	}
	set := ResolveIDs(given, rows, false)
	if includeTarget && set.Target != "" {
		if rows, err = load([]string{given, set.Target}); err != nil {
			return IDSet{}, err
		}
		set = ResolveIDs(given, rows, true)
	}
	return set, nil
}

// withPriorHashes adds the id hashes of earlier delete_user runs for the
// same given id: their aliases are gone from Postgres, but queued events of
// those ids may have landed in ClickHouse since.
func withPriorHashes(ctx context.Context, pool *pgxpool.Pool, pid int64, given string, hashes []string) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT details->'ids_sha256' FROM audit_log
WHERE action = 'delete_user' AND project_id = $1 AND object_id = $2 AND details ? 'ids_sha256'`, pid, given)
	if err != nil {
		return nil, fmt.Errorf("privacy: audit_log: %w", err)
	}
	prior, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	if err != nil {
		return nil, fmt.Errorf("privacy: audit_log: %w", err)
	}
	m := map[string]bool{}
	for _, h := range hashes {
		m[h] = true
	}
	for _, hs := range prior {
		for _, h := range hs {
			if validHash(h) {
				m[h] = true
			}
		}
	}
	out := make([]string, 0, len(m))
	for h := range m {
		out = append(out, h)
	}
	sort.Strings(out)
	return out, nil
}

func validHash(h string) bool {
	if len(h) != 64 {
		return false
	}
	for _, c := range h {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// pgCount fills the Postgres counts and returns the crash event ids (32 hex)
// and their Tokyo days.
func pgCount(ctx context.Context, pool *pgxpool.Pool, pid int64, ids []string, c *PGCounts) ([]string, []string, error) {
	q := func(dst *int64, sql string, args ...any) error {
		if err := pool.QueryRow(ctx, sql, args...).Scan(dst); err != nil {
			return fmt.Errorf("privacy: count: %w", err)
		}
		return nil
	}
	if err := q(&c.Profiles, `SELECT count(*) FROM profiles WHERE project_id = $1 AND distinct_id = ANY($2)`, pid, ids); err != nil {
		return nil, nil, err
	}
	if err := q(&c.Aliases, `SELECT count(*) FROM aliases WHERE project_id = $1 AND (anon_id = ANY($2) OR distinct_id = ANY($2))`, pid, ids); err != nil {
		return nil, nil, err
	}
	if err := pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT iu.issue_id) FROM issue_users iu JOIN issues i ON i.id = iu.issue_id
WHERE i.project_id = $1 AND iu.distinct_id = ANY($2)`, pid, ids).Scan(&c.IssueUsers, &c.Issues); err != nil {
		return nil, nil, fmt.Errorf("privacy: count: %w", err)
	}
	rows, err := pool.Query(ctx, `SELECT replace(event_id::text, '-', ''), to_char(ts AT TIME ZONE 'Asia/Tokyo', 'YYYY-MM-DD')
FROM crash_events WHERE project_id = $1 AND distinct_id = ANY($2)`, pid, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("privacy: crash events: %w", err)
	}
	var eids []string
	days := map[string]bool{}
	for rows.Next() {
		var id, day string
		if err := rows.Scan(&id, &day); err != nil {
			rows.Close()
			return nil, nil, err
		}
		eids = append(eids, id)
		days[day] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	c.CrashEvents = int64(len(eids))
	uuids := make([]string, len(eids))
	for i, e := range eids {
		uuids[i] = e[:8] + "-" + e[8:12] + "-" + e[12:16] + "-" + e[16:20] + "-" + e[20:]
	}
	if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(sum(size), 0)::bigint FROM attachments WHERE project_id = $1 AND event_id = ANY($2::uuid[])`,
		pid, uuids).Scan(&c.Attachments, &c.AttachmentBytes); err != nil {
		return nil, nil, fmt.Errorf("privacy: count attachments: %w", err)
	}
	return eids, sortedKeys(days), nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// pgDelete is one transaction under the exclusive deletion lock: rows,
// attachment files (last, just before commit), tombstones, the audit row.
func pgDelete(ctx context.Context, d Deps, pid int64, set IDSet, hashes, crashIDs []string, o Options, rep *Report) error {
	tx, err := d.PG.Begin(ctx)
	if err != nil {
		return fmt.Errorf("privacy: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
		return fmt.Errorf("privacy: lock: %w", err)
	}
	c := &rep.Postgres
	exec := func(dst *int64, sql string, args ...any) error {
		tag, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			return fmt.Errorf("privacy: delete: %w", err)
		}
		*dst = tag.RowsAffected()
		return nil
	}
	ids := set.IDs
	if err := exec(&c.Profiles, `DELETE FROM profiles WHERE project_id = $1 AND distinct_id = ANY($2)`, pid, ids); err != nil {
		return err
	}
	if err := exec(&c.Aliases, `DELETE FROM aliases WHERE project_id = $1 AND (anon_id = ANY($2) OR distinct_id = ANY($2))`, pid, ids); err != nil {
		return err
	}
	if err := exec(&c.CrashEvents, `DELETE FROM crash_events WHERE project_id = $1 AND distinct_id = ANY($2)`, pid, ids); err != nil {
		return err
	}
	// issue_users → user_count - n per issue; event_count stays (cumulative).
	rows, err := tx.Query(ctx, `
WITH gone AS (
  DELETE FROM issue_users iu USING issues i
  WHERE iu.issue_id = i.id AND i.project_id = $1 AND iu.distinct_id = ANY($2)
  RETURNING iu.issue_id
), n AS (SELECT issue_id, count(*) AS n FROM gone GROUP BY issue_id)
UPDATE issues SET user_count = GREATEST(user_count - n.n, 0) FROM n WHERE issues.id = n.issue_id
RETURNING n.n`, pid, ids)
	if err != nil {
		return fmt.Errorf("privacy: issue_users: %w", err)
	}
	ns, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("privacy: issue_users: %w", err)
	}
	c.Issues, c.IssueUsers = int64(len(ns)), 0
	for _, n := range ns {
		c.IssueUsers += n
	}
	if err := exec(&c.Tombstones, `
INSERT INTO deleted_users (project_id, id_sha256, deleted_at)
SELECT $1, h, now() FROM unnest($2::text[]) AS u(h) ORDER BY h
ON CONFLICT (project_id, id_sha256) DO UPDATE SET deleted_at = GREATEST(deleted_users.deleted_at, EXCLUDED.deleted_at)`,
		pid, Hashes(ids)); err != nil {
		return err
	}
	details, _ := json.Marshal(map[string]any{
		"ids_sha256": hashes, "include_target": o.IncludeTarget, "postgres": c, "clickhouse_planned": rep.ClickHouse,
	})
	if err := tx.QueryRow(ctx, `INSERT INTO audit_log (actor, action, project_id, object_type, object_id, details)
VALUES ($1, 'delete_user', $2, 'person', $3, $4::jsonb) RETURNING id`, o.Actor, pid, rep.GivenSHA256, string(details)).Scan(&rep.AuditID); err != nil {
		return fmt.Errorf("privacy: audit: %w", err)
	}
	if len(crashIDs) > 0 {
		files, size, err := attachments.New(d.DataDir, tx, attachments.Options{}).DeleteForEvents(ctx, pid, crashIDs)
		if err != nil {
			return fmt.Errorf("privacy: attachments: %w", err)
		}
		c.Attachments, c.AttachmentBytes = int64(files), size
	} else {
		c.Attachments, c.AttachmentBytes = 0, 0
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("privacy: commit: %w", err)
	}
	return nil
}

// finishAudit records the ClickHouse result, rewrites and errors on the
// audit row written by pgDelete.
func finishAudit(ctx context.Context, pool *pgxpool.Pool, rep *Report) error {
	extra, _ := json.Marshal(map[string]any{"clickhouse": rep.ClickHouse, "rewritten": len(rep.Rewritten), "errors": rep.Errors})
	_, err := pool.Exec(context.WithoutCancel(ctx), `UPDATE audit_log SET details = details || $2::jsonb WHERE id = $1`, rep.AuditID, string(extra))
	return err
}

// --- ClickHouse ---

// hashIn renders `lower(hex(SHA256(col))) IN ('…', …)`. Hashes are 64 hex
// (checked), so inlining them is safe; raw ids never reach ClickHouse (its
// query log and system.mutations keep statement text).
func hashIn(col string, hashes []string) string {
	q := make([]string, 0, len(hashes))
	for _, h := range hashes {
		if validHash(h) {
			q = append(q, "'"+h+"'")
		}
	}
	if len(q) == 0 {
		q = append(q, "''")
	}
	return "lower(hex(SHA256(" + col + "))) IN (" + strings.Join(q, ", ") + ")"
}

// Where clauses per table, also the mutation predicates.
func chWhere(pid int64, hashes []string) map[string]string {
	p := "project_id = " + strconv.FormatInt(pid, 10) + " AND "
	return map[string]string{
		"events":   p + hashIn("distinct_id", hashes),
		"profiles": p + hashIn("distinct_id", hashes),
		"aliases":  p + "(" + hashIn("anon_id", hashes) + " OR " + hashIn("distinct_id", hashes) + ")",
	}
}

// Statements is the ClickHouse half of the plan, in execution order.
func Statements(pid int64, hashes []string) []string {
	w := chWhere(pid, hashes)
	return []string{
		"ALTER TABLE events DELETE WHERE " + w["events"],
		"ALTER TABLE profiles DELETE WHERE " + w["profiles"],
		"ALTER TABLE aliases DELETE WHERE " + w["aliases"],
	}
}

var chTables = []string{"events", "profiles", "aliases"}

func chCount(ctx context.Context, conn driver.Conn, pid int64, hashes []string, rep *Report) error {
	if conn == nil {
		return errors.New("no ClickHouse connection")
	}
	w := chWhere(pid, hashes)
	c := &rep.ClickHouse
	var first, last time.Time
	if err := conn.QueryRow(ctx, `SELECT uniqExact(event_id), uniqExactIf(event_id, import_source = 'mixpanel'), min(ts), max(ts) FROM events WHERE `+w["events"]+
		` SETTINGS max_threads = 2`).Scan(&c.Events, &c.MixpanelEvents, &first, &last); err != nil {
		return err
	}
	if c.Events > 0 {
		rep.FirstMs, rep.LastMs = first.UnixMilli(), last.UnixMilli()
	}
	rows, err := conn.Query(ctx, `SELECT DISTINCT toString(toDate(ts, 'Asia/Tokyo')) AS d FROM events WHERE `+w["events"]+
		` AND import_source != 'mixpanel' ORDER BY d SETTINGS max_threads = 2`)
	if err != nil {
		return err
	}
	rep.EventDays = rep.EventDays[:0]
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return err
		}
		rep.EventDays = append(rep.EventDays, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := conn.QueryRow(ctx, `SELECT count() FROM profiles WHERE `+w["profiles"]).Scan(&c.ProfileRows); err != nil {
		return err
	}
	return conn.QueryRow(ctx, `SELECT count() FROM aliases WHERE `+w["aliases"]).Scan(&c.AliasRows)
}

// chDelete runs the mutations, waits for them, reloads the alias
// dictionaries and checks nothing is left. A row can come back while it runs
// (a projector round that read Postgres just before the commit), so it
// checks and repeats up to three times.
func chDelete(ctx context.Context, conn driver.Conn, pid int64, hashes []string, timeout time.Duration, rep *Report) error {
	if conn == nil {
		return errors.New("no ClickHouse connection")
	}
	marker := hashes[0]
	w := chWhere(pid, hashes)
	for round := 1; ; round++ {
		for i, stmt := range Statements(pid, hashes) {
			if err := conn.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("%s: %w", chTables[i], err)
			}
		}
		for _, t := range chTables {
			if err := waitMutation(ctx, conn, t, marker, timeout); err != nil {
				return err
			}
		}
		if err := ch.ReloadAliases(ctx, conn); err != nil {
			rep.Errors = append(rep.Errors, "reload dict_alias (refreshes itself within 60 s): "+err.Error())
		}
		left := uint64(0)
		for _, t := range chTables {
			var n uint64
			if err := conn.QueryRow(ctx, `SELECT count() FROM `+t+` WHERE `+w[t]).Scan(&n); err != nil {
				return err
			}
			if t == "events" {
				rep.ClickHouse.RemainingEvents = n
			}
			left += n
		}
		if left == 0 {
			return nil
		}
		if round == 3 {
			return fmt.Errorf("%d rows still match after 3 rounds", left)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second): // one projector interval
		}
	}
}

// waitMutation polls system.mutations until the mutation on table whose
// command contains marker (a hash only this deletion uses) is done.
func waitMutation(ctx context.Context, conn driver.Conn, table, marker string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var pending uint64
		var reason string
		if err := conn.QueryRow(ctx, `SELECT count(), any(latest_fail_reason) FROM system.mutations
WHERE database = currentDatabase() AND table = ? AND is_done = 0 AND position(command, ?) > 0`, table, marker).Scan(&pending, &reason); err != nil {
			return fmt.Errorf("system.mutations: %w", err)
		}
		if pending == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("mutation on %s not done after %s (last failure: %q)", table, timeout, reason)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// --- exports ---

// rewriteExports re-exports the Tokyo days that held the person, where a
// file for the day exists, under each exporter's lease; and the issues
// snapshot (user_count changed) when it exists.
func rewriteExports(ctx context.Context, d Deps, rep *Report) error {
	if d.Export == nil {
		return errors.New("no export configuration")
	}
	c := *d.Export
	jd := jobs.Deps{PG: d.PG, CH: d.CH, Log: d.Log}
	existing := func(dir string, days []string) []jobs.Day {
		var out []jobs.Day
		for _, s := range days {
			day, err := jobs.ParseDay(s)
			if err != nil {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, day.FileName())); err == nil {
				out = append(out, day)
			}
		}
		return out
	}
	withLease := func(name string, fn func() ([]jobs.FileResult, error)) error {
		lease, err := jobs.AcquireLease(ctx, d.PG, name, jobs.DefaultOwner(), jobs.DefaultLeaseTTL, false)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		stop := lease.Keep(func() {})
		defer func() {
			stop()
			_ = lease.Release(context.WithoutCancel(ctx))
		}()
		res, err := fn()
		for _, r := range res {
			rep.Rewritten = append(rep.Rewritten, r.File)
		}
		return err
	}
	if days := existing(c.EventsDir(), rep.EventDays); len(days) > 0 {
		if err := withLease(jobs.EventsExportJob, func() ([]jobs.FileResult, error) { return c.Events(jd).Export(ctx, days) }); err != nil {
			return err
		}
	}
	days := existing(c.CrashEventsDir(), rep.CrashDays)
	_, statErr := os.Stat(filepath.Join(c.IssuesDir(), jobs.IssuesFile))
	if len(days) > 0 || statErr == nil {
		return withLease(jobs.CrashExportJob, func() ([]jobs.FileResult, error) { return c.Crash(jd).Export(ctx, days) })
	}
	return nil
}
