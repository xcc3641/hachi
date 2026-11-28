// Package sources moves a project layout of one project per site
// (<app>-web, D31) to one project with several sources (D33): the web site's
// data goes into the App's project as its web source. It also sets every
// project's source list from its data and turns geo on everywhere.
//
// Migrate is safe to run again: a merged pair has nothing left to move, and
// events that reached the old project after a run's cutoff (an ingest
// process still holding the old key cache, at most a minute) are moved by
// the next run.
package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/pkg/api"
)

// Options configure one run.
type Options struct {
	PG *pgxpool.Pool
	CH driver.Conn
	// Maps are explicit from → to slugs. Empty: every project <x>-web whose
	// <x> exists.
	Maps   map[string]string
	DryRun bool
	TZ     *time.Location // day borders of the active-user windows; default Asia/Tokyo
	Now    func() time.Time
}

// Window is one active-user window: the last Days days in TZ, today
// included.
type Window struct {
	Days int `json:"days"`
	// People per project and source, from daily_users (what the console's
	// active users read).
	ToApp   uint64 `json:"to_app"`
	ToWeb   uint64 `json:"to_web"`
	FromApp uint64 `json:"from_app"`
	FromWeb uint64 `json:"from_web"`
	// ToVariant: to's App people in the merge's variant (D34), counted
	// exactly on events; only for a variant merge.
	ToVariant uint64 `json:"to_variant,omitempty"`
}

// Merge is one from → to pair.
type Merge struct {
	From    string `json:"from"`
	Variant string `json:"variant,omitempty"` // from becomes this App variant of to (D34)
	To      string `json:"to"`
	Skipped string `json:"skipped,omitempty"` // why nothing was done
	Done    bool   `json:"done,omitempty"`    // merged before this run, nothing left

	Keys     int64    `json:"keys"`     // website ids moved (dry run: to move)
	Tokens   int64    `json:"tokens"`   // tokens scoped to from that now see to
	Profiles int64    `json:"profiles"` // Postgres profiles moved
	Aliases  int64    `json:"aliases"`  // Postgres aliases moved
	Events   uint64   `json:"events"`   // ClickHouse events moved
	Left     uint64   `json:"left"`     // events newer than the cutoff, still in from
	Before   []Window `json:"before"`
	After    []Window `json:"after,omitempty"`
}

// SourceChange is a project whose sources the run set from its data.
type SourceChange struct {
	Project string       `json:"project"`
	From    []api.Source `json:"from"`
	To      []api.Source `json:"to"`
}

// Report is what a run did (or, dry, would do).
type Report struct {
	DryRun   bool           `json:"dry_run"`
	CutoffMs int64          `json:"cutoff_ms"`
	Merges   []Merge        `json:"merges"`
	Sources  []SourceChange `json:"sources"`
	GeoOn    []string       `json:"geo_on"` // projects whose geo was off
	// Renamed are <x>-web projects with no <x>: a site without an App,
	// renamed <x> like the other web-only projects ("ivory-web → ivory").
	Renamed []string `json:"renamed"`
}

// Windows are the active-user windows of the report.
var Windows = []int{7, 30}

type project struct {
	id       int64
	slug     string
	disabled bool
}

// Migrate runs the migration.
func Migrate(ctx context.Context, o Options) (Report, error) {
	if o.PG == nil || o.CH == nil {
		return Report{}, errors.New("sources: needs Postgres and ClickHouse")
	}
	if o.TZ == nil {
		o.TZ, _ = time.LoadLocation("Asia/Tokyo")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	rep := Report{DryRun: o.DryRun, Merges: []Merge{}, Sources: []SourceChange{}, GeoOn: []string{}, Renamed: []string{}}
	projects, err := loadProjects(ctx, o.PG)
	if err != nil {
		return rep, err
	}
	pairs, err := pairsOf(projects, o.Maps)
	if err != nil {
		return rep, err
	}
	into := map[int64]int64{} // merged (or, dry, to merge) from → to
	for _, pr := range pairs {
		m, err := o.merge(ctx, pr, &rep)
		rep.Merges = append(rep.Merges, m)
		if err != nil {
			return rep, fmt.Errorf("%s → %s: %w", pr.from.slug, pr.to.slug, err)
		}
		if m.Skipped == "" {
			into[pr.from.id] = pr.to.id
		}
	}
	if len(o.Maps) == 0 {
		if rep.Renamed, err = o.rename(ctx, projects); err != nil {
			return rep, err
		}
	}
	if rep.Sources, err = o.sources(ctx, into); err != nil {
		return rep, err
	}
	if rep.GeoOn, err = o.geoOn(ctx); err != nil {
		return rep, err
	}
	return rep, nil
}

func loadProjects(ctx context.Context, pool *pgxpool.Pool) (map[string]project, error) {
	rows, err := pool.Query(ctx, `SELECT id, slug, disabled_at IS NOT NULL FROM projects`)
	if err != nil {
		return nil, err
	}
	out := map[string]project{}
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.id, &p.slug, &p.disabled); err != nil {
			return nil, err
		}
		out[p.slug] = p
	}
	return out, rows.Err()
}

