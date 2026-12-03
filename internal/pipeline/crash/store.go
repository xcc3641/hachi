package crash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/pkg/api"
)

// DB is the part of *pgxpool.Pool the pipeline uses.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// project is what the pipeline needs about a project.
type project struct {
	ID            int64
	Slug          string
	Prefix        string // short ID prefix
	SentryProject string
	Retention     time.Duration     // retention_crash_days
	Bundles       map[string]string // release bundle id → App variant (settings.variants, D34)
}

// variantOf is the App variant of a release "bundle@version" by the
// project's variant bundles; "" when none matches.
func (p project) variantOf(release string) string {
	bundle, _, _ := strings.Cut(release, "@")
	return p.Bundles[bundle]
}

func (p project) shortID(n int64) string { return p.Prefix + "-" + strconv.FormatInt(n, 10) }

// eventInput is one symbolicated, grouped event ready for its transaction.
type eventInput struct {
	Project    project
	EventID    string // 32 hex
	TS         time.Time
	ReceivedAt time.Time
	Payload    []byte // symbolicated event JSON (IP already stripped by ingest)
	Sym        string // SymbolicationState
	Promoted   Promoted
	Group      grouping.Result
	Type       string         // issues.type for a new issue
	Dropped    map[string]int // crash_dropped counters, added only when the event is new
	Now        time.Time
}

// storeResult is what the transaction did.
type storeResult struct {
	Inserted bool // false: the event was already stored (replay); nothing was counted
	NewIssue bool
	Decision grouping.Decision
	Issue    IssueSummary // zero when a replayed event has no issue
}

// issueRow is the part of an issues row the pipeline reads and writes.
type issueRow struct {
	ID, ShortNumber       int64
	Title, Culprit, Level string
	Status                string
	Regressed             bool
	FirstSeen, LastSeen   time.Time
	FirstRelease          string
	LastRelease           string
	EventCount, UserCount int64
	ResolvedAt            *time.Time
	ResolvedInRelease     string
	ResolvedInNextRelease bool
	RegressedAt           *time.Time
	RegressedRelease      string
	RegressionCount       int64
	IgnoreUntil           *time.Time
	IgnoreCountLimit      int64
	IgnoreCount           int64
	Platform              string
	Metadata              *grouping.Metadata // set: merge into issues.metadata
}

func (r issueRow) state() grouping.IssueState {
	return grouping.IssueState{
		Status:                grouping.Status(r.Status),
		Regressed:             r.Regressed,
		ResolvedInRelease:     r.ResolvedInRelease,
		ResolvedInNextRelease: r.ResolvedInNextRelease,
		ResolvedAtMs:          ms(r.ResolvedAt),
		RegressedAtMs:         ms(r.RegressedAt),
		RegressedRelease:      r.RegressedRelease,
		IgnoreUntilMs:         ms(r.IgnoreUntil),
		IgnoreCountLimit:      r.IgnoreCountLimit,
		IgnoreCount:           r.IgnoreCount,
	}
}

func (r *issueRow) setState(s grouping.IssueState) {
	r.Status = string(s.Status)
	r.Regressed = s.Regressed
	r.ResolvedInRelease = s.ResolvedInRelease
	r.ResolvedInNextRelease = s.ResolvedInNextRelease
	// Unchanged times keep their stored (microsecond) value.
	keep := func(cur *time.Time, v int64) *time.Time {
		if ms(cur) == v {
			return cur
		}
		return tm(v)
	}
	r.ResolvedAt = keep(r.ResolvedAt, s.ResolvedAtMs)
	r.RegressedAt = keep(r.RegressedAt, s.RegressedAtMs)
	r.RegressedRelease = s.RegressedRelease
	r.IgnoreUntil = keep(r.IgnoreUntil, s.IgnoreUntilMs)
	r.IgnoreCountLimit = s.IgnoreCountLimit
	r.IgnoreCount = s.IgnoreCount
}

func (r issueRow) summary(p project) IssueSummary {
	return IssueSummary{
		ID: r.ID, ShortID: p.shortID(r.ShortNumber), Title: r.Title, Culprit: r.Culprit, Level: r.Level,
		Count: r.EventCount, UserCount: r.UserCount, FirstRelease: r.FirstRelease, LastRelease: r.LastRelease,
		FirstSeen: r.FirstSeen, LastSeen: r.LastSeen,
	}
}

