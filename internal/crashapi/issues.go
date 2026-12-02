package crashapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/pkg/api"
)

const issueSelect = `SELECT i.id, i.project_id, p.slug, p.short_prefix, i.short_number, i.title, COALESCE(i.culprit, ''),
	i.level, i.status, i.substatus IS NOT NULL, COALESCE(i.platform, ''), i.event_count, i.user_count,
	i.first_seen, i.last_seen, COALESCE(i.first_release, ''), COALESCE(i.last_release, ''),
	COALESCE(i.resolved_in_release, ''), i.resolved_in_next_release, i.resolved_at, i.regressed_at,
	COALESCE(i.regressed_release, ''), i.ignore_until, COALESCE(i.ignore_count_limit, 0), i.ignore_count,
	COALESCE(i.legacy_id::text, ''), i.regression_count
	FROM issues i JOIN projects p ON p.id = i.project_id`

// issueRow is an issue plus what the API does not show.
type issueRow struct {
	api.Issue
	ProjectID   int64
	Prefix      string
	Number      int64
	StoreStatus string
	Regressed   bool
	ResolvedAt  *time.Time
	IgnoreCount int64
}

func scanIssue(row pgx.Row) (issueRow, error) {
	var r issueRow
	var first, last time.Time
	var regAt, ignUntil *time.Time
	err := row.Scan(&r.ID, &r.ProjectID, &r.Project, &r.Prefix, &r.Number, &r.Title, &r.Culprit,
		&r.Level, &r.StoreStatus, &r.Regressed, &r.Platform, &r.Count, &r.UserCount,
		&first, &last, &r.FirstRelease, &r.LastRelease,
		&r.ResolvedInRelease, &r.ResolvedInNextRelease, &r.ResolvedAt, &regAt,
		&r.RegressedRelease, &ignUntil, &r.IgnoreCountLimit, &r.IgnoreCount,
		&r.LegacyID, &r.RegressionCount)
	if err != nil {
		return r, err
	}
	r.ShortID = r.Prefix + "-" + strconv.FormatInt(r.Number, 10)
	r.Status = APIStatus(r.StoreStatus, r.Regressed)
	r.FirstSeenMs, r.LastSeenMs = first.UnixMilli(), last.UnixMilli()
	r.ResolvedAtMs, r.RegressedAtMs, r.IgnoreUntilMs = msOf(r.ResolvedAt), msOf(regAt), msOf(ignUntil)
	return r, nil
}

// public is the list / PATCH shape (no detail-only fields).
func (r issueRow) public() api.Issue {
	is := r.Issue
	is.RegressionCount = 0
	return is
}

func (r issueRow) state() grouping.IssueState {
	return grouping.IssueState{
		Status: grouping.Status(r.StoreStatus), Regressed: r.Regressed,
		ResolvedInRelease: r.ResolvedInRelease, ResolvedInNextRelease: r.ResolvedInNextRelease,
		ResolvedAtMs: r.ResolvedAtMs, RegressedAtMs: r.RegressedAtMs, RegressedRelease: r.RegressedRelease,
		IgnoreUntilMs: r.IgnoreUntilMs, IgnoreCountLimit: r.IgnoreCountLimit, IgnoreCount: r.IgnoreCount,
	}
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// findIssue resolves {ref}; issues outside the token's projects are 404.
func (h *Handler) findIssue(ctx context.Context, q querier, ref string, lock bool) (issueRow, error) {
	pr, ok := ParseRef(ref)
	if !ok {
		return issueRow{}, notFound("issue " + ref)
	}
	sql, args := issueSelect+` WHERE i.id = $1`, []any{pr.ID}
	if pr.ID == 0 {
		sql, args = issueSelect+` WHERE p.short_prefix = $1 AND i.short_number = $2`, []any{pr.Prefix, pr.Number}
	}
	if lock {
		sql += ` FOR UPDATE OF i`
	}
	r, err := scanIssue(q.QueryRow(ctx, sql, args...))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !canSee(ctx, r.ProjectID)) {
		return issueRow{}, notFound("issue " + ref)
	}
	return r, err
}

// --- GET /v1/issues ---

