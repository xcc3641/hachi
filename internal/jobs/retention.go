package jobs

// Retention (M3-9, architecture §9): what to delete is decided by the pure
// Plan* functions below (now, per-project retention, what exists → plan);
// retention_exec.go reads the inventory, runs the plan and reports.

import (
	"encoding/json"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xcc3641/hachi/internal/debugfiles"
)

// RetentionJob is the job_state name of the daily retention pass.
const RetentionJob = "retention"

// Defaults (projects.settings; architecture §9).
const (
	DefaultAnalyticsMonths = 25
	DefaultCrashDays       = 90
	DefaultAttachmentDays  = 90
	AuditDays              = 365
	AlertFiringDays        = 90
	// OrphanGrace: an attachment file with no row, or a row with no event,
	// is only removed once older than this (a write in flight has both soon).
	OrphanGrace = 24 * time.Hour
)

// ProjectRetention is one project's retention settings.
type ProjectRetention struct {
	ProjectID       int64  `json:"project_id"`
	Slug            string `json:"slug"`
	AnalyticsMonths int    `json:"analytics_months"`
	CrashDays       int    `json:"crash_days"`
	AttachmentDays  int    `json:"attachment_days"`
	DebugUnusedDays int    `json:"debug_unused_days"`
	DebugKeepLatest int    `json:"debug_keep_latest"`
}

// debugPolicy is the debug file default for projects without their own
// retention_debug_* settings: debugfiles.DefaultPolicy, overridden by
// HACHI_DEBUGFILES_UNUSED_DAYS / HACHI_DEBUGFILES_KEEP_LATEST.
var debugPolicy = sync.OnceValue(func() debugfiles.Policy { return debugfiles.PolicyFromEnv(os.Getenv) })

// ParseRetention reads projects.settings; missing or invalid keys take the defaults.
func ParseRetention(id int64, slug string, settings []byte) ProjectRetention {
	dp := debugPolicy()
	r := ProjectRetention{ProjectID: id, Slug: slug, AnalyticsMonths: DefaultAnalyticsMonths, CrashDays: DefaultCrashDays,
		AttachmentDays: DefaultAttachmentDays, DebugUnusedDays: dp.UnusedDays, DebugKeepLatest: dp.KeepLatest}
	var m map[string]any
	if json.Unmarshal(settings, &m) != nil {
		return r
	}
	set := func(key string, dst *int, min int) {
		if v, ok := m[key].(float64); ok && int(v) >= min && v == float64(int(v)) {
			*dst = int(v)
		}
	}
	set("retention_analytics_months", &r.AnalyticsMonths, 1)
	set("retention_crash_days", &r.CrashDays, 1)
	set("retention_attachment_days", &r.AttachmentDays, 1)
	set("retention_debug_unused_days", &r.DebugUnusedDays, 0)
	set("retention_debug_keep_latest", &r.DebugKeepLatest, 0)
	return r
}

// monthStart is the first instant of t's UTC month.
func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// --- analytics (ClickHouse) ---

// CHPartition is one active partition of a ClickHouse table (system.parts).
type CHPartition struct {
	Table     string `json:"table"`
	Partition string `json:"partition"` // YYYYMM
	Rows      int64  `json:"rows"`
	Bytes     int64  `json:"bytes"`
}

// ProjectDelete removes one project's rows older than Before.
type ProjectDelete struct {
	ProjectID int64     `json:"project_id"`
	Slug      string    `json:"slug"`
	Before    time.Time `json:"before"`
	Rows      int64     `json:"rows"` // counted by the executor; 0 = nothing to do, no statement sent
}

// AnalyticsPlan: drop whole months every project is done with; delete the
// rows of projects with a shorter retention.
type AnalyticsPlan struct {
	DropBefore     time.Time       `json:"drop_before"` // partitions whose month ends at or before this go
	Drop           []CHPartition   `json:"drop"`
	ProjectDeletes []ProjectDelete `json:"project_deletes"`
	Skipped        string          `json:"skipped,omitempty"`
}

