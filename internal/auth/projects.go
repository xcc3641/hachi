package auth

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/pkg/api"
)

var (
	slugRe          = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	prefixRe        = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,31}$`)
	sentryProjectRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// Settings defaults (projects.settings). The API speaks days;
// analytics retention is stored in months: days = round(months × 30.4),
// months = round(days / 30.4), so 25 months ⇔ 760 days.
const (
	defaultAnalyticsMonths = 25
	defaultCrashDays       = 90
	daysPerMonth           = 30.4
)

func monthsToDays(m int) int { return int(math.Round(float64(m) * daysPerMonth)) }
func daysToMonths(d int) int { return max(1, int(math.Round(float64(d)/daysPerMonth))) }

// The icon's bytes stay out of the listing: only its version is read.
const projectCols = `p.id, p.slug, p.name, p.short_prefix, p.sentry_project, p.settings - 'icon', p.created_at,
	p.disabled_at IS NOT NULL,
	coalesce((SELECT k.key FROM ingest_keys k WHERE k.project_id = p.id AND k.kind = 'sentry'
		AND k.disabled_at IS NULL ORDER BY k.id LIMIT 1), ''),
	coalesce(p.settings->'icon'->>'sha', '')`

func scanProject(row pgx.Row) (api.Project, error) {
	var (
		p        api.Project
		settings []byte
		created  time.Time
	)
	if err := row.Scan(&p.ID, &p.Slug, &p.Name, &p.ShortPrefix, &p.SentryProject, &settings, &created,
		&p.Disabled, &p.DSNPublicKey, &p.Icon); err != nil {
		return api.Project{}, err
	}
	p.CreatedMs = created.UnixMilli()
	p.Settings = settingsFromDB(settings)
	p.Sources = sourcesFromDB(settings)
	p.Variants = variantsFromDB(settings)
	return p, nil
}

// variantsFromDB is settings.variants (D34); nil when absent.
func variantsFromDB(raw []byte) []api.Variant {
	var m struct {
		Variants []api.Variant `json:"variants"`
	}
	_ = json.Unmarshal(raw, &m)
	return m.Variants
}

// sourcesFromDB is settings.sources in api.Sources order; absent or empty =
// the App only (every project before D33).
func sourcesFromDB(raw []byte) []api.Source {
	var m struct {
		Sources []api.Source `json:"sources"`
	}
	_ = json.Unmarshal(raw, &m)
	return normSources(m.Sources)
}

func normSources(in []api.Source) []api.Source {
	var out []api.Source
	for _, s := range api.Sources {
		if slices.Contains(in, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []api.Source{api.SourceApp}
	}
	return out
}

// AddSourceSQL adds a source ($2, text) to project $1's settings.sources
// (absent = the App only). Registering a website id and importing a site's
// history run it with web (D33).
const AddSourceSQL = `UPDATE projects SET settings = jsonb_set(settings, '{sources}',
	(SELECT jsonb_agg(DISTINCT x ORDER BY x) FROM jsonb_array_elements_text(
		coalesce(settings->'sources', '["app"]'::jsonb) || jsonb_build_array($2::text)) x))
	WHERE id = $1 AND NOT coalesce(settings->'sources', '["app"]'::jsonb) ? $2::text`

func settingsFromDB(raw []byte) api.ProjectSettings {
	out := api.ProjectSettings{
		GeoEnabled:         true, // on unless turned off (D33)
		EventRetentionDays: monthsToDays(defaultAnalyticsMonths),
		CrashRetentionDays: defaultCrashDays,
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return out
	}
	if v, ok := m["geo_enabled"].(bool); ok {
		out.GeoEnabled = v
	}
	if v, ok := m["retention_analytics_months"].(float64); ok && v > 0 {
		out.EventRetentionDays = monthsToDays(int(v))
	}
	if v, ok := m["retention_crash_days"].(float64); ok && v > 0 {
		out.CrashRetentionDays = int(v)
	}
	if v, ok := m["scrub_fields"].([]any); ok {
		for _, f := range v {
			if s, ok := f.(string); ok {
				out.ScrubFields = append(out.ScrubFields, s)
			}
		}
	}
	return out
}

// settingsPatch is the API-visible subset of projects.settings.
type settingsPatch struct {
	geo         *bool
	sources     *[]api.Source
	eventDays   *int
	crashDays   *int
	scrubFields *[]string
}

// apply edits the stored settings object in place, keeping only keys that
// differ from the defaults and leaving keys the API does not expose
// (scrub_patterns, icon_url, …) untouched.
func (sp settingsPatch) apply(m map[string]any) error {
	if sp.geo != nil {
		if *sp.geo {
			delete(m, "geo_enabled") // the default (D33)
		} else {
			m["geo_enabled"] = false
		}
	}
	if sp.sources != nil {
		for _, src := range *sp.sources {
			if !src.Valid() {
				return invalid("sources must be app and / or web")
			}
		}
		if ns := normSources(*sp.sources); len(ns) == 1 && ns[0] == api.SourceApp {
			delete(m, "sources") // the default
		} else {
			m["sources"] = ns
		}
	}
	if sp.eventDays != nil {
		if *sp.eventDays <= 0 || *sp.eventDays > 36500 {
			return invalid("event_retention_days must be 1–36500")
		}
		if mo := daysToMonths(*sp.eventDays); mo == defaultAnalyticsMonths {
			delete(m, "retention_analytics_months")
		} else {
			m["retention_analytics_months"] = mo
		}
	}
	if sp.crashDays != nil {
		if *sp.crashDays <= 0 || *sp.crashDays > 36500 {
			return invalid("crash_retention_days must be 1–36500")
		}
		if *sp.crashDays == defaultCrashDays {
			delete(m, "retention_crash_days")
		} else {
			m["retention_crash_days"] = *sp.crashDays
		}
	}
	if sp.scrubFields != nil {
		if len(*sp.scrubFields) == 0 {
			delete(m, "scrub_fields")
		} else {
			m["scrub_fields"] = *sp.scrubFields
		}
	}
	return nil
}

// DSN is the Sentry DSN of a project: https://<public key>@<host>/<sentry_project>.
// host is the public host name clients reach (e.g. sentry.example.com);
// "" when host or key is unknown.
func DSN(host, publicKey, sentryProject string) string {
	if host == "" || publicKey == "" || sentryProject == "" {
		return ""
	}
	return "https://" + publicKey + "@" + host + "/" + sentryProject
}

// WithDSN fills p.DSN for host.
func WithDSN(host string, p api.Project) api.Project {
	p.DSN = DSN(host, p.DSNPublicKey, p.SentryProject)
	return p
}

// ListProjects returns every project, disabled ones included, by id.
func (s *Service) ListProjects(ctx context.Context) ([]api.Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectCols+` FROM projects p ORDER BY p.id`)
	if err != nil {
		return nil, dbErr(err)
	}
	defer rows.Close()
	out := []api.Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, dbErr(rows.Err())
}

// GetProject finds a project by slug or numeric id.
func (s *Service) GetProject(ctx context.Context, ref string) (api.Project, error) {
	return s.getProject(ctx, s.pool, ref, false)
}

func (s *Service) getProject(ctx context.Context, q querier, ref string, forUpdate bool) (api.Project, error) {
	where := `p.slug = $1`
	var arg any = ref
	if n, err := strconv.ParseInt(ref, 10, 64); err == nil {
		where, arg = `p.id = $1`, n
	}
	sql := `SELECT ` + projectCols + ` FROM projects p WHERE ` + where
	if forUpdate {
		sql += ` FOR UPDATE OF p`
	}
	p, err := scanProject(q.QueryRow(ctx, sql, arg))
	if errors.Is(err, pgx.ErrNoRows) {
		return api.Project{}, notFound("project %s not found", ref)
	}
	return p, dbErr(err)
}

// CreateProject creates a project in one transaction: claims the short
// prefix in short_prefixes (a prefix used before, even by a project that no
// longer exists, is refused), inserts the project and its issue counter, and
// issues a default hk_pub_ ingest key and a DSN public key. Any conflict
// rolls the whole thing back, prefix included.
func (s *Service) CreateProject(ctx context.Context, a Actor, req api.ProjectCreate) (api.Project, error) {
	req.ShortPrefix = strings.ToUpper(strings.TrimSpace(req.ShortPrefix))
	req.Slug = strings.TrimSpace(req.Slug)
	req.Name = strings.TrimSpace(req.Name)
	if !slugRe.MatchString(req.Slug) {
		return api.Project{}, invalid("slug must match %s", slugRe)
	}
	if !prefixRe.MatchString(req.ShortPrefix) {
		return api.Project{}, invalid("short_prefix must match %s", prefixRe)
	}
	if req.Name == "" {
		req.Name = req.Slug
	}
	if req.SentryProject == "" {
		req.SentryProject = uuid.NewString()
	} else if !sentryProjectRe.MatchString(req.SentryProject) {
		return api.Project{}, invalid("sentry_project must match %s", sentryProjectRe)
	}
	settings := map[string]any{}
	if len(req.Sources) > 0 {
		if err := (settingsPatch{sources: &req.Sources}).apply(settings); err != nil {
			return api.Project{}, err
		}
	}
	if st := req.Settings; st != nil {
		sf := st.ScrubFields
		if err := (settingsPatch{geo: &st.GeoEnabled, eventDays: &st.EventRetentionDays,
			crashDays: &st.CrashRetentionDays, scrubFields: &sf}).apply(settings); err != nil {
			return api.Project{}, err
		}
	}
	settingsJSON, _ := json.Marshal(settings)

	var p api.Project
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO short_prefixes (prefix) VALUES ($1)`, req.ShortPrefix); err != nil {
			if _, ok := uniqueViolation(err); ok {
				return conflict("short_prefix %s was used before", req.ShortPrefix)
			}
			return err
		}
		var id int64
		err := tx.QueryRow(ctx, `INSERT INTO projects (slug, short_prefix, sentry_project, name, settings)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			req.Slug, req.ShortPrefix, req.SentryProject, req.Name, settingsJSON).Scan(&id)
		if c, ok := uniqueViolation(err); ok {
			switch c {
			case "projects_slug_key":
				return conflict("slug %s is taken", req.Slug)
			case "projects_sentry_project_key":
				return conflict("sentry_project %s is taken", req.SentryProject)
			}
			return conflict("project already exists")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_counters (project_id) VALUES ($1)`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ingest_keys (key, project_id, kind, name) VALUES
			($1, $3, 'analytics', $4), ($2, $3, 'sentry', 'dsn')`,
			newIngestKey(), newDSNKey(), id, req.Slug+" default"); err != nil {
			return err
		}
		if err := audit(ctx, tx, a, "project.create", id, "project", strconv.FormatInt(id, 10),
			map[string]any{"slug": req.Slug, "short_prefix": req.ShortPrefix}); err != nil {
			return err
		}
		p, err = s.getProject(ctx, tx, strconv.FormatInt(id, 10), false)
		return err
	})
	if err != nil {
		return api.Project{}, dbErr(err)
	}
	s.Invalidate()
	return p, nil
}

// UpdateProject changes name, disabled and settings; nil fields stay.
func (s *Service) UpdateProject(ctx context.Context, a Actor, ref string, patch api.ProjectPatch) (api.Project, error) {
	var p api.Project
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		cur, err := s.getProject(ctx, tx, ref, true)
		if err != nil {
			return err
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT settings FROM projects WHERE id = $1`, cur.ID).Scan(&raw); err != nil {
			return err
		}
		m := map[string]any{}
		_ = json.Unmarshal(raw, &m)
		if err := (settingsPatch{geo: patch.GeoEnabled, sources: patch.Sources, eventDays: patch.EventRetentionDays,
			crashDays: patch.CrashRetentionDays, scrubFields: patch.ScrubFields}).apply(m); err != nil {
			return err
		}
		settingsJSON, _ := json.Marshal(m)
		name := cur.Name
		if patch.Name != nil {
			name = strings.TrimSpace(*patch.Name)
			if name == "" {
				return invalid("name must not be empty")
			}
		}
		disabled := cur.Disabled
		if patch.Disabled != nil {
			disabled = *patch.Disabled
		}
		if _, err := tx.Exec(ctx, `UPDATE projects SET name = $2, settings = $3,
			disabled_at = CASE WHEN $4 THEN coalesce(disabled_at, now()) ELSE NULL END WHERE id = $1`,
			cur.ID, name, settingsJSON, disabled); err != nil {
			return err
		}
		if err := audit(ctx, tx, a, "project.update", cur.ID, "project", strconv.FormatInt(cur.ID, 10),
			patchDetails(patch)); err != nil {
			return err
		}
		p, err = s.getProject(ctx, tx, strconv.FormatInt(cur.ID, 10), false)
		return err
	})
	if err != nil {
		return api.Project{}, dbErr(err)
	}
	s.Invalidate()
	return p, nil
}

func patchDetails(p api.ProjectPatch) map[string]any {
	b, _ := json.Marshal(p)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	return m
}

// ProjectIDs maps project slugs (or numeric ids) to ids. Empty input → nil
// (= all projects). Unknown → 400 invalid_request.
func (s *Service) ProjectIDs(ctx context.Context, refs []string) ([]int64, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	out := make([]int64, 0, len(refs))
	for _, r := range refs {
		p, err := s.ResolveProject(ctx, r)
		if err != nil {
			var ae *api.Error
			if errors.As(err, &ae) && ae.Code == api.CodeNotFound {
				return nil, invalid("unknown project %s", r)
			}
			return nil, err
		}
		if !slices.Contains(out, p.ID) {
			out = append(out, p.ID)
		}
	}
	return out, nil
}