// applyEvent is the issue after one more event (pure; user_count is the
// caller's, it depends on issue_users). d is Decide's verdict for the event.
//
//   - event_count + 1; first_seen = min, last_seen = max;
//   - first_release / last_release: the release of the earliest / latest
//     event that has one;
//   - level: the most severe seen;
//   - title, culprit, metadata: from the newest readable event (all frames
//     symbolicated or nothing to symbolicate), so a title computed while
//     symbols were missing is replaced once they arrive;
//   - platform: upgraded from an empty or non-OS fallback value once an event
//     carries contexts.os.name;
//   - lifecycle fields: d.Next; regression_count + 1 on a regression.
func applyEvent(cur issueRow, in eventInput, d grouping.Decision) issueRow {
	next := cur
	next.EventCount++
	rel := in.Promoted.Release
	if rel != "" && (cur.FirstRelease == "" || in.TS.Before(cur.FirstSeen)) {
		next.FirstRelease = rel
	}
	if rel != "" && (cur.LastRelease == "" || !in.TS.Before(cur.LastSeen)) {
		next.LastRelease = rel
	}
	if in.TS.Before(cur.FirstSeen) {
		next.FirstSeen = in.TS
	}
	if in.TS.After(cur.LastSeen) {
		next.LastSeen = in.TS
	}
	next.Level = MoreSevere(cur.Level, in.Promoted.Level)
	if Readable(in.Sym) && !in.TS.Before(cur.LastSeen) {
		next.Title, next.Culprit = in.Group.Title, in.Group.Culprit
		md := in.Group.Metadata
		next.Metadata = &md
	}
	if os := NormalizePlatform(in.Promoted.OS, ""); os != "" && isFallbackIssuePlatform(cur.Platform) {
		next.Platform = os
	}
	next.setState(d.Next)
	if d.Regressed {
		next.RegressionCount++
	}
	return next
}

