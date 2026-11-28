// Ported from crashlite internal/api/sentrycli.go @7ce0ebf (author: Hugo).

package sentrycli

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/internal/auth"
)

// Releases: sentry_dart_plugin always runs `releases new` and (by default)
// `releases finalize` after the uploads. hachi keeps the row (releases:
// version, date_created, date_released); everything else in the body
// (dateStarted, refs, commits, url, ref) is accepted and ignored.

type releaseBody struct {
	Version      string   `json:"version"`
	Projects     []string `json:"projects"`
	DateReleased *string  `json:"dateReleased"`
}

type projectSlugName struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// releaseJSON is what sentry-cli deserializes (ReleaseInfo): projects must
// be {slug, name} objects and dateCreated must be present.
type releaseJSON struct {
	Version      string            `json:"version"`
	ShortVersion string            `json:"shortVersion"`
	Ref          *string           `json:"ref"`
	URL          *string           `json:"url"`
	DateCreated  string            `json:"dateCreated"`
	DateReleased *string           `json:"dateReleased"`
	DateStarted  *string           `json:"dateStarted"`
	LastEvent    *string           `json:"lastEvent"`
	FirstEvent   *string           `json:"firstEvent"`
	NewGroups    int               `json:"newGroups"`
	Projects     []projectSlugName `json:"projects"`
}

type releaseRow struct {
	project               auth.ProjectRef
	created               time.Time
	released, first, last *time.Time
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func tsp(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := ts(*t)
	return &s
}

func releaseOut(version string, rows []releaseRow) releaseJSON {
	out := releaseJSON{Version: version, ShortVersion: shortVersion(version), Projects: []projectSlugName{}}
	for i, r := range rows {
		if i == 0 || r.created.Before(parseTS(out.DateCreated)) {
			out.DateCreated = ts(r.created)
		}
		if r.released != nil {
			out.DateReleased = tsp(r.released)
		}
		if r.first != nil {
			out.FirstEvent = tsp(r.first)
		}
		if r.last != nil {
			out.LastEvent = tsp(r.last)
		}
		out.Projects = append(out.Projects, projectSlugName{Slug: r.project.Slug, Name: r.project.Slug})
	}
	if out.DateCreated == "" {
		out.DateCreated = ts(time.Now())
	}
	return out
}

func parseTS(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// shortVersion is Sentry's display form: "com.acme.tide@1.5.1+27" → "1.5.1+27".
func shortVersion(v string) string {
	if _, after, ok := strings.Cut(v, "@"); ok && after != "" {
		return after
	}
	return v
}

// validVersion follows Sentry's rule loosely: non-empty, ≤ 200 bytes, no
// slash or whitespace control characters, not "." / ".." / "latest".
func validVersion(v string) bool {
	if v == "" || len(v) > 200 || v == "." || v == ".." || v == "latest" {
		return false
	}
	return !strings.ContainsAny(v, "/\\\n\r\t")
}

func readReleaseBody(w http.ResponseWriter, r *http.Request) (releaseBody, bool) {
	var b releaseBody
	if err := decodeJSON(r, &b); err != nil {
		writeDetail(w, http.StatusBadRequest, "invalid json body")
		return b, false
	}
	return b, true
}

// releasedAt parses dateReleased; nil when absent (then the column is left
// alone), now when present but unreadable.
func releasedAt(b releaseBody) *time.Time {
	if b.DateReleased == nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, *b.DateReleased)
	if err != nil {
		t = time.Now()
	}
	t = t.UTC()
	return &t
}

func (h *Handler) upsertRelease(ctx context.Context, p auth.ProjectRef, version string, released *time.Time) (releaseRow, error) {
	row := releaseRow{project: p}
	err := h.o.DB.QueryRow(ctx, `
		INSERT INTO releases (project_id, version, date_released) VALUES ($1, $2, $3)
		ON CONFLICT (project_id, version) DO UPDATE
			SET date_released = COALESCE(EXCLUDED.date_released, releases.date_released)
		RETURNING date_created, date_released, first_event, last_event`,
		p.ID, version, released).Scan(&row.created, &row.released, &row.first, &row.last)
	return row, err
}

func (h *Handler) getRelease(ctx context.Context, p auth.ProjectRef, version string) (releaseRow, bool, error) {
	row := releaseRow{project: p}
	err := h.o.DB.QueryRow(ctx, `SELECT date_created, date_released, first_event, last_event
		FROM releases WHERE project_id = $1 AND version = $2`, p.ID, version).
		Scan(&row.created, &row.released, &row.first, &row.last)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false, nil
	}
	return row, err == nil, err
}

// orgProjects is the project list of an org-level release call: the body's
// "projects" (each must be in the token's scope), else the token's own
// projects.
func (h *Handler) orgProjects(w http.ResponseWriter, r *http.Request, refs []string) ([]auth.ProjectRef, bool) {
	if len(refs) == 0 {
		for _, id := range principal(r).ProjectIDs {
			refs = append(refs, strconv.FormatInt(id, 10))
		}
	}
	if len(refs) == 0 {
		writeDetail(w, http.StatusBadRequest, "projects is required")
		return nil, false
	}
	out := make([]auth.ProjectRef, 0, len(refs))
	for _, ref := range refs {
		p, ok := h.bodyProject(w, r, ref)
		if !ok {
			return nil, false
		}
		out = append(out, p)
	}
	return out, true
}

