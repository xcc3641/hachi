package jobs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/store/pg"
)

// RetentionOptions configure a retention pass.
type RetentionOptions struct {
	PG      *pgxpool.Pool
	CH      driver.Conn // nil: the analytics part is skipped (reported)
	Ready   Waiter      // ClickHouse migrations done; nil = do not wait
	DataDir string      // HACHI_DATA_DIR (attachments, debug files)
	// ExportDirs hold daily export files (events, crash_events) that expire
	// with the event retention. Empty: export files are not touched.
	ExportDirs []string
	Log        *slog.Logger
	Now        func() time.Time
}

// Retention runs the retention pass (job "retention", hachi admin retention run).
type Retention struct{ o RetentionOptions }

// NewRetention builds the pass.
func NewRetention(o RetentionOptions) *Retention {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Retention{o: o}
}

// RetentionReport is the plan (dry run) or what was deleted. Counts in a dry
// run are what would go; partition row counts of dropped crash partitions are
// exact, ClickHouse ones come from system.parts.
type RetentionReport struct {
	DryRun       bool               `json:"dry_run"`
	NowMs        int64              `json:"now_ms"`
	Projects     []ProjectRetention `json:"projects"`
	Analytics    AnalyticsReport    `json:"analytics"`
	Crash        CrashReport        `json:"crash_events"`
	Attachments  AttachmentReport   `json:"attachments"`
	DebugFiles   DebugFileReport    `json:"debug_files"`
	IssueUsers   int64              `json:"issue_users"` // rows past the crash retention with no crash left
	Profiles     ProfileReport      `json:"profiles"`
	Exports      ExportReport       `json:"exports"`
	AuditLog     RowsReport         `json:"audit_log"`
	AlertFirings RowsReport         `json:"alert_firings"`
	Errors       []string           `json:"errors,omitempty"`
}

type AnalyticsReport struct {
	AnalyticsPlan
	DroppedRows int64 `json:"dropped_rows"` // rows in the dropped partitions
	DeletedRows int64 `json:"deleted_rows"` // project deletes
}

type CrashReport struct {
	CrashPlan
	DroppedRows int64 `json:"dropped_rows"`
	DeletedRows int64 `json:"deleted_rows"`
	// AttachmentFiles / Bytes: attachments removed together with deleted rows.
	AttachmentFiles int   `json:"attachment_files"`
	AttachmentBytes int64 `json:"attachment_bytes"`
}

type AttachmentReport struct {
	Cutoffs     []AttachmentCutoff `json:"cutoffs"`
	Expired     int64              `json:"expired"` // rows older than their project's cutoff
	ExpiredB    int64              `json:"expired_bytes"`
	OrphanRows  int64              `json:"orphan_rows"` // their event is gone (dropped month)
	OrphanRowsB int64              `json:"orphan_rows_bytes"`
	OrphanFiles []DiskFile         `json:"orphan_files"` // on disk without a row
	OrphanB     int64              `json:"orphan_files_bytes"`
}

type DebugFileReport struct {
	Candidates []DebugFileRef `json:"candidates"`
	Bytes      int64          `json:"bytes"`
	Deleted    int            `json:"deleted"`
	Skipped    int            `json:"skipped"` // re-uploaded or used while the pass ran
	// GC: blobs no row references (older than debugfiles.BlobGrace) and stale temp files.
	GC debugfiles.GCReport `json:"gc"`
}

type DebugFileRef struct {
	ProjectID int64  `json:"project_id"`
	DebugID   string `json:"debug_id"`
	Kind      string `json:"kind"`
	Size      int64  `json:"size"`
}

type ProfileReport struct {
	Rows    int64  `json:"rows"` // stale profiles (deleted unless dry run)
	Skipped string `json:"skipped,omitempty"`
}

type ExportReport struct {
	Before time.Time `json:"before"` // the analytics partition cutoff
	Files  []string  `json:"files"`  // dir/name of expired files
	Bytes  int64     `json:"bytes"`
}

