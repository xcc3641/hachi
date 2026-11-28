package alert

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/auth"
	"github.com/xcc3641/hachi/pkg/api"
)

// Store reads and writes alert_rules and alert_firings.
type Store struct {
	db *pgxpool.Pool
}

// NewStore wraps pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{db: pool} }

// ErrNotFound: no such rule.
var ErrNotFound = errors.New("alert: rule not found")

const ruleCols = `r.id, r.name, r.enabled, r.trigger, r.project_ids, coalesce(r.min_level, ''), r.environments,
	coalesce(r.spike_threshold, 0), coalesce(r.spike_window_ms, 0), r.cooldown_seconds, r.webhook_url, r.format, r.created_at,
	(SELECT max(f.fired_at) FROM alert_firings f WHERE f.rule_id = r.id AND f.status = 'sent')`

func scanRule(row pgx.Row) (Rule, error) {
	var r Rule
	var trig, lvl, format string
	var windowMs int64
	var cooldown int32
	var last *time.Time
	err := row.Scan(&r.ID, &r.Name, &r.Enabled, &trig, &r.ProjectIDs, &lvl, &r.Environments,
		&r.SpikeThreshold, &windowMs, &cooldown, &r.WebhookURL, &format, &r.CreatedAt, &last)
	if err != nil {
		return r, err
	}
	r.Trigger, r.MinLevel, r.Format = api.AlertTrigger(trig), api.Level(lvl), api.WebhookFormat(format)
	r.SpikeWindow = time.Duration(windowMs) * time.Millisecond
	r.Cooldown = time.Duration(cooldown) * time.Second
	if last != nil {
		r.LastFiredAt = *last
	}
	return r, nil
}