// storeEvent runs the event's transaction:
// find or create the issue, insert the event (ON CONFLICT DO NOTHING: zero
// rows = replay, the whole transaction is rolled back and nothing counted),
// count, decide regression, upsert the release, add drop counters.
func storeEvent(ctx context.Context, db DB, in eventInput) (storeResult, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return storeResult{}, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))

	// An event already stored (any ts: a replay, or the SDK resending it).
	var had *int64
	err = tx.QueryRow(ctx, `SELECT issue_id FROM crash_events WHERE project_id = $1 AND event_id = $2 LIMIT 1`,
		in.Project.ID, uuidOf(in.EventID)).Scan(&had)
	switch {
	case err == nil:
		_ = tx.Rollback(ctx)
		return replayResult(ctx, db, in)
	case !errors.Is(err, pgx.ErrNoRows):
		return storeResult{}, err
	}

	cur, created, err := findOrCreateIssue(ctx, tx, in)
	if err != nil {
		return storeResult{}, err
	}
	p := in.Promoted
	tag, err := tx.Exec(ctx, `
		INSERT INTO crash_events (project_id, event_id, ts, received_at, issue_id, fingerprint, release, dist,
			environment, platform, level, distinct_id, session_id, os, os_version, device_model, app_version,
			build, sdk_name, sdk_version, symbolication, payload, variant)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8, ''), NULLIF($9, ''), NULLIF($10, ''), $11,
			NULLIF($12, ''), NULLIF($13, ''), NULLIF($14, ''), NULLIF($15, ''), NULLIF($16, ''), NULLIF($17, ''),
			NULLIF($18, ''), NULLIF($19, ''), NULLIF($20, ''), NULLIF($21, ''), $22::jsonb, $23)
		ON CONFLICT DO NOTHING`,
		in.Project.ID, uuidOf(in.EventID), in.TS, in.ReceivedAt, cur.ID, in.Group.Fingerprint, p.Release, p.Dist,
		p.Environment, p.Platform, p.Level, p.DistinctID, p.SessionID, p.OS, p.OSVersion, p.DeviceModel, p.AppVersion,
		p.Build, p.SDKName, p.SDKVersion, in.Sym, string(in.Payload), p.Variant)
	if err != nil {
		return storeResult{}, err
	}
	if tag.RowsAffected() == 0 { // raced with another writer of the same event
		_ = tx.Rollback(ctx)
		return replayResult(ctx, db, in)
	}

	newUser := false
	if p.DistinctID != "" {
		tag, err := tx.Exec(ctx, `INSERT INTO issue_users (issue_id, distinct_id, first_seen) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			cur.ID, p.DistinctID, in.TS)
		if err != nil {
			return storeResult{}, err
		}
		newUser = tag.RowsAffected() == 1
	}

	if p.Release != "" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO releases (project_id, version, first_event, last_event) VALUES ($1, $2, $3, $3)
			ON CONFLICT (project_id, version) DO UPDATE SET
				first_event = LEAST(releases.first_event, EXCLUDED.first_event),
				last_event = GREATEST(releases.last_event, EXCLUDED.last_event)
			WHERE releases.first_event IS NULL OR releases.last_event IS NULL
				OR EXCLUDED.first_event < releases.first_event OR EXCLUDED.last_event > releases.last_event`,
			in.Project.ID, p.Release, in.TS); err != nil {
			return storeResult{}, err
		}
	}

	res := storeResult{Inserted: true, NewIssue: created}
	final := cur
	if created {
		if newUser {
			if _, err := tx.Exec(ctx, `UPDATE issues SET user_count = 1 WHERE id = $1`, cur.ID); err != nil {
				return storeResult{}, err
			}
			final.UserCount = 1
		}
	} else {
		st := cur.state()
		facts := grouping.EventFacts{Release: p.Release, TimestampMs: in.TS.UnixMilli(), NowMs: in.Now.UnixMilli()}
		if st.Status == grouping.StatusResolved && (st.ResolvedInRelease != "" || st.ResolvedInNextRelease) {
			if facts.Releases, err = loadReleases(ctx, tx, in.Project.ID); err != nil {
				return storeResult{}, err
			}
		}
		res.Decision = grouping.Decide(st, facts)
		final = applyEvent(cur, in, res.Decision)
		if newUser {
			final.UserCount++
		}
		if err := updateIssue(ctx, tx, final); err != nil {
			return storeResult{}, err
		}
		if err := writeHistory(ctx, tx, cur, res.Decision, in); err != nil {
			return storeResult{}, err
		}
	}

	day := in.ReceivedAt.UTC().Format(time.DateOnly)
	for reason, n := range in.Dropped {
		if _, err := tx.Exec(ctx, `
			INSERT INTO ingest_counters (project_id, day, kind, reason, n) VALUES ($1, $2::date, 'crash_dropped', $3, $4)
			ON CONFLICT (project_id, day, kind, reason) DO UPDATE SET n = ingest_counters.n + EXCLUDED.n`,
			in.Project.ID, day, reason, n); err != nil {
			return storeResult{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return storeResult{}, err
	}
	res.Issue = final.summary(in.Project)
	return res, nil
}

// replayResult answers for an event that is already stored: its issue, so
// the $exception record can be written again (same id) — nothing else.
func replayResult(ctx context.Context, db DB, in eventInput) (storeResult, error) {
	cur, err := scanIssue(db.QueryRow(ctx, `SELECT `+issueColumns+` FROM issues
		WHERE id = (SELECT issue_id FROM crash_events WHERE project_id = $1 AND event_id = $2 LIMIT 1)`,
		in.Project.ID, uuidOf(in.EventID)))
	if errors.Is(err, pgx.ErrNoRows) {
		return storeResult{}, nil
	}
	if err != nil {
		return storeResult{}, err
	}
	return storeResult{Issue: cur.summary(in.Project)}, nil
}

// findOrCreateIssue returns the issue owning the fingerprint, creating it
// (short number, fingerprint, created history) when there is none. Two
// transactions with the same new fingerprint serialize on an advisory lock
// of (project, fingerprint): the second one finds the first one's issue.
func findOrCreateIssue(ctx context.Context, tx pgx.Tx, in eventInput) (issueRow, bool, error) {
	fp := in.Group.Fingerprint
	find := func() (issueRow, error) {
		return scanIssue(tx.QueryRow(ctx, `SELECT `+issueColumns+` FROM issues
			WHERE id = (SELECT issue_id FROM issue_fingerprints WHERE project_id = $1 AND fingerprint = $2)
			FOR UPDATE`, in.Project.ID, fp))
	}
	cur, err := find()
	if err == nil {
		return cur, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return issueRow{}, false, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		fmt.Sprintf("hachi-issue:%d:%s", in.Project.ID, fp)); err != nil {
		return issueRow{}, false, err
	}
	if cur, err = find(); err == nil {
		return cur, false, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return issueRow{}, false, err
	}

	var n int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO issue_counters (project_id, last_number) VALUES ($1, 1)
		ON CONFLICT (project_id) DO UPDATE SET last_number = issue_counters.last_number + 1
		RETURNING last_number`, in.Project.ID).Scan(&n); err != nil {
		return issueRow{}, false, err
	}
	md, err := json.Marshal(in.Group.Metadata)
	if err != nil {
		return issueRow{}, false, err
	}
	p := in.Promoted
	platform := p.AnalyticsPlatform()
	row := issueRow{
		ShortNumber: n, Title: in.Group.Title, Culprit: in.Group.Culprit, Level: p.Level, Status: string(grouping.StatusUnresolved),
		FirstSeen: in.TS, LastSeen: in.TS, FirstRelease: p.Release, LastRelease: p.Release, EventCount: 1, Platform: platform,
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO issues (project_id, short_number, title, culprit, level, type, status, first_seen, last_seen,
			first_release, last_release, event_count, user_count, platform, metadata)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, 'unresolved', $7, $7, NULLIF($8, ''), NULLIF($8, ''), 1, 0,
			NULLIF($9, ''), $10::jsonb)
		RETURNING id`,
		in.Project.ID, n, row.Title, row.Culprit, row.Level, in.Type, in.TS, p.Release, row.Platform, string(md)).Scan(&row.ID); err != nil {
		return issueRow{}, false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_fingerprints (project_id, fingerprint, issue_id, source) VALUES ($1, $2, $3, $4)`,
		in.Project.ID, fp, row.ID, fingerprintSource(in.Group)); err != nil {
		return issueRow{}, false, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO issue_history (issue_id, kind, to_status, release, details)
		VALUES ($1, 'created', 'unresolved', NULLIF($2, ''), jsonb_build_object('event_id', $3::text, 'fingerprint', $4::text))`,
		row.ID, p.Release, in.EventID, fp); err != nil {
		return issueRow{}, false, err
	}
	return row, true, nil
}