type RowsReport struct {
	Before time.Time `json:"before"`
	Rows   int64     `json:"rows"`
}

// Run is the job: a real pass; the summary goes to job_state.cursor.
func (r *Retention) Run(ctx context.Context) error {
	rep, err := r.Pass(ctx, false)
	_ = SetCursor(ctx, rep.Summary())
	return err
}

// Summary is the compact cursor form of the report.
func (rep RetentionReport) Summary() map[string]any {
	return map[string]any{
		"ch_partitions_dropped": len(rep.Analytics.Drop), "ch_rows_deleted": rep.Analytics.DeletedRows, "ch_skipped": rep.Analytics.Skipped,
		"crash_partitions_dropped": len(rep.Crash.Drop), "crash_rows_dropped": rep.Crash.DroppedRows, "crash_rows_deleted": rep.Crash.DeletedRows,
		"attachments_deleted": rep.Crash.AttachmentFiles + int(rep.Attachments.Expired+rep.Attachments.OrphanRows) + len(rep.Attachments.OrphanFiles),
		"debug_files_deleted": rep.DebugFiles.Deleted, "audit_rows": rep.AuditLog.Rows, "alert_firings": rep.AlertFirings.Rows,
		"issue_users_deleted": rep.IssueUsers, "profiles_deleted": rep.Profiles.Rows, "profiles_skipped": rep.Profiles.Skipped,
		"export_files_deleted": len(rep.Exports.Files),
		"errors":               rep.Errors,
	}
}

// Pass computes the plan and, unless dryRun, carries it out. Each part runs
// even if an earlier one failed; the errors are joined.
func (r *Retention) Pass(ctx context.Context, dryRun bool) (RetentionReport, error) {
	now := r.o.Now().UTC()
	rep := RetentionReport{DryRun: dryRun, NowMs: now.UnixMilli()}
	projects, err := r.projects(ctx)
	if err != nil {
		return rep, err
	}
	rep.Projects = projects
	var errs []error
	note := func(part string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", part, err))
			rep.Errors = append(rep.Errors, part+": "+err.Error())
		}
	}
	note("analytics", r.analytics(ctx, now, projects, dryRun, &rep.Analytics))
	note("crash_events", r.crash(ctx, now, projects, dryRun, &rep.Crash))
	note("attachments", r.attachments(ctx, now, projects, dryRun, &rep.Attachments))
	note("debug_files", r.debugFiles(ctx, now, projects, dryRun, &rep.DebugFiles))
	n, err := r.issueUsers(ctx, now, projects, dryRun)
	rep.IssueUsers = n
	note("issue_users", err)
	note("profiles", r.profiles(ctx, now, projects, dryRun, &rep.Profiles))
	note("exports", r.exports(now, projects, dryRun, &rep.Exports))
	rep.AuditLog.Before = now.AddDate(0, 0, -AuditDays)
	n, err = r.rows(ctx, dryRun, "audit_log", "at", rep.AuditLog.Before)
	rep.AuditLog.Rows = n
	note("audit_log", err)
	rep.AlertFirings.Before = now.AddDate(0, 0, -AlertFiringDays)
	n, err = r.rows(ctx, dryRun, "alert_firings", "fired_at", rep.AlertFirings.Before)
	rep.AlertFirings.Rows = n
	note("alert_firings", err)
	if !dryRun {
		r.o.Log.Info("retention: done", "summary", rep.Summary())
	}
	return rep, errors.Join(errs...)
}