// analyticsCutoff is a project's cutoff, rounded down to its month: a
// ClickHouse delete is a mutation, so a project crosses a boundary (and
// gets one) at most once a month. Data is kept at least the configured months.
func analyticsCutoff(now time.Time, months int) time.Time {
	return monthStart(monthStart(now).AddDate(0, -months, 0))
}

// PlanAnalytics decides the analytics deletes. The longest retention of any
// project sets the partition cutoff, because partitions are shared; with no
// projects the default applies.
func PlanAnalytics(now time.Time, projects []ProjectRetention, parts []CHPartition) AnalyticsPlan {
	longest := 0
	for _, p := range projects {
		longest = max(longest, p.AnalyticsMonths)
	}
	if longest == 0 {
		longest = DefaultAnalyticsMonths
	}
	plan := AnalyticsPlan{DropBefore: analyticsCutoff(now, longest), Drop: []CHPartition{}, ProjectDeletes: []ProjectDelete{}}
	for _, part := range parts {
		start, err := time.Parse("200601", part.Partition)
		if err != nil {
			continue // not a monthly partition: never touched
		}
		if !start.AddDate(0, 1, 0).After(plan.DropBefore) {
			plan.Drop = append(plan.Drop, part)
		}
	}
	sort.Slice(plan.Drop, func(i, j int) bool {
		if plan.Drop[i].Table != plan.Drop[j].Table {
			return plan.Drop[i].Table < plan.Drop[j].Table
		}
		return plan.Drop[i].Partition < plan.Drop[j].Partition
	})
	for _, p := range projects {
		if c := analyticsCutoff(now, p.AnalyticsMonths); c.After(plan.DropBefore) {
			plan.ProjectDeletes = append(plan.ProjectDeletes, ProjectDelete{ProjectID: p.ProjectID, Slug: p.Slug, Before: c})
		}
	}
	return plan
}

// --- crash events (Postgres) ---

// PGPartition is one crash_events partition.
type PGPartition struct {
	Name  string    `json:"name"`  // crash_events_pYYYYMM
	Month time.Time `json:"month"` // its first instant
	Rows  int64     `json:"rows"`  // estimate (pg_class.reltuples)
	Bytes int64     `json:"bytes"`
}

// CrashPlan: drop months older than the longest retention, then delete each
// project's rows older than its own retention in the months that stay.
type CrashPlan struct {
	DropBefore     time.Time       `json:"drop_before"` // passed to DropCrashEventPartitionsBefore
	Drop           []PGPartition   `json:"drop"`
	ProjectDeletes []ProjectDelete `json:"project_deletes"`
}

// PlanCrash decides the crash event deletes.
func PlanCrash(now time.Time, projects []ProjectRetention, parts []PGPartition) CrashPlan {
	longest := 0
	for _, p := range projects {
		longest = max(longest, p.CrashDays)
	}
	if longest == 0 {
		longest = DefaultCrashDays
	}
	plan := CrashPlan{DropBefore: now.UTC().AddDate(0, 0, -longest), Drop: []PGPartition{}, ProjectDeletes: []ProjectDelete{}}
	for _, part := range parts {
		if !part.Month.AddDate(0, 1, 0).After(plan.DropBefore) {
			plan.Drop = append(plan.Drop, part)
		}
	}
	sort.Slice(plan.Drop, func(i, j int) bool { return plan.Drop[i].Month.Before(plan.Drop[j].Month) })
	for _, p := range projects {
		plan.ProjectDeletes = append(plan.ProjectDeletes, ProjectDelete{ProjectID: p.ProjectID, Slug: p.Slug, Before: now.UTC().AddDate(0, 0, -p.CrashDays)})
	}
	return plan
}

// PartitionMonth parses crash_events_pYYYYMM.
func PartitionMonth(name string) (time.Time, bool) {
	const prefix = "crash_events_p"
	if len(name) != len(prefix)+6 || name[:len(prefix)] != prefix {
		return time.Time{}, false
	}
	t, err := time.Parse("200601", name[len(prefix):])
	return t, err == nil
}