const issueColumns = `id, short_number, title, COALESCE(culprit, ''), level, status, substatus IS NOT NULL,
	first_seen, last_seen, COALESCE(first_release, ''), COALESCE(last_release, ''), event_count, user_count,
	resolved_at, COALESCE(resolved_in_release, ''), resolved_in_next_release, regressed_at,
	COALESCE(regressed_release, ''), regression_count, ignore_until, COALESCE(ignore_count_limit, 0), ignore_count,
	COALESCE(platform, '')`

func scanIssue(row pgx.Row) (issueRow, error) {
	var r issueRow
	err := row.Scan(&r.ID, &r.ShortNumber, &r.Title, &r.Culprit, &r.Level, &r.Status, &r.Regressed,
		&r.FirstSeen, &r.LastSeen, &r.FirstRelease, &r.LastRelease, &r.EventCount, &r.UserCount,
		&r.ResolvedAt, &r.ResolvedInRelease, &r.ResolvedInNextRelease, &r.RegressedAt,
		&r.RegressedRelease, &r.RegressionCount, &r.IgnoreUntil, &r.IgnoreCountLimit, &r.IgnoreCount,
		&r.Platform)
	return r, err
}

func updateIssue(ctx context.Context, tx pgx.Tx, r issueRow) error {
	md := []byte(`{}`)
	if r.Metadata != nil {
		var err error
		if md, err = json.Marshal(r.Metadata); err != nil {
			return err
		}
	}
	var sub *string
	if r.Regressed {
		s := "regressed"
		sub = &s
	}
	var limit *int64
	if r.IgnoreCountLimit > 0 {
		limit = &r.IgnoreCountLimit
	}
	_, err := tx.Exec(ctx, `
		UPDATE issues SET event_count = $2, user_count = $3, first_seen = $4, last_seen = $5,
			first_release = NULLIF($6, ''), last_release = NULLIF($7, ''), level = $8, title = $9,
			culprit = NULLIF($10, ''), metadata = metadata || $11::jsonb, status = $12, substatus = $13,
			resolved_at = $14, resolved_in_release = NULLIF($15, ''), resolved_in_next_release = $16,
			regressed_at = $17, regressed_release = NULLIF($18, ''), regression_count = $19,
			ignore_until = $20, ignore_count_limit = $21, ignore_count = $22, platform = NULLIF($23, '')
		WHERE id = $1`,
		r.ID, r.EventCount, r.UserCount, r.FirstSeen, r.LastSeen, r.FirstRelease, r.LastRelease, r.Level, r.Title,
		r.Culprit, string(md), r.Status, sub, r.ResolvedAt, r.ResolvedInRelease, r.ResolvedInNextRelease,
		r.RegressedAt, r.RegressedRelease, r.RegressionCount, r.IgnoreUntil, limit, r.IgnoreCount, r.Platform)
	return err
}