func (r *Retention) projects(ctx context.Context) ([]ProjectRetention, error) {
	rows, err := r.o.PG.Query(ctx, `SELECT id, slug, settings FROM projects ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProjectRetention{}
	for rows.Next() {
		var id int64
		var slug string
		var settings []byte
		if err := rows.Scan(&id, &slug, &settings); err != nil {
			return nil, err
		}
		out = append(out, ParseRetention(id, slug, settings))
	}
	return out, rows.Err()
}

// --- analytics ---

var chTables = []struct{ name, tsCol string }{{"events", "ts"}, {"daily_users", "hour"}}

var partitionID = regexp.MustCompile(`^[0-9]{6}$`)

func (r *Retention) analytics(ctx context.Context, now time.Time, projects []ProjectRetention, dryRun bool, rep *AnalyticsReport) error {
	if r.o.CH == nil {
		rep.AnalyticsPlan = PlanAnalytics(now, projects, nil)
		rep.Drop, rep.ProjectDeletes = []CHPartition{}, []ProjectDelete{}
		rep.Skipped = "no clickhouse connection"
		return nil
	}
	if r.o.Ready != nil {
		if err := r.o.Ready.Wait(ctx); err != nil {
			return err
		}
	}
	rows, err := r.o.CH.Query(ctx, `SELECT table, partition_id, sum(rows), sum(bytes_on_disk) FROM system.parts
		WHERE database = currentDatabase() AND active AND table IN ('events', 'daily_users')
		GROUP BY table, partition_id ORDER BY table, partition_id`)
	if err != nil {
		return err
	}
	var parts []CHPartition
	for rows.Next() {
		var p CHPartition
		var n, b uint64
		if err := rows.Scan(&p.Table, &p.Partition, &n, &b); err != nil {
			rows.Close()
			return err
		}
		p.Rows, p.Bytes = int64(n), int64(b)
		parts = append(parts, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rep.AnalyticsPlan = PlanAnalytics(now, projects, parts)
	for _, p := range rep.Drop {
		rep.DroppedRows += p.Rows
		if dryRun || !partitionID.MatchString(p.Partition) {
			continue
		}
		if err := r.o.CH.Exec(ctx, fmt.Sprintf("ALTER TABLE %s DROP PARTITION ID '%s'", p.Table, p.Partition)); err != nil {
			return err
		}
		r.o.Log.Info("retention: dropped ClickHouse partition", "table", p.Table, "partition", p.Partition, "rows", p.Rows)
	}
	// Shorter per-project retention: a lightweight delete, sent only when the
	// project really has rows past its (month-rounded) cutoff.
	for i := range rep.ProjectDeletes {
		pd := &rep.ProjectDeletes[i]
		for _, t := range chTables {
			var n uint64
			q := fmt.Sprintf("SELECT count() FROM %s WHERE project_id = ? AND %s < ? AND %s >= ? SETTINGS max_threads = 2", t.name, t.tsCol, t.tsCol)
			if err := r.o.CH.QueryRow(ctx, q, uint64(pd.ProjectID), pd.Before, rep.DropBefore).Scan(&n); err != nil {
				return err
			}
			if t.name == "events" {
				pd.Rows = int64(n)
			}
			if n == 0 || dryRun {
				continue
			}
			if err := r.o.CH.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE project_id = ? AND %s < ?", t.name, t.tsCol), uint64(pd.ProjectID), pd.Before); err != nil {
				return err
			}
			if t.name == "events" {
				rep.DeletedRows += int64(n)
			}
			r.o.Log.Info("retention: deleted ClickHouse rows", "table", t.name, "project", pd.Slug, "before", pd.Before, "rows", n)
		}
	}
	return nil
}

// --- crash events ---

func (r *Retention) crashPartitions(ctx context.Context) ([]PGPartition, error) {
	rows, err := r.o.PG.Query(ctx, `SELECT c.relname, pg_total_relation_size(c.oid), greatest(c.reltuples, 0)::bigint
		FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_class p ON p.oid = i.inhparent
		WHERE p.relname = 'crash_events' ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PGPartition
	for rows.Next() {
		var p PGPartition
		if err := rows.Scan(&p.Name, &p.Bytes, &p.Rows); err != nil {
			return nil, err
		}
		m, ok := PartitionMonth(p.Name)
		if !ok {
			continue
		}
		p.Month = m
		out = append(out, p)
	}
	return out, rows.Err()
}

const deleteBatch = 1000

func (r *Retention) crash(ctx context.Context, now time.Time, projects []ProjectRetention, dryRun bool, rep *CrashReport) error {
	parts, err := r.crashPartitions(ctx)
	if err != nil {
		return err
	}
	rep.CrashPlan = PlanCrash(now, projects, parts)
	var keepFrom time.Time // rows below this go with the dropped partitions
	for i := range rep.Drop {
		p := &rep.Drop[i]
		// Exact count: a partition is at most a month of crashes.
		if err := r.o.PG.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{p.Name}.Sanitize()).Scan(&p.Rows); err != nil {
			return err
		}
		rep.DroppedRows += p.Rows
		if end := p.Month.AddDate(0, 1, 0); end.After(keepFrom) {
			keepFrom = end
		}
	}
	if !dryRun && len(rep.Drop) > 0 {
		names, err := pg.DropCrashEventPartitionsBefore(ctx, r.o.PG, rep.DropBefore)
		if err != nil {
			return err
		}
		r.o.Log.Info("retention: dropped crash_events partitions", "partitions", names, "rows", rep.DroppedRows)
	}
	store := attachments.New(r.o.DataDir, r.o.PG, attachments.Options{})
	for i := range rep.ProjectDeletes {
		pd := &rep.ProjectDeletes[i]
		if !pd.Before.After(keepFrom) {
			continue
		}
		if err := r.o.PG.QueryRow(ctx, `SELECT count(*) FROM crash_events WHERE project_id = $1 AND ts < $2 AND ts >= $3`,
			pd.ProjectID, pd.Before, keepFrom).Scan(&pd.Rows); err != nil {
			return err
		}
		if dryRun || pd.Rows == 0 {
			continue
		}
		for ctx.Err() == nil {
			rows, err := r.o.PG.Query(ctx, `DELETE FROM crash_events WHERE (project_id, event_id, ts) IN (
					SELECT project_id, event_id, ts FROM crash_events WHERE project_id = $1 AND ts < $2 LIMIT $3)
				RETURNING replace(event_id::text, '-', '')`, pd.ProjectID, pd.Before, deleteBatch)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			rep.DeletedRows += int64(len(ids))
			files, bytes, err := store.DeleteForEvents(ctx, pd.ProjectID, ids)
			rep.AttachmentFiles += files
			rep.AttachmentBytes += bytes
			if err != nil {
				return err
			}
			if len(ids) < deleteBatch {
				break
			}
		}
		r.o.Log.Info("retention: deleted crash events", "project", pd.Slug, "before", pd.Before, "rows", pd.Rows)
	}
	return ctx.Err()
}