func (h *Handler) listIssues(w http.ResponseWriter, r *http.Request) {
	var req api.IssueListRequest
	if err := decodeQuery(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	resp, err := h.issueList(r.Context(), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) issueList(ctx context.Context, req api.IssueListRequest) (api.IssueListResponse, error) {
	resp := api.IssueListResponse{Issues: []api.Issue{}}
	status, onlyRegressed, err := StatusFilter(req.Status)
	if err != nil {
		return resp, err
	}
	levels, err := LevelsAtLeast(req.Level)
	if err != nil {
		return resp, err
	}
	key, err := SortColumn(req.Sort)
	if err != nil {
		return resp, err
	}
	limit, err := Limit(req.Limit)
	if err != nil {
		return resp, err
	}
	cur, err := ParseCursor(req.Cursor)
	if err != nil {
		return resp, err
	}
	var curID int64
	if cur.Set {
		if curID, err = strconv.ParseInt(cur.ID, 10, 64); err != nil {
			return resp, api.Errorf(api.CodeInvalidRequest, "bad cursor")
		}
	}
	ids, err := h.scope(ctx, req.Project)
	if err != nil {
		return resp, err
	}
	var where []string
	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	if ids != nil {
		where = append(where, "i.project_id = ANY("+arg(ids)+")")
	}
	if status != "" {
		where = append(where, "i.status = "+arg(status))
	}
	if onlyRegressed {
		where = append(where, "i.substatus = 'regressed'")
	}
	if levels != nil {
		where = append(where, "i.level = ANY("+arg(levels)+")")
	}
	if q := strings.TrimSpace(req.Query); q != "" {
		p := arg(likePattern(q))
		where = append(where, fmt.Sprintf("(i.title ILIKE %[1]s OR i.culprit ILIKE %[1]s OR (p.short_prefix || '-' || i.short_number) ILIKE %[1]s)", p))
	}
	if req.Environment != "" {
		where = append(where, "EXISTS (SELECT 1 FROM crash_events e WHERE e.project_id = i.project_id AND e.issue_id = i.id AND e.environment = "+arg(req.Environment)+")")
	}
	if req.Release != "" {
		where = append(where, "EXISTS (SELECT 1 FROM crash_events e WHERE e.project_id = i.project_id AND e.issue_id = i.id AND e.release = "+arg(req.Release)+")")
	}
	if req.Variant != "" {
		where = append(where, "EXISTS (SELECT 1 FROM crash_events e WHERE e.project_id = i.project_id AND e.issue_id = i.id AND e.variant = "+arg(req.Variant)+")")
	}
	if ps := PlatformMatches(req.Platform); len(ps) > 0 {
		p := arg(ps)
		where = append(where, fmt.Sprintf("(LOWER(COALESCE(i.platform, '')) = ANY(%[1]s) OR EXISTS (SELECT 1 FROM crash_events e WHERE e.project_id = i.project_id AND e.issue_id = i.id AND (LOWER(COALESCE(e.os, '')) = ANY(%[1]s) OR LOWER(COALESCE(e.platform, '')) = ANY(%[1]s))))", p))
	}
	if req.UnhandledOnly {
		where = append(where, `EXISTS (SELECT 1 FROM crash_events e WHERE e.project_id = i.project_id AND e.issue_id = i.id AND (jsonb_path_exists(e.payload, '$.exception.values[*].mechanism.handled ? (@ == false)') OR jsonb_path_exists(e.payload, '$.exception[*].mechanism.handled ? (@ == false)')))`)
	}
	if req.FromMs > 0 {
		where = append(where, "i.last_seen >= to_timestamp("+arg(float64(req.FromMs))+"::float8 / 1000)")
	}
	if req.ToMs > 0 {
		where = append(where, "i.last_seen < to_timestamp("+arg(float64(req.ToMs))+"::float8 / 1000)")
	}
	if cur.Set {
		where = append(where, fmt.Sprintf("(%s, i.id) < (%s, %s)", key, arg(cur.Key), arg(curID)))
	}
	sql := issueSelect
	if len(where) > 0 {
		sql += " WHERE " + strings.Join(where, " AND ")
	}
	sql += fmt.Sprintf(" ORDER BY %s DESC, i.id DESC LIMIT %d", key, limit+1)
	rows, err := h.o.DB.Query(ctx, sql, args...)
	if err != nil {
		return resp, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (issueRow, error) { return scanIssue(r) })
	if err != nil {
		return resp, err
	}
	if len(list) > limit {
		list = list[:limit]
		last := list[limit-1]
		resp.NextCursor = Cursor{Key: SortKey(req.Sort, last.Issue), ID: strconv.FormatInt(last.ID, 10)}.String()
	}
	for _, it := range list {
		resp.Issues = append(resp.Issues, it.public())
	}
	return resp, nil
}

// --- GET /v1/issues/{ref} ---

const historyLimit = 50

func (h *Handler) getIssue(w http.ResponseWriter, r *http.Request) {
	is, err := h.issueDetail(r.Context(), r.PathValue("ref"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, is)
}

func (h *Handler) issueDetail(ctx context.Context, ref string) (api.Issue, error) {
	row, err := h.findIssue(ctx, h.o.DB, ref, false)
	if err != nil {
		return api.Issue{}, err
	}
	is := row.Issue
	if err := h.o.DB.QueryRow(ctx, `SELECT count(*) FROM issue_fingerprints WHERE issue_id = $1`, row.ID).Scan(&is.FingerprintCount); err != nil {
		return is, err
	}
	evs, _, err := h.eventSummaries(ctx, row, api.IssueEventsRequest{Limit: 1}, 1)
	if err != nil {
		return is, err
	}
	if len(evs) > 0 {
		is.LatestEvent = &evs[0]
	}
	if is.History, err = h.history(ctx, row.ID); err != nil {
		return is, err
	}
	return is, nil
}

func (h *Handler) history(ctx context.Context, issueID int64) ([]api.IssueHistoryEntry, error) {
	rows, err := h.o.DB.Query(ctx, `SELECT * FROM (
		SELECT h.id, h.kind, COALESCE(h.from_status, ''), COALESCE(h.to_status, ''), COALESCE(h.release, ''),
			COALESCE(h.details->>'actor', t.kind || ':' || t.name, ''), h.created_at, h.details
		FROM issue_history h LEFT JOIN tokens t ON t.id = h.actor_token_id
		WHERE h.issue_id = $1 ORDER BY h.created_at DESC, h.id DESC LIMIT $2) x
		ORDER BY 7, 1`, issueID, historyLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (api.IssueHistoryEntry, error) {
		var e api.IssueHistoryEntry
		var from, to string
		var at time.Time
		var details []byte
		if err := r.Scan(&e.ID, &e.Kind, &from, &to, &e.Release, &e.Actor, &at, &details); err != nil {
			return e, err
		}
		e.AtMs = at.UnixMilli()
		e.FromStatus, e.ToStatus = historyStatus(from), historyStatus(to)
		if e.Kind == string(grouping.HistoryRegressed) {
			e.ToStatus = api.StatusRegressed
		}
		if m := rawObject(details); m != nil {
			delete(m, "actor")
			if len(m) > 0 {
				e.Details = m
			}
		}
		return e, nil
	})
}

// historyStatus maps stored history statuses (crashlite's open too).
func historyStatus(s string) api.IssueStatus {
	if s == "open" {
		return api.StatusUnresolved
	}
	return api.IssueStatus(s)
}

// --- PATCH /v1/issues/{ref} ---

func (h *Handler) patchIssue(w http.ResponseWriter, r *http.Request) {
	var p api.IssuePatch
	if !httpd.ReadJSON(w, r, &p) {
		return
	}
	change, aerr := p.Normalize()
	if aerr != nil {
		h.fail(w, r, aerr)
		return
	}
	is, err := h.applyChange(r.Context(), r.PathValue("ref"), change)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, is)
}

// applyChange runs a person's status change in one transaction: lock the
// issue row (the pipeline deciding a regression waits), apply
// grouping.ApplyResolve, update issues, write issue_history and audit_log.
func (h *Handler) applyChange(ctx context.Context, ref string, c api.IssueChange) (api.Issue, error) {
	pr, _ := httpd.PrincipalFrom(ctx)
	now := h.o.Now()
	rr, err := ResolveRequestFor(c, now.UnixMilli())
	if err != nil {
		return api.Issue{}, err
	}
	tx, err := h.o.DB.Begin(ctx)
	if err != nil {
		return api.Issue{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	cur, err := h.findIssue(ctx, tx, ref, true)
	if err != nil {
		return api.Issue{}, err
	}
	if rr.Action == grouping.ActionResolveInNextRelease {
		rr.IssueRelease = cur.LastRelease
		if rr.IssueRelease == "" {
			rr.IssueRelease = cur.FirstRelease
		}
		if rr.Releases, err = loadReleases(ctx, tx, cur.ProjectID); err != nil {
			return api.Issue{}, err
		}
	}
	next, hist, err := grouping.ApplyResolve(cur.state(), rr)
	if err != nil {
		return api.Issue{}, api.Errorf(api.CodeInvalidRequest, "%s", strings.TrimPrefix(err.Error(), "grouping: "))
	}
	resolvedAt := cur.ResolvedAt
	if next.ResolvedAtMs != cur.ResolvedAtMs {
		t := time.UnixMilli(next.ResolvedAtMs).UTC()
		resolvedAt = &t
	}
	var ignUntil *time.Time
	if next.IgnoreUntilMs > 0 {
		t := time.UnixMilli(next.IgnoreUntilMs).UTC()
		ignUntil = &t
	}
	var ignLimit *int64
	if next.IgnoreCountLimit > 0 {
		ignLimit = &next.IgnoreCountLimit
	}
	resolving := next.Status == grouping.StatusResolved
	var actorID *int64
	if pr.TokenID != 0 {
		actorID = &pr.TokenID
	}
	if _, err := tx.Exec(ctx, `UPDATE issues SET status = $2, substatus = NULL, resolved_at = $3,
		resolved_in_release = NULLIF($4, ''), resolved_in_next_release = $5,
		resolved_by = CASE WHEN $6 THEN $7 ELSE resolved_by END,
		ignore_until = $8, ignore_count_limit = $9, ignore_count = $10 WHERE id = $1`,
		cur.ID, string(next.Status), resolvedAt, next.ResolvedInRelease, next.ResolvedInNextRelease,
		resolving, actorID, ignUntil, ignLimit, next.IgnoreCount); err != nil {
		return api.Issue{}, err
	}
	actor := pr.Actor().Name
	from := APIStatus(cur.StoreStatus, cur.Regressed)
	to := api.IssueStatus(next.Status)
	details := map[string]any{"from": from, "to": to, "actor": actor}
	if hist.ResolvedInRelease != "" {
		details["resolved_in_release"] = hist.ResolvedInRelease
	}
	if hist.ResolvedInNextRelease {
		details["resolved_in_next_release"] = true
	}
	if next.IgnoreUntilMs > 0 {
		details["ignore_until_ms"] = next.IgnoreUntilMs
	}
	if next.IgnoreCountLimit > 0 {
		details["ignore_count"] = next.IgnoreCountLimit
	}
	dj, _ := json.Marshal(details)
	if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, kind, from_status, to_status, release, actor_token_id, details)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7::jsonb)`,
		cur.ID, string(hist.Kind), cur.StoreStatus, string(next.Status), hist.ResolvedInRelease, actorID, string(dj)); err != nil {
		return api.Issue{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_log (actor_token_id, actor, action, project_id, object_type, object_id, details)
		VALUES ($1, $2, 'issue.status_changed', $3, 'issue', $4, $5::jsonb)`,
		actorID, actor, cur.ProjectID, cur.ShortID, string(dj)); err != nil {
		return api.Issue{}, err
	}
	out, err := h.findIssue(ctx, tx, strconv.FormatInt(cur.ID, 10), false)
	if err != nil {
		return api.Issue{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return api.Issue{}, err
	}
	return out.public(), nil
}

func loadReleases(ctx context.Context, q querier, projectID int64) ([]grouping.Release, error) {
	rows, err := q.Query(ctx, `SELECT version, date_released, date_created FROM releases WHERE project_id = $1`, projectID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (grouping.Release, error) {
		var rel grouping.Release
		var released *time.Time
		var created time.Time
		err := r.Scan(&rel.Version, &released, &created)
		rel.DateReleaseMs, rel.DateCreatedMs = msOf(released), created.UnixMilli()
		return rel, err
	})
}