// writeHistory records a regression or an expired ignore (D21: status
// change, no alert).
func writeHistory(ctx context.Context, tx pgx.Tx, cur issueRow, d grouping.Decision, in eventInput) error {
	if d.History == grouping.HistoryNone {
		return nil
	}
	details, err := json.Marshal(map[string]any{"event_id": in.EventID, "late_event": d.LateEvent, "unignored": d.Unignored})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO issue_history (issue_id, kind, from_status, to_status, release, details)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6::jsonb)`,
		cur.ID, string(d.History), cur.Status, string(d.Next.Status), in.Promoted.Release, string(details))
	return err
}

func loadReleases(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, projectID int64) ([]grouping.Release, error) {
	rows, err := q.Query(ctx, `SELECT version, date_released, date_created FROM releases WHERE project_id = $1`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (grouping.Release, error) {
		var rel grouping.Release
		var released *time.Time
		var created time.Time
		err := r.Scan(&rel.Version, &released, &created)
		rel.DateReleaseMs, rel.DateCreatedMs = ms(released), created.UnixMilli()
		return rel, err
	})
}

// loadProject reads a project; pgx.ErrNoRows when it does not exist.
func loadProject(ctx context.Context, db DB, id int64) (project, error) {
	p := project{ID: id}
	var days *string
	var variants []byte
	err := db.QueryRow(ctx, `SELECT slug, short_prefix, sentry_project, settings->>'retention_crash_days',
		coalesce(settings->'variants', '[]'::jsonb) FROM projects WHERE id = $1`, id).
		Scan(&p.Slug, &p.Prefix, &p.SentryProject, &days, &variants)
	if err != nil {
		return project{}, err
	}
	var vs []api.Variant
	_ = json.Unmarshal(variants, &vs)
	for _, v := range vs {
		for _, b := range v.Bundles {
			if p.Bundles == nil {
				p.Bundles = map[string]string{}
			}
			p.Bundles[b] = v.Key
		}
	}
	p.Retention = DefaultRetention
	if days != nil {
		if d, err := strconv.Atoi(*days); err == nil && d > 0 {
			p.Retention = time.Duration(d) * 24 * time.Hour
		}
	}
	return p, nil
}

// DefaultRetention is retention_crash_days' default.
const DefaultRetention = 90 * 24 * time.Hour

// deepLink is api.IssueDeepLink.
func deepLink(shortID string) string { return api.IssueDeepLink(shortID) }

// uuidOf turns 32 hex into the dashed form Postgres reads.
func uuidOf(hex32 string) string {
	u, err := uuid.Parse(hex32)
	if err != nil {
		return hex32 // Postgres rejects it; the caller validated already
	}
	return u.String()
}

func ms(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixMilli()
}

func tm(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}
	t := time.UnixMilli(ms).UTC()
	return &t
}