// rename drops -web from enabled <x>-web projects that have no <x>.
func (o Options) rename(ctx context.Context, ps map[string]project) ([]string, error) {
	var out []string
	for slug, p := range ps {
		base, ok := strings.CutSuffix(slug, "-web")
		if _, taken := ps[base]; !ok || taken || p.disabled {
			continue
		}
		if !o.DryRun {
			if _, err := o.PG.Exec(ctx, `UPDATE projects SET slug = $2 WHERE id = $1`, p.id, base); err != nil {
				return nil, fmt.Errorf("rename %s: %w", slug, err)
			}
			if _, err := o.PG.Exec(ctx, `INSERT INTO audit_log (actor, action, project_id, object_type, object_id, details)
				VALUES ('cli:migrate-sources', 'project.rename', $1, 'project', ($1::bigint)::text,
				jsonb_build_object('from', $2::text, 'to', $3::text))`, p.id, slug, base); err != nil {
				return nil, err
			}
		}
		out = append(out, slug+" → "+base)
	}
	slices.Sort(out)
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// pairsOf is the explicit maps, else every <x>-web with an <x>, by slug.
// pair is one merge: from's data into to, as its web source, or (variant
// set) as one App variant of to (D34).
type pair struct {
	from, to project
	variant  string
}

func pairsOf(ps map[string]project, maps map[string]string) ([]pair, error) {
	if len(maps) == 0 {
		maps = map[string]string{}
		for slug := range ps {
			if base, ok := strings.CutSuffix(slug, "-web"); ok {
				if _, has := ps[base]; has {
					maps[slug] = base
				}
			}
		}
	}
	var out []pair
	for from, to := range maps {
		to, variant, _ := strings.Cut(to, ":")
		if variant != "" && !api.ValidVariantKey(variant) {
			return nil, fmt.Errorf("%s: bad variant %q", from, variant)
		}
		f, ok := ps[from]
		if !ok {
			return nil, fmt.Errorf("no project %q", from)
		}
		t, ok := ps[to]
		if !ok {
			return nil, fmt.Errorf("no project %q", to)
		}
		if f.id == t.id {
			return nil, fmt.Errorf("%s: from and to are the same project", from)
		}
		if t.disabled {
			return nil, fmt.Errorf("%s is disabled", to)
		}
		out = append(out, pair{f, t, variant})
	}
	slices.SortFunc(out, func(a, b pair) int { return strings.Compare(a.from.slug, b.from.slug) })
	return out, nil
}

func (o Options) merge(ctx context.Context, pr pair, rep *Report) (Merge, error) {
	from, to, variant := pr.from, pr.to, pr.variant
	m := Merge{From: from.slug, To: to.slug, Variant: variant}
	var crash int64
	if err := o.PG.QueryRow(ctx, `SELECT (SELECT count(*) FROM issues WHERE project_id = $1)
		+ (SELECT count(*) FROM releases WHERE project_id = $1)
		+ (SELECT count(*) FROM debug_files WHERE project_id = $1)`, from.id).Scan(&crash); err != nil {
		return m, err
	}
	if crash > 0 {
		m.Skipped = "has crash data (issues / releases / debug files); merge by hand"
		return m, nil
	}
	if variant != "" {
		// A DSN names its project's sentry_project, so it cannot move.
		var dsn int64
		if err := o.PG.QueryRow(ctx, `SELECT count(*) FROM ingest_keys WHERE project_id = $1 AND kind = 'sentry'
			AND disabled_at IS NULL AND last_used_at IS NOT NULL`, from.id).Scan(&dsn); err != nil {
			return m, err
		}
		if dsn > 0 {
			m.Skipped = "its DSN is in use; a DSN cannot move to another project"
			return m, nil
		}
	}
	// Website ids move; for an App variant its analytics keys move too.
	if err := o.PG.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM ingest_keys WHERE project_id = $1 AND (kind = 'umami' OR $2 AND kind = 'analytics')),
		(SELECT count(*) FROM tokens WHERE $1 = ANY(project_ids)),
		(SELECT count(*) FROM profiles WHERE project_id = $1),
		(SELECT count(*) FROM aliases WHERE project_id = $1)`, from.id, variant != "").
		Scan(&m.Keys, &m.Tokens, &m.Profiles, &m.Aliases); err != nil {
		return m, err
	}
	if err := o.CH.QueryRow(ctx, `SELECT count() FROM events FINAL WHERE project_id = ? SETTINGS max_threads = 2`,
		from.id).Scan(&m.Events); err != nil {
		return m, err
	}
	var err error
	if m.Before, err = o.windows(ctx, from.id, to.id, variant); err != nil {
		return m, err
	}
	if m.Keys == 0 && m.Tokens == 0 && m.Profiles == 0 && m.Aliases == 0 && m.Events == 0 && from.disabled {
		m.Done = true
		return m, nil
	}
	if o.DryRun {
		return m, nil
	}

	// Postgres first: new website hits go to `to` from the next key cache
	// reload on (at most a minute), and the old project stops taking any.
	err = pgx.BeginFunc(ctx, o.PG, func(tx pgx.Tx) error {
		f, t := from.id, to.id
		steps := []struct {
			n    *int64
			sql  string
			args []any
		}{
			{&m.Keys, `UPDATE ingest_keys SET project_id = $2, variant = CASE WHEN kind = 'umami' THEN variant ELSE $3 END
				WHERE project_id = $1 AND (kind = 'umami' OR $3 <> '' AND kind = 'analytics')`, []any{f, t, variant}},
			// The variant joins to's list (label: variantLabels, else the key).
			{nil, `UPDATE projects SET settings = jsonb_set(settings, '{variants}',
				coalesce(settings->'variants', '[]'::jsonb) || jsonb_build_array(jsonb_build_object('key', $2::text, 'label', $3::text)))
				WHERE id = $1 AND $2 <> '' AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(coalesce(settings->'variants', '[]'::jsonb)) v
				WHERE v->>'key' = $2)`, []any{t, variant, variantLabel(variant)}},
			{&m.Tokens, `UPDATE tokens SET project_ids = (SELECT array_agg(DISTINCT x ORDER BY x)
				FROM unnest(array_replace(project_ids, $1::bigint, $2::bigint)) x) WHERE $1 = ANY(project_ids)`, []any{f, t}},
			// The same id on both sides is the same person (an identify that
			// links the site to the App, D33): `to`'s row wins.
			{&m.Profiles, `UPDATE profiles s SET project_id = $2 WHERE s.project_id = $1
				AND NOT EXISTS (SELECT 1 FROM profiles d WHERE d.project_id = $2 AND d.distinct_id = s.distinct_id)`, []any{f, t}},
			{&m.Aliases, `UPDATE aliases s SET project_id = $2 WHERE s.project_id = $1
				AND NOT EXISTS (SELECT 1 FROM aliases d WHERE d.project_id = $2 AND d.anon_id = s.anon_id)`, []any{f, t}},
			{nil, `DELETE FROM profiles WHERE project_id = $1`, []any{f}},
			{nil, `DELETE FROM aliases WHERE project_id = $1`, []any{f}},
			{nil, `UPDATE projects SET disabled_at = coalesce(disabled_at, now()) WHERE id = $1`, []any{f}},
			{nil, `INSERT INTO audit_log (actor, action, project_id, object_type, object_id, details)
				VALUES ('cli:migrate-sources', 'project.merge_source', $2, 'project', ($1::bigint)::text,
				jsonb_build_object('from', $3::text, 'to', $4::text, 'variant', $5::text))`, []any{f, t, from.slug, to.slug, variant}},
		}
		for _, s := range steps {
			tag, err := tx.Exec(ctx, s.sql, s.args...)
			if err != nil {
				return err
			}
			if s.n != nil {
				*s.n = tag.RowsAffected()
			}
		}
		return nil
	})
	if err != nil {
		return m, err
	}

	cutoff := o.Now().UTC()
	rep.CutoffMs = cutoff.UnixMilli()
	if m.Events, m.Left, err = o.moveCH(ctx, from.id, to.id, variant, cutoff); err != nil {
		return m, err
	}
	m.After, err = o.windows(ctx, from.id, to.id, variant)
	return m, err
}

const eventCols = `event_id, ts, client_ts, received_at, name, distinct_id, session_id, platform, os, os_version,
	app_version, build, device_model, locale, environment, country, tz_offset, sdk, props, import_source`

// moveCH copies from's events (received up to cutoff), profiles and aliases
// to `to` (the materialized views fill to's rollups), checks the copy, then
// deletes from's rows.
func (o Options) moveCH(ctx context.Context, from, to int64, variant string, cutoff time.Time) (moved, left uint64, err error) {
	ins := []string{
		`INSERT INTO events (project_id, variant, ` + eventCols + `) SELECT ?, if(? = '', variant, ?), ` + eventCols +
			` FROM events FINAL WHERE project_id = ? AND received_at <= ? SETTINGS max_threads = 2`,
		`INSERT INTO profiles (project_id, distinct_id, props, first_seen, last_seen, is_deleted, updated_at)
			SELECT ?, distinct_id, props, first_seen, last_seen, is_deleted, updated_at FROM profiles FINAL
			WHERE project_id = ? AND distinct_id NOT IN (SELECT distinct_id FROM profiles WHERE project_id = ?)`,
		`INSERT INTO aliases (project_id, anon_id, distinct_id, updated_at)
			SELECT ?, anon_id, distinct_id, updated_at FROM aliases FINAL
			WHERE project_id = ? AND anon_id NOT IN (SELECT anon_id FROM aliases WHERE project_id = ?)`,
	}
	if err = o.CH.Exec(ctx, ins[0], to, variant, variant, from, cutoff); err != nil {
		return 0, 0, fmt.Errorf("copy events: %w", err)
	}
	for _, q := range ins[1:] {
		if err = o.CH.Exec(ctx, q, to, from, to); err != nil {
			return 0, 0, fmt.Errorf("copy people: %w", err)
		}
	}
	var src, got uint64
	if err = o.CH.QueryRow(ctx, `SELECT count() FROM events FINAL WHERE project_id = ? AND received_at <= ? SETTINGS max_threads = 2`,
		from, cutoff).Scan(&src); err != nil {
		return 0, 0, err
	}
	if err = o.CH.QueryRow(ctx, `SELECT count() FROM events FINAL WHERE project_id = ? AND event_id IN
		(SELECT event_id FROM events WHERE project_id = ? AND received_at <= ?) SETTINGS max_threads = 2`,
		to, from, cutoff).Scan(&got); err != nil {
		return 0, 0, err
	}
	if got != src {
		return 0, 0, fmt.Errorf("copied %d of %d events; nothing deleted, run again", got, src)
	}
	dels := []struct {
		sql  string
		args []any
	}{
		{`ALTER TABLE events DELETE WHERE project_id = ? AND received_at <= ? SETTINGS mutations_sync = 2`, []any{from, cutoff}},
		{`ALTER TABLE profiles DELETE WHERE project_id = ? SETTINGS mutations_sync = 2`, []any{from}},
		{`ALTER TABLE aliases DELETE WHERE project_id = ? SETTINGS mutations_sync = 2`, []any{from}},
		{`ALTER TABLE daily_users DELETE WHERE project_id = ? SETTINGS mutations_sync = 2`, []any{from}},
		{`ALTER TABLE event_names DELETE WHERE project_id = ? SETTINGS mutations_sync = 2`, []any{from}},
		{`ALTER TABLE property_keys DELETE WHERE project_id = ? SETTINGS mutations_sync = 2`, []any{from}},
	}
	for _, d := range dels {
		if err = o.CH.Exec(ctx, d.sql, d.args...); err != nil {
			return src, 0, fmt.Errorf("delete old rows: %w", err)
		}
	}
	if err = o.CH.QueryRow(ctx, `SELECT count() FROM events WHERE project_id = ?`, from).Scan(&left); err != nil {
		return src, 0, err
	}
	return src, left, nil
}

// windows counts each project's people per source over Windows.
func (o Options) windows(ctx context.Context, from, to int64, variant string) ([]Window, error) {
	now := o.Now().In(o.TZ)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, o.TZ)
	out := make([]Window, 0, len(Windows))
	for _, d := range Windows {
		w := Window{Days: d}
		start := today.AddDate(0, 0, 1-d).UTC()
		rows, err := o.CH.Query(ctx, `SELECT project_id, platform = 'web', uniqMerge(users) FROM daily_users
			WHERE project_id IN (?, ?) AND hour >= ? GROUP BY project_id, platform = 'web'`, from, to, start)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var pid int64
			var web bool
			var n uint64
			if err := rows.Scan(&pid, &web, &n); err != nil {
				rows.Close()
				return nil, err
			}
			switch {
			case pid == to && web:
				w.ToWeb = n
			case pid == to:
				w.ToApp = n
			case web:
				w.FromWeb = n
			default:
				w.FromApp = n
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if variant != "" {
			if err := o.CH.QueryRow(ctx, `SELECT uniqExact(distinct_id) FROM events WHERE project_id = ? AND platform != 'web'
				AND variant = ? AND ts >= ? SETTINGS max_threads = 2`, to, variant, start).Scan(&w.ToVariant); err != nil {
				return nil, err
			}
		}
		out = append(out, w)
	}
	return out, nil
}

// variantLabel is the label a new variant gets: the language for the
// usual store-listing keys, else the key.
func variantLabel(key string) string {
	if l, ok := map[string]string{"ja": "日文版", "en": "英文版", "zh": "中文版", "ko": "韩文版"}[key]; ok {
		return l
	}
	return key
}

// sources sets every enabled project's settings.sources from what it has
// (merged pairs included): the App = App events, issues, a used App key, or
// being the <app> of an <app>-web; web = web events or a website id. A
// project with neither keeps its list.
func (o Options) sources(ctx context.Context, into map[int64]int64) ([]SourceChange, error) {
	target := map[int64]bool{} // <app> of an <app>-web: the App, data or not
	for _, to := range into {
		target[to] = true
	}
	has := map[int64]map[api.Source]bool{}
	mark := func(pid int64, s api.Source) {
		if to, ok := into[pid]; ok {
			pid = to
		}
		if has[pid] == nil {
			has[pid] = map[api.Source]bool{}
		}
		has[pid][s] = true
	}
	rows, err := o.CH.Query(ctx, `SELECT DISTINCT project_id, platform = 'web' FROM daily_users SETTINGS max_threads = 2`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var pid int64
		var web bool
		if err := rows.Scan(&pid, &web); err != nil {
			rows.Close()
			return nil, err
		}
		mark(pid, map[bool]api.Source{true: api.SourceWeb, false: api.SourceApp}[web])
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	prow, err := o.PG.Query(ctx, `SELECT p.id, p.slug, coalesce(p.settings->'sources', '[]'::jsonb)::text,
		EXISTS (SELECT 1 FROM issues i WHERE i.project_id = p.id)
		  OR EXISTS (SELECT 1 FROM ingest_keys k WHERE k.project_id = p.id AND k.kind IN ('analytics', 'sentry') AND k.last_used_at IS NOT NULL),
		EXISTS (SELECT 1 FROM ingest_keys k WHERE k.project_id = p.id AND k.kind = 'umami' AND k.disabled_at IS NULL)
		FROM projects p WHERE p.disabled_at IS NULL ORDER BY p.slug`)
	// (A merged from's website ids moved to `to` in the run; a dry run's
	// still sit on from, and from's web events stand for them.)
	if err != nil {
		return nil, err
	}
	type cand struct {
		id  int64
		chg SourceChange
	}
	var cands []cand
	for prow.Next() {
		var c cand
		var cur string
		var app, web bool
		if err := prow.Scan(&c.id, &c.chg.Project, &cur, &app, &web); err != nil {
			prow.Close()
			return nil, err
		}
		if _, merged := into[c.id]; merged {
			continue
		}
		var from []api.Source
		_ = json.Unmarshal([]byte(cur), &from)
		if len(from) == 0 {
			from = []api.Source{api.SourceApp}
		}
		c.chg.From = from
		if app || has[c.id][api.SourceApp] || target[c.id] {
			c.chg.To = append(c.chg.To, api.SourceApp)
		}
		if web || has[c.id][api.SourceWeb] {
			c.chg.To = append(c.chg.To, api.SourceWeb)
		}
		if len(c.chg.To) > 0 && !slices.Equal(c.chg.To, from) {
			cands = append(cands, c)
		}
	}
	prow.Close()
	if err := prow.Err(); err != nil {
		return nil, err
	}
	out := []SourceChange{}
	for _, c := range cands {
		if !o.DryRun {
			b, _ := json.Marshal(c.chg.To)
			if _, err := o.PG.Exec(ctx, `UPDATE projects SET settings = jsonb_set(settings, '{sources}', $2::jsonb) WHERE id = $1`,
				c.id, string(b)); err != nil {
				return nil, err
			}
		}
		out = append(out, c.chg)
	}
	return out, nil
}

// geoOn drops geo_enabled = false: geo is on by default (D33).
func (o Options) geoOn(ctx context.Context) ([]string, error) {
	q := `SELECT slug FROM projects WHERE settings->'geo_enabled' = 'false'::jsonb ORDER BY slug`
	if !o.DryRun {
		q = `UPDATE projects SET settings = settings - 'geo_enabled' WHERE settings->'geo_enabled' = 'false'::jsonb RETURNING slug`
	}
	rows, err := o.PG.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, s)
	}
	rows.Close()
	slices.Sort(out)
	return out, rows.Err()
}