func (h *Handler) writeReleases(w http.ResponseWriter, r *http.Request, status int, ps []auth.ProjectRef, version string, released *time.Time) {
	rows := make([]releaseRow, 0, len(ps))
	for _, p := range ps {
		row, err := h.upsertRelease(r.Context(), p, version, released)
		if err != nil {
			h.internal(w, r, "upsert release", err)
			return
		}
		rows = append(rows, row)
	}
	writeJSON(w, status, releaseOut(version, rows))
}

// POST /api/0/organizations/{org}/releases/ — releases new
func (h *Handler) handleOrgReleaseNew(w http.ResponseWriter, r *http.Request) {
	b, ok := readReleaseBody(w, r)
	if !ok {
		return
	}
	if !validVersion(b.Version) {
		writeDetail(w, http.StatusBadRequest, "version is required and must be a valid release name")
		return
	}
	ps, ok := h.orgProjects(w, r, b.Projects)
	if !ok {
		return
	}
	h.writeReleases(w, r, http.StatusCreated, ps, b.Version, releasedAt(b))
}

// POST /api/0/projects/{org}/{project}/releases/ — releases new
func (h *Handler) handleProjectReleaseNew(w http.ResponseWriter, r *http.Request) {
	p, ok := h.project(w, r, r.PathValue("project"))
	if !ok {
		return
	}
	b, ok := readReleaseBody(w, r)
	if !ok {
		return
	}
	if !validVersion(b.Version) {
		writeDetail(w, http.StatusBadRequest, "version is required and must be a valid release name")
		return
	}
	h.writeReleases(w, r, http.StatusCreated, []auth.ProjectRef{p}, b.Version, releasedAt(b))
}

// PUT /api/0/projects/{org}/{project}/releases/{version}/ — finalize (sets
// dateReleased), set-commits (refs / commits ignored). Creates the row when
// missing so CI never fails on order.
func (h *Handler) handleProjectReleaseUpdate(w http.ResponseWriter, r *http.Request) {
	p, ok := h.project(w, r, r.PathValue("project"))
	if !ok {
		return
	}
	b, ok := readReleaseBody(w, r)
	if !ok {
		return
	}
	h.updateReleaseBody(w, r, []auth.ProjectRef{p}, b)
}

// PUT /api/0/organizations/{org}/releases/{version}/
func (h *Handler) handleOrgReleaseUpdate(w http.ResponseWriter, r *http.Request) {
	b, ok := readReleaseBody(w, r)
	if !ok {
		return
	}
	ps, ok := h.orgProjects(w, r, b.Projects)
	if !ok {
		return
	}
	h.updateReleaseBody(w, r, ps, b)
}

func (h *Handler) updateReleaseBody(w http.ResponseWriter, r *http.Request, ps []auth.ProjectRef, b releaseBody) {
	version := r.PathValue("version")
	if !validVersion(version) {
		writeDetail(w, http.StatusBadRequest, "invalid release name")
		return
	}
	h.writeReleases(w, r, http.StatusOK, ps, version, releasedAt(b))
}

// GET …/releases/{version}/ — releases info
func (h *Handler) handleProjectReleaseGet(w http.ResponseWriter, r *http.Request) {
	p, ok := h.project(w, r, r.PathValue("project"))
	if !ok {
		return
	}
	h.readRelease(w, r, []auth.ProjectRef{p})
}

func (h *Handler) handleOrgReleaseGet(w http.ResponseWriter, r *http.Request) {
	ps, ok := h.orgProjects(w, r, nil)
	if !ok {
		return
	}
	h.readRelease(w, r, ps)
}

func (h *Handler) readRelease(w http.ResponseWriter, r *http.Request, ps []auth.ProjectRef) {
	version := r.PathValue("version")
	var rows []releaseRow
	for _, p := range ps {
		row, found, err := h.getRelease(r.Context(), p, version)
		if err != nil {
			h.internal(w, r, "get release", err)
			return
		}
		if found {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		writeDetail(w, http.StatusNotFound, "The requested resource does not exist")
		return
	}
	writeJSON(w, http.StatusOK, releaseOut(version, rows))
}

// GET …/releases/ — releases list (newest first, at most 100 per project)
func (h *Handler) handleProjectReleaseList(w http.ResponseWriter, r *http.Request) {
	p, ok := h.project(w, r, r.PathValue("project"))
	if !ok {
		return
	}
	h.listReleases(w, r, []auth.ProjectRef{p})
}

func (h *Handler) handleOrgReleaseList(w http.ResponseWriter, r *http.Request) {
	ps, ok := h.orgProjects(w, r, nil)
	if !ok {
		return
	}
	h.listReleases(w, r, ps)
}

func (h *Handler) listReleases(w http.ResponseWriter, r *http.Request, ps []auth.ProjectRef) {
	out := []releaseJSON{}
	for _, p := range ps {
		rows, err := h.o.DB.Query(r.Context(), `SELECT version, date_created, date_released, first_event, last_event
			FROM releases WHERE project_id = $1 ORDER BY date_created DESC, id DESC LIMIT 100`, p.ID)
		if err != nil {
			h.internal(w, r, "list releases", err)
			return
		}
		for rows.Next() {
			var v string
			row := releaseRow{project: p}
			if err := rows.Scan(&v, &row.created, &row.released, &row.first, &row.last); err != nil {
				rows.Close()
				h.internal(w, r, "list releases", err)
				return
			}
			out = append(out, releaseOut(v, []releaseRow{row}))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			h.internal(w, r, "list releases", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}
