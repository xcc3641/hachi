package crashapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/attachments"
	"github.com/xcc3641/hachi/internal/debugfiles"
	"github.com/xcc3641/hachi/internal/grouping"
	"github.com/xcc3641/hachi/internal/httpd"
	"github.com/xcc3641/hachi/pkg/api"
)

// --- GET /v1/releases ---

func (h *Handler) releases(w http.ResponseWriter, r *http.Request) {
	var req api.ReleaseListRequest
	if err := decodeQuery(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	resp, err := h.releaseList(r.Context(), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) releaseList(ctx context.Context, req api.ReleaseListRequest) (api.ReleaseListResponse, error) {
	resp := api.ReleaseListResponse{Releases: []api.Release{}}
	if req.Sort != "" && req.Sort != api.ReleaseSortCreated && req.Sort != api.ReleaseSortVersion {
		return resp, api.Errorf(api.CodeInvalidRequest, "sort must be created or version")
	}
	limit, err := Limit(req.Limit)
	if err != nil {
		return resp, err
	}
	cur, err := ParseCursor(req.Cursor)
	if err != nil {
		return resp, err
	}
	pid, proj, err := h.project(ctx, req.Project)
	if err != nil {
		return resp, err
	}
	rows, err := h.o.DB.Query(ctx, `SELECT r.id, r.version, r.date_created, r.date_released, r.first_event, r.last_event,
		(SELECT count(*) FROM crash_events e WHERE e.project_id = r.project_id AND e.release = r.version),
		(SELECT count(DISTINCT e.issue_id) FROM crash_events e WHERE e.project_id = r.project_id AND e.release = r.version),
		(SELECT count(*) FROM issues i WHERE i.project_id = r.project_id AND i.first_release = r.version)
		FROM releases r WHERE r.project_id = $1`, pid)
	if err != nil {
		return resp, err
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (api.Release, error) {
		var rel api.Release
		var created time.Time
		var released, first, last *time.Time
		err := r.Scan(&rel.ID, &rel.Version, &created, &released, &first, &last, &rel.EventCount, &rel.IssueCount, &rel.NewIssues)
		rel.Project = proj.Slug
		rel.CreatedMs, rel.ReleasedMs, rel.FirstEventMs, rel.LastEventMs = created.UnixMilli(), msOf(released), msOf(first), msOf(last)
		if pkg, ver, build, ok := grouping.ParseRelease(rel.Version); ok {
			rel.Package, rel.VersionName, rel.Build = pkg, ver, build
		} else {
			rel.Package, rel.VersionName, _ = splitLoose(rel.Version)
		}
		return rel, err
	})
	if err != nil {
		return resp, err
	}
	refs, err := h.symbolRefs(ctx, pid)
	if err != nil {
		return resp, err
	}
	have, err := h.debugIDs(ctx, pid)
	if err != nil {
		return resp, err
	}
	for i := range all {
		all[i].Symbols, all[i].MissingDebugIDs = SymbolsFor(all[i].EventCount, refs[all[i].Version], have)
	}
	SortReleases(all, req.Sort)
	start := 0
	if cur.Set {
		start = -1
		for i, rel := range all {
			if strconv.FormatInt(rel.ID, 10) == cur.ID {
				start = i + 1
			}
		}
		if start < 0 {
			return resp, api.Errorf(api.CodeInvalidRequest, "bad cursor")
		}
	}
	page := all[start:]
	if len(page) > limit {
		page = page[:limit]
		last := page[limit-1]
		resp.NextCursor = Cursor{Key: last.CreatedMs, ID: strconv.FormatInt(last.ID, 10)}.String()
	}
	resp.Releases = append(resp.Releases, page...)
	return resp, nil
}

// splitLoose splits "pkg@version" when ParseRelease cannot (no build).
func splitLoose(s string) (pkg, version string, ok bool) {
	if p, v, found := strings.Cut(s, "@"); found {
		return p, v, true
	}
	return "", s, false
}

// SortReleases orders releases: created desc, or newest version first
// (grouping.CompareReleases; time when versions do not compare), ties by
// created desc, id desc.
func SortReleases(rs []api.Release, by string) {
	table := make([]grouping.Release, len(rs))
	for i, r := range rs {
		table[i] = grouping.Release{Version: r.Version, DateReleaseMs: r.ReleasedMs, DateCreatedMs: r.CreatedMs}
	}
	byTime := func(a, b api.Release) int {
		return cmp.Or(cmp.Compare(b.CreatedMs, a.CreatedMs), cmp.Compare(b.ID, a.ID))
	}
	if by != api.ReleaseSortVersion {
		slices.SortStableFunc(rs, byTime)
		return
	}
	slices.SortStableFunc(rs, byTime)
	slices.SortStableFunc(rs, func(a, b api.Release) int {
		if c, ok := grouping.CompareReleases(a.Version, b.Version, table); ok && c != 0 {
			return -c
		}
		return 0
	})
}

// SymbolsFor judges a release: complete when every debug id its events'
// frames needed has a debug file, missing when none has, partial between;
// unknown without events. Events whose frames needed nothing are complete.
func SymbolsFor(events int64, needed []string, have map[string]bool) (api.SymbolsStatus, []string) {
	if events == 0 && len(needed) == 0 {
		return api.SymbolsUnknown, nil
	}
	var missing []string
	for _, id := range needed {
		if !have[id] {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	switch {
	case len(missing) == 0:
		return api.SymbolsComplete, nil
	case len(missing) == len(needed):
		return api.SymbolsMissing, missing
	}
	return api.SymbolsPartial, missing
}

// symbolRefs is release → debug ids the symbolicator looked up for its
// events' frames (data.debug_id of frames marked symbolicated or missing).
func (h *Handler) symbolRefs(ctx context.Context, projectID int64) (map[string][]string, error) {
	rows, err := h.o.DB.Query(ctx, `SELECT DISTINCT e.release, d #>> '{}'
		FROM crash_events e,
		     jsonb_path_query(e.payload, 'lax $.**.frames[*] ? (@.data.symbolicator_status == "missing" || @.data.symbolicator_status == "symbolicated").data.debug_id') d
		WHERE e.project_id = $1 AND e.release IS NOT NULL AND e.symbolication IS NOT NULL`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]map[string]bool{}
	for rows.Next() {
		var rel, id string
		if err := rows.Scan(&rel, &id); err != nil {
			return nil, err
		}
		if seen[rel] == nil {
			seen[rel] = map[string]bool{}
		}
		seen[rel][normID(id)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for rel, ids := range seen {
		for id := range ids {
			out[rel] = append(out[rel], id)
		}
		sort.Strings(out[rel])
	}
	return out, nil
}

func (h *Handler) debugIDs(ctx context.Context, projectID int64) (map[string]bool, error) {
	rows, err := h.o.DB.Query(ctx, `SELECT DISTINCT debug_id FROM debug_files WHERE project_id = $1`, projectID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// --- GET /v1/debug-files ---

func (h *Handler) debugFiles(w http.ResponseWriter, r *http.Request) {
	var req api.DebugFileListRequest
	if err := decodeQuery(r, &req); err != nil {
		h.fail(w, r, err)
		return
	}
	resp, err := h.debugFileList(r.Context(), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	httpd.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) debugFileList(ctx context.Context, req api.DebugFileListRequest) (api.DebugFileListResponse, error) {
	resp := api.DebugFileListResponse{DebugFiles: []api.DebugFile{}}
	limit, err := Limit(req.Limit)
	if err != nil {
		return resp, err
	}
	pid, proj, err := h.project(ctx, req.Project)
	if err != nil {
		return resp, err
	}
	args := []any{pid}
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	where := []string{"project_id = $1"}
	if req.DebugID != "" {
		id, err := debugfiles.NormalizeDebugID(req.DebugID)
		if err != nil {
			return resp, api.Errorf(api.CodeInvalidRequest, "debug_id is not a UUID")
		}
		where = append(where, "debug_id = "+arg(id))
	}
	if req.Kind != "" {
		if !debugfiles.Kind(req.Kind).Valid() {
			return resp, api.Errorf(api.CodeInvalidRequest, "kind must be dart_elf, dsym, dart_symbol_map or proguard")
		}
		where = append(where, "kind = "+arg(string(req.Kind)))
	}
	const created = "floor(extract(epoch FROM created_at) * 1000)::bigint"
	if req.Cursor != "" {
		cur, err := ParseCursor(req.Cursor)
		if err != nil {
			return resp, err
		}
		i := strings.LastIndexByte(cur.ID, '_')
		if i <= 0 {
			return resp, api.Errorf(api.CodeInvalidRequest, "bad cursor")
		}
		k := arg(cur.Key)
		where = append(where, fmt.Sprintf("(%s < %s OR (%s = %s AND (debug_id, kind) > (%s, %s)))",
			created, k, created, k, arg(cur.ID[:i]), arg(cur.ID[i+1:])))
	}
	rows, err := h.o.DB.Query(ctx, fmt.Sprintf(`SELECT debug_id, kind, COALESCE(object_name, ''), size, checksum, created_at, last_used_at
		FROM debug_files WHERE %s ORDER BY %s DESC, debug_id, kind LIMIT %d`, strings.Join(where, " AND "), created, limit+1), args...)
	if err != nil {
		return resp, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (api.DebugFile, error) {
		var f api.DebugFile
		var at time.Time
		var used *time.Time
		err := r.Scan(&f.DebugID, &f.Kind, &f.Name, &f.Size, &f.SHA1, &at, &used)
		f.Project, f.CreatedMs, f.LastUsedMs = proj.Slug, at.UnixMilli(), msOf(used)
		return f, err
	})
	if err != nil {
		return resp, err
	}
	if len(list) > limit {
		list = list[:limit]
		last := list[limit-1]
		resp.NextCursor = Cursor{Key: last.CreatedMs, ID: last.DebugID + "_" + string(last.Kind)}.String()
	}
	resp.DebugFiles = append(resp.DebugFiles, list...)
	return resp, nil
}

// --- GET /v1/attachments/{id} ---

func (h *Handler) attachment(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 || h.o.Attachments == nil {
		h.fail(w, r, notFound("attachment"))
		return
	}
	a, f, err := h.o.Attachments.Open(r.Context(), id)
	if errors.Is(err, attachments.ErrNotFound) {
		err = notFound("attachment")
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer f.Close()
	if !canSee(r.Context(), a.ProjectID) {
		h.fail(w, r, notFound("attachment"))
		return
	}
	attachments.SetDownloadHeaders(w.Header(), a)
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}