// Rules lists every rule by id.
func (s *Store) Rules(ctx context.Context) ([]Rule, error) {
	rows, err := s.db.Query(ctx, `SELECT `+ruleCols+` FROM alert_rules r ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Rule, error) { return scanRule(r) })
}

// Rule reads one rule.
func (s *Store) Rule(ctx context.Context, id int64) (Rule, error) {
	r, err := scanRule(s.db.QueryRow(ctx, `SELECT `+ruleCols+` FROM alert_rules r WHERE r.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// cooldownSeconds rounds up: a 1 ms cooldown is still a cooldown.
func cooldownSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64((d + time.Second - 1) / time.Second)
}

func nullLevel(l api.Level) *string {
	if l == "" {
		return nil
	}
	s := string(l)
	return &s
}

func nullInt(n int64) *int64 {
	if n <= 0 {
		return nil
	}
	return &n
}

// Create inserts r and its audit row.
func (s *Store) Create(ctx context.Context, r Rule, actor auth.Actor) (Rule, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback(ctx)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO alert_rules
		(name, enabled, trigger, format, webhook_url, cooldown_seconds, project_ids, min_level, environments, spike_threshold, spike_window_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING id`,
		r.Name, r.Enabled, string(r.Trigger), string(r.Format), r.WebhookURL, cooldownSeconds(r.Cooldown), r.ProjectIDs,
		nullLevel(r.MinLevel), r.Environments, nullInt(r.SpikeThreshold), nullInt(r.SpikeWindow.Milliseconds())).Scan(&id)
	if err != nil {
		return r, err
	}
	if err := writeAudit(ctx, tx, actor, "alert_rule.create", id, auditDetails(r)); err != nil {
		return r, err
	}
	if err := tx.Commit(ctx); err != nil {
		return r, err
	}
	return s.Rule(ctx, id)
}

// Update applies edit to rule id under a row lock and writes an audit row.
func (s *Store) Update(ctx context.Context, id int64, edit func(*Rule) error, actor auth.Actor) (Rule, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Rule{}, err
	}
	defer tx.Rollback(ctx)
	r, err := scanRule(tx.QueryRow(ctx, `SELECT `+ruleCols+` FROM alert_rules r WHERE r.id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if err := edit(&r); err != nil {
		return r, err
	}
	_, err = tx.Exec(ctx, `UPDATE alert_rules SET name = $2, enabled = $3, trigger = $4, format = $5, webhook_url = $6,
		cooldown_seconds = $7, project_ids = $8, min_level = $9, environments = $10, spike_threshold = $11,
		spike_window_ms = $12, updated_at = now() WHERE id = $1`,
		id, r.Name, r.Enabled, string(r.Trigger), string(r.Format), r.WebhookURL, cooldownSeconds(r.Cooldown), r.ProjectIDs,
		nullLevel(r.MinLevel), r.Environments, nullInt(r.SpikeThreshold), nullInt(r.SpikeWindow.Milliseconds()))
	if err != nil {
		return r, err
	}
	if err := writeAudit(ctx, tx, actor, "alert_rule.update", id, auditDetails(r)); err != nil {
		return r, err
	}
	if err := tx.Commit(ctx); err != nil {
		return r, err
	}
	return s.Rule(ctx, id)
}

// Delete removes rule id (its firings cascade) and writes an audit row.
func (s *Store) Delete(ctx context.Context, id int64, actor auth.Actor) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var name string
	if err := tx.QueryRow(ctx, `DELETE FROM alert_rules WHERE id = $1 RETURNING name`, id).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if err := writeAudit(ctx, tx, actor, "alert_rule.delete", id, map[string]any{"name": name}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// auditDetails never carries the webhook URL (its path is the secret).
func auditDetails(r Rule) map[string]any {
	return map[string]any{
		"name": r.Name, "enabled": r.Enabled, "trigger": r.Trigger, "format": r.Format,
		"webhook_host": URLHost(r.WebhookURL), "cooldown_ms": r.Cooldown.Milliseconds(), "project_ids": r.ProjectIDs,
	}
}

func writeAudit(ctx context.Context, tx pgx.Tx, a auth.Actor, action string, id int64, details map[string]any) error {
	d, err := json.Marshal(details)
	if err != nil {
		return err
	}
	var tok *int64
	if a.TokenID != 0 {
		tok = &a.TokenID
	}
	name := a.Name
	if name == "" {
		name = "system"
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (actor_token_id, actor, action, object_type, object_id, details)
		VALUES ($1, $2, $3, 'alert_rule', $4, $5)`, tok, name, action, itoa(id), d)
	return err
}

// --- firings ---

// Firing is one alert_firings row about to be sent.
type Firing struct {
	RuleID    int64
	ProjectID int64 // 0 = NULL (test alert)
	IssueID   int64 // 0 = NULL (test alert)
	Kind      Kind
	EventID   string
	Cooldown  time.Duration
	At        time.Time
}

// Result is how one firing ended.
type Result struct {
	Status     string // sent | failed
	Attempts   int
	HTTPStatus int // 0 = no response
	Err        string
}

func nullID(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func nullUUID(eventID string) *string {
	if len(eventID) != 32 {
		return nil
	}
	s := eventID[:8] + "-" + eventID[8:12] + "-" + eventID[12:16] + "-" + eventID[16:20] + "-" + eventID[20:]
	return &s
}

// Claim records a pending firing unless the same (rule, issue, kind) fired
// within f.Cooldown before f.At. ok = false means suppressed by cooldown.
// The check reads alert_firings, so it holds across restarts.
func (s *Store) Claim(ctx context.Context, f Firing) (id int64, ok bool, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	if f.Cooldown > 0 && f.IssueID != 0 {
		key := "hachi-alert:" + itoa(f.RuleID) + ":" + itoa(f.IssueID) + ":" + string(f.Kind)
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
			return 0, false, err
		}
		var recent bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM alert_firings
			WHERE rule_id = $1 AND issue_id = $2 AND kind = $3 AND fired_at > $4)`,
			f.RuleID, f.IssueID, string(f.Kind), f.At.Add(-f.Cooldown)).Scan(&recent); err != nil {
			return 0, false, err
		}
		if recent {
			return 0, false, nil
		}
	}
	if err := tx.QueryRow(ctx, `INSERT INTO alert_firings (rule_id, project_id, issue_id, kind, event_id, status, fired_at)
		VALUES ($1, $2, $3, $4, $5, 'pending', $6) RETURNING id`,
		f.RuleID, nullID(f.ProjectID), nullID(f.IssueID), string(f.Kind), nullUUID(f.EventID), f.At).Scan(&id); err != nil {
		return 0, false, err
	}
	return id, true, tx.Commit(ctx)
}

// Finish writes the outcome of firing id.
func (s *Store) Finish(ctx context.Context, id int64, r Result) error {
	var hs *int
	if r.HTTPStatus != 0 {
		hs = &r.HTTPStatus
	}
	var e *string
	if r.Err != "" {
		e = &r.Err
	}
	_, err := s.db.Exec(ctx, `UPDATE alert_firings SET status = $2, attempts = $3, http_status = $4, error = $5, finished_at = now()
		WHERE id = $1`, id, r.Status, r.Attempts, hs, e)
	return err
}

// Enrich fills what the pipeline's notification does not carry: project
// name and icon, the event's OS and SDK. Best effort.
func (s *Store) Enrich(ctx context.Context, a *Alert) {
	if a.Project.ID != 0 && a.Project.Name == "" {
		var name, slug, icon string
		if s.db.QueryRow(ctx, `SELECT name, slug, coalesce(settings->>'icon_url', '') FROM projects WHERE id = $1`, a.Project.ID).
			Scan(&name, &slug, &icon) == nil {
			a.Project.Name, a.Project.IconURL = name, icon
			if a.Project.Slug == "" {
				a.Project.Slug = slug
			}
		}
	}
	if a.Event.OS == "" && a.Project.ID != 0 {
		if eid := nullUUID(a.Event.EventID); eid != nil {
			_ = s.db.QueryRow(ctx, `SELECT coalesce(os, ''), coalesce(os_version, ''), coalesce(sdk_name, '')
				FROM crash_events WHERE project_id = $1 AND event_id = $2 LIMIT 1`, a.Project.ID, *eid).
				Scan(&a.Event.OS, &a.Event.OSVersion, &a.Event.SDKName)
		}
	}
}

// ProjectSlugs maps project ids to slugs.
func (s *Store) ProjectSlugs(ctx context.Context) (map[int64]string, error) {
	rows, err := s.db.Query(ctx, `SELECT id, slug FROM projects`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var slug string
		if err := rows.Scan(&id, &slug); err != nil {
			return nil, err
		}
		out[id] = slug
	}
	return out, rows.Err()
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