// --- attachments ---

// AttachmentCutoff is one project's attachment age limit. Attachments go
// with their events, so the limit is the shorter of the two retentions.
type AttachmentCutoff struct {
	ProjectID int64     `json:"project_id"`
	Before    time.Time `json:"before"`
}

// PlanAttachmentCutoffs gives every project its attachment cutoff.
func PlanAttachmentCutoffs(now time.Time, projects []ProjectRetention) []AttachmentCutoff {
	out := []AttachmentCutoff{}
	for _, p := range projects {
		out = append(out, AttachmentCutoff{ProjectID: p.ProjectID, Before: now.UTC().AddDate(0, 0, -min(p.AttachmentDays, p.CrashDays))})
	}
	return out
}

// DiskFile is a file found under <data>/attachments.
type DiskFile struct {
	RelPath string    `json:"rel_path"` // slash-separated, relative to the data dir
	Size    int64     `json:"size"`
	ModTime time.Time `json:"-"`
}

// OrphanFiles are attachment files no row points at, older than the grace
// period (so a file written just before its row is never taken).
func OrphanFiles(now time.Time, files []DiskFile, known map[string]bool) []DiskFile {
	out := []DiskFile{}
	for _, f := range files {
		if known[path.Clean(f.RelPath)] || now.Sub(f.ModTime) < OrphanGrace {
			continue
		}
		out = append(out, f)
	}
	return out
}

// --- debug files ---

// PlanDebugFiles applies each project's policy (debugfiles.Expired per project).
func PlanDebugFiles(now time.Time, projects []ProjectRetention, files []debugfiles.Info) []debugfiles.Info {
	policy := map[int64]debugfiles.Policy{}
	for _, p := range projects {
		policy[p.ProjectID] = debugfiles.Policy{UnusedDays: p.DebugUnusedDays, KeepLatest: p.DebugKeepLatest}
	}
	byProject := map[int64][]debugfiles.Info{}
	var ids []int64
	for _, f := range files {
		if _, ok := byProject[f.ProjectID]; !ok {
			ids = append(ids, f.ProjectID)
		}
		byProject[f.ProjectID] = append(byProject[f.ProjectID], f)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := []debugfiles.Info{}
	for _, id := range ids {
		pol, ok := policy[id]
		if !ok {
			pol = debugPolicy()
		}
		out = append(out, debugfiles.Expired(byProject[id], pol, now)...)
	}
	return out
}

// --- export files ---

// PlanExportFiles picks the daily export files (raw_YYYY-MM-DD.parquet)
// whose whole day lies before dropBefore, the analytics partition cutoff:
// a file holds every project's rows of one Tokyo day, so it goes with the
// longest event retention. Other names (manifest, issues.parquet, temp
// files) are never picked.
func PlanExportFiles(dropBefore time.Time, names []string) []string {
	out := []string{}
	for _, n := range names {
		if !strings.HasPrefix(n, "raw_") || !strings.HasSuffix(n, ".parquet") {
			continue
		}
		d, err := time.Parse("2006-01-02", strings.TrimSuffix(strings.TrimPrefix(n, "raw_"), ".parquet"))
		if err != nil {
			continue
		}
		// The Tokyo day ends before the UTC day of the same date does.
		if !d.AddDate(0, 0, 1).After(dropBefore) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// ProfileCutoff is a project's profile age limit: a profile neither changed
// nor seen since, and with no event left in ClickHouse, is deleted.
func ProfileCutoff(now time.Time, p ProjectRetention) time.Time {
	return analyticsCutoff(now, p.AnalyticsMonths)
}

// IssueUserCutoff is a project's issue_users age limit (crash retention).
func IssueUserCutoff(now time.Time, p ProjectRetention) time.Time {
	return now.UTC().AddDate(0, 0, -p.CrashDays)
}