// --- attachments ---

func (r *Retention) attachments(ctx context.Context, now time.Time, projects []ProjectRetention, dryRun bool, rep *AttachmentReport) error {
	rep.Cutoffs = PlanAttachmentCutoffs(now, projects)
	rep.OrphanFiles = []DiskFile{}
	for _, c := range rep.Cutoffs {
		n, b, err := r.attachmentRows(ctx, dryRun, `project_id = $1 AND created_at < $2`, c.ProjectID, c.Before)
		rep.Expired, rep.ExpiredB = rep.Expired+n, rep.ExpiredB+b
		if err != nil {
			return err
		}
	}
	n, b, err := r.attachmentRows(ctx, dryRun, `created_at < $1 AND NOT EXISTS (
		SELECT 1 FROM crash_events e WHERE e.project_id = a.project_id AND e.event_id = a.event_id)`, now.Add(-OrphanGrace))
	rep.OrphanRows, rep.OrphanRowsB = n, b
	if err != nil {
		return err
	}
	// Files on disk that no row points at.
	known := map[string]bool{}
	rows, err := r.o.PG.Query(ctx, `SELECT rel_path FROM attachments`)
	if err != nil {
		return err
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, p := range paths {
		known[filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))] = true
	}
	var files []DiskFile
	root := filepath.Join(r.o.DataDir, "attachments")
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(r.o.DataDir, p)
		if err != nil {
			return nil
		}
		files = append(files, DiskFile{RelPath: filepath.ToSlash(rel), Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return err
	}
	rep.OrphanFiles = OrphanFiles(now, files, known)
	for _, f := range rep.OrphanFiles {
		rep.OrphanB += f.Size
		if !dryRun {
			if err := os.Remove(filepath.Join(r.o.DataDir, filepath.FromSlash(f.RelPath))); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

// attachmentRows counts (dry run) or deletes, in batches, the attachment rows
// matching where (alias a), removing their files.
func (r *Retention) attachmentRows(ctx context.Context, dryRun bool, where string, args ...any) (n, bytes int64, err error) {
	if dryRun {
		err = r.o.PG.QueryRow(ctx, `SELECT count(*), coalesce(sum(size), 0) FROM attachments a WHERE `+where, args...).Scan(&n, &bytes)
		return n, bytes, err
	}
	lim := len(args) + 1
	for ctx.Err() == nil {
		rows, err := r.o.PG.Query(ctx, fmt.Sprintf(`DELETE FROM attachments WHERE id = ANY(ARRAY(
			SELECT a.id FROM attachments a WHERE %s ORDER BY a.id LIMIT $%d)) RETURNING rel_path, size`, where, lim), append(args, deleteBatch)...)
		if err != nil {
			return n, bytes, err
		}
		k := 0
		for rows.Next() {
			var rel string
			var size int64
			if err := rows.Scan(&rel, &size); err != nil {
				rows.Close()
				return n, bytes, err
			}
			k++
			n, bytes = n+1, bytes+size
			r.removeData(rel)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return n, bytes, err
		}
		if k < deleteBatch {
			break
		}
	}
	return n, bytes, ctx.Err()
}

// removeData deletes a data-dir-relative file; paths that escape are ignored.
func (r *Retention) removeData(rel string) {
	p := filepath.FromSlash(rel)
	if !filepath.IsLocal(p) {
		return
	}
	if err := os.Remove(filepath.Join(r.o.DataDir, p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.o.Log.Warn("retention: remove file", "path", rel, "err", err)
	}
}

// --- debug files ---

func (r *Retention) debugFiles(ctx context.Context, now time.Time, projects []ProjectRetention, dryRun bool, rep *DebugFileReport) error {
	rep.Candidates = []DebugFileRef{}
	store := debugfiles.New(r.o.DataDir, r.o.PG)
	rows, err := r.o.PG.Query(ctx, `SELECT project_id, debug_id, kind, size, rel_path, created_at, last_used_at FROM debug_files`)
	if err != nil {
		return err
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (debugfiles.Info, error) {
		var f debugfiles.Info
		var kind string
		err := row.Scan(&f.ProjectID, &f.DebugID, &kind, &f.Size, &f.RelPath, &f.CreatedAt, &f.LastUsedAt)
		f.Kind = debugfiles.Kind(kind)
		return f, err
	})
	if err != nil {
		return err
	}
	policy := map[int64]ProjectRetention{}
	for _, p := range projects {
		policy[p.ProjectID] = p
	}
	for _, f := range PlanDebugFiles(now, projects, all) {
		rep.Candidates = append(rep.Candidates, DebugFileRef{ProjectID: f.ProjectID, DebugID: f.DebugID, Kind: string(f.Kind), Size: f.Size})
		rep.Bytes += f.Size
		if dryRun {
			continue
		}
		days := debugPolicy().UnusedDays
		if p, ok := policy[f.ProjectID]; ok {
			days = p.DebugUnusedDays
		}
		// Same guard as debugfiles.Store.Purge: the DELETE re-checks the
		// cutoff; the blob goes only when no other row references it.
		_, err := store.DeleteExpired(ctx, f.ProjectID, f.DebugID, f.Kind, now.AddDate(0, 0, -days))
		if errors.Is(err, debugfiles.ErrNotFound) {
			rep.Skipped++
			continue
		}
		if err != nil {
			return err
		}
		rep.Deleted++
	}
	// Orphan blobs (a crash between blob and row, project deletion cascades).
	gc, err := store.GC(ctx, dryRun)
	rep.GC = gc
	return err
}

// --- issue_users ---

// issueUsers deletes (project, issue, person) rows first seen before the
// project's crash retention when no crash of that person on that issue is
// left inside it. issues.user_count is not lowered: it stays the number of
// people ever counted (a person coming back after the gap counts again).
func (r *Retention) issueUsers(ctx context.Context, now time.Time, projects []ProjectRetention, dryRun bool) (int64, error) {
	const where = `i.project_id = $1 AND iu.first_seen < $2 AND NOT EXISTS (
		SELECT 1 FROM crash_events e WHERE e.project_id = i.project_id AND e.distinct_id = iu.distinct_id
			AND e.issue_id = iu.issue_id AND e.ts >= $2)`
	var total int64
	for _, p := range projects {
		cutoff := IssueUserCutoff(now, p)
		if dryRun {
			var n int64
			if err := r.o.PG.QueryRow(ctx, `SELECT count(*) FROM issue_users iu JOIN issues i ON i.id = iu.issue_id WHERE `+where,
				p.ProjectID, cutoff).Scan(&n); err != nil {
				return total, err
			}
			total += n
			continue
		}
		for ctx.Err() == nil {
			tag, err := r.o.PG.Exec(ctx, `DELETE FROM issue_users WHERE (issue_id, distinct_id) IN (
				SELECT iu.issue_id, iu.distinct_id FROM issue_users iu JOIN issues i ON i.id = iu.issue_id WHERE `+where+` LIMIT $3)`,
				p.ProjectID, cutoff, deleteBatch)
			if err != nil {
				return total, err
			}
			total += tag.RowsAffected()
			if tag.RowsAffected() < deleteBatch {
				break
			}
		}
		if err := ctx.Err(); err != nil {
			return total, err
		}
	}
	if !dryRun && total > 0 {
		r.o.Log.Info("retention: deleted issue_users rows", "rows", total)
	}
	return total, nil
}

// --- profiles ---

// profiles deletes, per project, profiles not changed or seen since the
// event cutoff whose id (or an anonymous id aliased to it) has no event left
// in ClickHouse. Postgres is the truth; the ClickHouse projection rows of
// the same age go by mutation. Aliases stay (ids only). A person who comes
// back starts a new profile.
func (r *Retention) profiles(ctx context.Context, now time.Time, projects []ProjectRetention, dryRun bool, rep *ProfileReport) error {
	if r.o.CH == nil {
		rep.Skipped = "no clickhouse connection"
		return nil
	}
	if r.o.Ready != nil {
		if err := r.o.Ready.Wait(ctx); err != nil {
			return err
		}
	}
	for _, p := range projects {
		cutoff := ProfileCutoff(now, p)
		after := ""
		for ctx.Err() == nil {
			rows, err := r.o.PG.Query(ctx, `SELECT distinct_id FROM profiles
				WHERE project_id = $1 AND updated_at < $2 AND last_seen < $2 AND distinct_id > $3
				ORDER BY distinct_id LIMIT $4`, p.ProjectID, cutoff, after, deleteBatch)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if len(ids) == 0 {
				break
			}
			after = ids[len(ids)-1]
			stale, err := r.staleProfiles(ctx, p.ProjectID, ids)
			if err != nil {
				return err
			}
			if dryRun || len(stale) == 0 {
				rep.Rows += int64(len(stale))
			} else {
				rows, err := r.o.PG.Query(ctx, `DELETE FROM profiles
					WHERE project_id = $1 AND distinct_id = ANY($2) AND updated_at < $3 AND last_seen < $3
					RETURNING distinct_id`, p.ProjectID, stale, cutoff)
				if err != nil {
					return err
				}
				gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return err
				}
				rep.Rows += int64(len(gone))
				if len(gone) > 0 {
					// Wait for the mutation: the pass reports what is gone.
					mctx := clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"mutations_sync": 1}))
					if err := r.o.CH.Exec(mctx, `ALTER TABLE profiles DELETE WHERE project_id = ? AND distinct_id IN (?) AND updated_at < ?`,
						p.ProjectID, gone, cutoff); err != nil {
						return err
					}
					r.o.Log.Info("retention: deleted profiles", "project", p.Slug, "before", cutoff, "rows", len(gone))
				}
			}
			if len(ids) < deleteBatch {
				break
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// staleProfiles returns the ids among ids with no event in ClickHouse under
// the id itself or any anonymous id aliased to it.
func (r *Retention) staleProfiles(ctx context.Context, projectID int64, ids []string) ([]string, error) {
	owner := make(map[string]string, len(ids))
	look := make([]string, 0, len(ids))
	for _, id := range ids {
		owner[id] = id
		look = append(look, id)
	}
	rows, err := r.o.PG.Query(ctx, `SELECT anon_id, distinct_id FROM aliases WHERE project_id = $1 AND distinct_id = ANY($2)`, projectID, ids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var anon, id string
		if err := rows.Scan(&anon, &id); err != nil {
			rows.Close()
			return nil, err
		}
		if _, taken := owner[anon]; !taken {
			owner[anon] = id
			look = append(look, anon)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	active := map[string]bool{}
	crows, err := r.o.CH.Query(ctx, `SELECT DISTINCT distinct_id FROM events WHERE project_id = ? AND distinct_id IN (?) SETTINGS max_threads = 2`,
		projectID, look)
	if err != nil {
		return nil, err
	}
	for crows.Next() {
		var d string
		if err := crows.Scan(&d); err != nil {
			crows.Close()
			return nil, err
		}
		active[owner[d]] = true
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return nil, err
	}
	stale := []string{}
	for _, id := range ids {
		if !active[id] {
			stale = append(stale, id)
		}
	}
	return stale, nil
}

// --- export files ---

// exports removes daily export files older than the event retention and
// drops them from each directory's manifest.
func (r *Retention) exports(now time.Time, projects []ProjectRetention, dryRun bool, rep *ExportReport) error {
	rep.Before = PlanAnalytics(now, projects, nil).DropBefore
	rep.Files = []string{}
	for _, dir := range r.o.ExportDirs {
		ents, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		names := make([]string, 0, len(ents))
		size := map[string]int64{}
		for _, e := range ents {
			if !e.Type().IsRegular() {
				continue
			}
			names = append(names, e.Name())
			if info, err := e.Info(); err == nil {
				size[e.Name()] = info.Size()
			}
		}
		expired := PlanExportFiles(rep.Before, names)
		for _, n := range expired {
			rep.Files = append(rep.Files, filepath.Join(filepath.Base(dir), n))
			rep.Bytes += size[n]
			if dryRun {
				continue
			}
			if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if dryRun || len(expired) == 0 {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, ManifestName)); err == nil {
			if err := updateManifest(dir, nil, now); err != nil {
				return err
			}
		}
		r.o.Log.Info("retention: deleted export files", "dir", filepath.Base(dir), "files", len(expired), "before", rep.Before)
	}
	return nil
}

// --- plain age-limited tables ---

func (r *Retention) rows(ctx context.Context, dryRun bool, table, col string, before time.Time) (int64, error) {
	var n int64
	if dryRun {
		err := r.o.PG.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s < $1`, table, col), before).Scan(&n)
		return n, err
	}
	for ctx.Err() == nil {
		tag, err := r.o.PG.Exec(ctx, fmt.Sprintf(`DELETE FROM %[1]s WHERE id = ANY(ARRAY(SELECT id FROM %[1]s WHERE %[2]s < $1 LIMIT 5000))`, table, col), before)
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
		if tag.RowsAffected() < 5000 {
			break
		}
	}
	return n, ctx.Err()
}
