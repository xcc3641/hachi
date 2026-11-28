package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/pkg/api"
)

// --- ingest keys ---

// Ingest key kinds (ingest_keys.kind).
const (
	KeyAnalytics = "analytics" // hk_pub_…, POST /v1/batch
	KeySentry    = "sentry"    // DSN public key, /api/{project}/envelope/
	KeyUmami     = "umami"     // Umami website id (UUID, original value), POST /api/send
)

// Key is one row of ingest_keys. Both kinds are public values and shown in
// full.
type Key struct {
	ID         int64  `json:"id"`
	ProjectID  int64  `json:"project_id"`
	Project    string `json:"project"`
	Kind       string `json:"kind"`
	Key        string `json:"key"`
	Name       string `json:"name"`
	Disabled   bool   `json:"disabled,omitempty"`
	CreatedMs  int64  `json:"created_ms"`
	LastUsedMs int64  `json:"last_used_ms,omitempty"`
	Variant    string `json:"variant,omitempty"` // App variant (D34)
}

// API is the wire form (GET /v1/keys).
func (k Key) API() api.IngestKey {
	return api.IngestKey{ID: k.ID, Project: k.Project, Key: k.Key, Kind: k.Kind, Source: api.SourceOfKey(k.Kind), Variant: k.Variant,
		Name: k.Name, Disabled: k.Disabled,
		CreatedMs: k.CreatedMs, LastUsedMs: k.LastUsedMs}
}

const keyCols = `k.id, k.project_id, p.slug, k.kind, k.key, k.name, k.disabled_at IS NOT NULL, k.created_at, k.last_used_at, k.variant
	FROM ingest_keys k JOIN projects p ON p.id = k.project_id`

func scanKey(row pgx.Row) (Key, error) {
	var (
		k        Key
		created  time.Time
		lastUsed *time.Time
	)
	if err := row.Scan(&k.ID, &k.ProjectID, &k.Project, &k.Kind, &k.Key, &k.Name, &k.Disabled, &created, &lastUsed, &k.Variant); err != nil {
		return Key{}, err
	}
	k.CreatedMs = created.UnixMilli()
	k.LastUsedMs = ms(lastUsed)
	return k, nil
}

func ms(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixMilli()
}

// CreateIngestKey issues a new key for a project: kind analytics (hk_pub_…)
// or sentry (a DSN public key).
func (s *Service) CreateIngestKey(ctx context.Context, a Actor, project, kind, name string) (Key, error) {
	return s.CreateIngestKeyValue(ctx, a, project, kind, "", name)
}

// CreateIngestKeyValue is CreateIngestKey with a given key value, which only
// kind umami takes (and requires): an existing Umami website id is
// registered with its original value so the sites keep their
// data-website-id (D29). It adds web to the project's sources (D33).
func (s *Service) CreateIngestKeyValue(ctx context.Context, a Actor, project, kind, value, name string) (Key, error) {
	if kind == "" {
		kind = KeyAnalytics
	}
	value = strings.ToLower(strings.TrimSpace(value))
	var key string
	switch kind {
	case KeyAnalytics:
		key = newIngestKey()
	case KeySentry:
		key = newDSNKey()
	case KeyUmami:
		if !isUUID(value) {
			return Key{}, invalid("kind umami needs the website id (a UUID) as the key")
		}
		key = value
	default:
		return Key{}, invalid("key kind must be analytics, sentry or umami")
	}
	if value != "" && kind != KeyUmami {
		return Key{}, invalid("a key value can only be given for kind umami")
	}
	p, err := s.GetProject(ctx, project)
	if err != nil {
		return Key{}, err
	}
	var k Key
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO ingest_keys (key, project_id, kind, name) VALUES ($1, $2, $3, $4) RETURNING id`,
			key, p.ID, kind, strings.TrimSpace(name)).Scan(&id); err != nil {
			return err
		}
		if kind == KeyUmami {
			if _, err := tx.Exec(ctx, AddSourceSQL, p.ID, string(api.SourceWeb)); err != nil {
				return err
			}
		}
		if err := audit(ctx, tx, a, "key.create", p.ID, "ingest_key", strconv.FormatInt(id, 10),
			map[string]any{"kind": kind, "name": name}); err != nil {
			return err
		}
		k, err = scanKey(tx.QueryRow(ctx, `SELECT `+keyCols+` WHERE k.id = $1`, id))
		return err
	})
	if err != nil {
		return Key{}, dbErr(err)
	}
	s.Invalidate()
	return k, nil
}

// ListKeys lists keys, optionally of one project ("" = all) and one kind
// ("" = both).
func (s *Service) ListKeys(ctx context.Context, project, kind string) ([]Key, error) {
	var pid int64
	if project != "" {
		p, err := s.ResolveProject(ctx, project)
		if err != nil {
			return nil, err
		}
		pid = p.ID
	}
	rows, err := s.pool.Query(ctx, `SELECT `+keyCols+`
		WHERE ($1 = 0 OR k.project_id = $1) AND ($2 = '' OR k.kind = $2) ORDER BY k.id`, pid, kind)
	if err != nil {
		return nil, dbErr(err)
	}
	defer rows.Close()
	out := []Key{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, dbErr(rows.Err())
}

// GetKey returns one key by id.
func (s *Service) GetKey(ctx context.Context, id int64) (Key, error) {
	k, err := scanKey(s.pool.QueryRow(ctx, `SELECT `+keyCols+` WHERE k.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Key{}, notFound("key %d not found", id)
	}
	return k, dbErr(err)
}

// UpdateKey renames and / or disables / enables a key. The key cache is
// reloaded before it returns, so a disabled key is refused at once.
func (s *Service) UpdateKey(ctx context.Context, a Actor, id int64, patch api.KeyPatch) (Key, error) {
	var k Key
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ingest_keys SET
				name = coalesce($2, name),
				disabled_at = CASE WHEN $3::boolean IS NULL THEN disabled_at
					WHEN $3 THEN coalesce(disabled_at, now()) ELSE NULL END
			WHERE id = $1`, id, patch.Name, patch.Disabled)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return notFound("key %d not found", id)
		}
		if k, err = scanKey(tx.QueryRow(ctx, `SELECT `+keyCols+` WHERE k.id = $1`, id)); err != nil {
			return err
		}
		details := map[string]any{}
		if patch.Name != nil {
			details["name"] = *patch.Name
		}
		if patch.Disabled != nil {
			details["disabled"] = *patch.Disabled
		}
		return audit(ctx, tx, a, "key.update", k.ProjectID, "ingest_key", strconv.FormatInt(id, 10), details)
	})
	if err != nil {
		return Key{}, dbErr(err)
	}
	s.Invalidate()
	return k, nil
}

// SetKeyDisabled disables or re-enables a key.
func (s *Service) SetKeyDisabled(ctx context.Context, a Actor, id int64, disabled bool) (Key, error) {
	return s.UpdateKey(ctx, a, id, api.KeyPatch{Disabled: &disabled})
}

// --- tokens and devices ---

// TokenInfo is a token row in wire form plus its project ids (for scope
// checks; the wire form carries slugs).
type TokenInfo struct {
	api.Token
	ProjectIDs []int64 `json:"-"`
}

// DeviceInfo is a device (a kind=device token) in wire form plus its project ids.
type DeviceInfo struct {
	api.Device
	ProjectIDs []int64 `json:"-"`
}

func (t TokenInfo) device() DeviceInfo {
	return DeviceInfo{Device: api.Device{ID: t.ID, Name: t.Name, Role: t.Role, Projects: t.Projects,
		CreatedMs: t.CreatedMs, LastUsedMs: t.LastUsedMs, RevokedMs: t.RevokedMs}, ProjectIDs: t.ProjectIDs}
}

const tokenCols = `t.id, t.kind, t.name, coalesce(t.prefix_hint, ''), coalesce(t.role, ''), t.project_ids,
	array(SELECT slug FROM projects WHERE id = ANY(t.project_ids) ORDER BY slug),
	t.created_at, t.last_used_at, t.expires_at, t.revoked_at FROM tokens t`

func scanToken(row pgx.Row) (TokenInfo, error) {
	var (
		t                          TokenInfo
		role                       string
		created                    time.Time
		lastUsed, expires, revoked *time.Time
	)
	if err := row.Scan(&t.ID, &t.Kind, &t.Name, &t.Prefix, &role, &t.ProjectIDs, &t.Projects,
		&created, &lastUsed, &expires, &revoked); err != nil {
		return TokenInfo{}, err
	}
	if len(t.Projects) == 0 {
		t.Projects = nil
	}
	t.Role = api.Role(role)
	t.CreatedMs = created.UnixMilli()
	t.LastUsedMs, t.ExpiresMs, t.RevokedMs = ms(lastUsed), ms(expires), ms(revoked)
	return t, nil
}

func (s *Service) listTokens(ctx context.Context, kinds []string, includeRevoked bool) ([]TokenInfo, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+tokenCols+`
		WHERE t.kind = ANY($1) AND ($2 OR t.revoked_at IS NULL) ORDER BY t.id`, kinds, includeRevoked)
	if err != nil {
		return nil, dbErr(err)
	}
	defer rows.Close()
	out := []TokenInfo{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, dbErr(rows.Err())
}

func (s *Service) getToken(ctx context.Context, q querier, id int64, kinds []string) (TokenInfo, error) {
	t, err := scanToken(q.QueryRow(ctx, `SELECT `+tokenCols+` WHERE t.id = $1 AND t.kind = ANY($2)`, id, kinds))
	if errors.Is(err, pgx.ErrNoRows) {
		return TokenInfo{}, notFound("token %d not found", id)
	}
	return t, dbErr(err)
}

var (
	apiTokenKinds = []string{string(api.TokenUpload), string(api.TokenCLI)}
	deviceKinds   = []string{string(api.TokenDevice)}
)

// ListTokens lists upload and CLI tokens (devices: ListDevices).
func (s *Service) ListTokens(ctx context.Context, includeRevoked bool) ([]TokenInfo, error) {
	return s.listTokens(ctx, apiTokenKinds, includeRevoked)
}

// GetToken returns one upload or CLI token.
func (s *Service) GetToken(ctx context.Context, id int64) (TokenInfo, error) {
	return s.getToken(ctx, s.pool, id, apiTokenKinds)
}

// ListDevices lists the devices (kind=device tokens).
func (s *Service) ListDevices(ctx context.Context, includeRevoked bool) ([]DeviceInfo, error) {
	ts, err := s.listTokens(ctx, deviceKinds, includeRevoked)
	if err != nil {
		return nil, err
	}
	out := make([]DeviceInfo, len(ts))
	for i, t := range ts {
		out[i] = t.device()
	}
	return out, nil
}

// GetDevice returns one device.
func (s *Service) GetDevice(ctx context.Context, id int64) (DeviceInfo, error) {
	t, err := s.getToken(ctx, s.pool, id, deviceKinds)
	if err != nil {
		return DeviceInfo{}, err
	}
	return t.device(), nil
}

// CreateToken issues an upload or CLI token. The secret is in the result
// and nowhere else: Postgres keeps only its SHA-256.
func (s *Service) CreateToken(ctx context.Context, a Actor, req api.TokenCreate) (api.TokenCreated, error) {
	var prefix string
	switch req.Kind {
	case api.TokenCLI:
		if !req.Role.Valid() {
			return api.TokenCreated{}, invalid("cli tokens need role admin, member or viewer")
		}
		prefix = PrefixCLI
	case api.TokenUpload:
		if req.Role != "" {
			return api.TokenCreated{}, invalid("upload tokens have no role")
		}
		if len(req.Projects) != 1 {
			return api.TokenCreated{}, invalid("upload tokens need exactly one project")
		}
		prefix = PrefixUpload
	default:
		return api.TokenCreated{}, invalid("token kind must be cli or upload")
	}
	var expires *time.Time
	if req.ExpiresMs != 0 {
		t := time.UnixMilli(req.ExpiresMs)
		if !t.After(s.now()) {
			return api.TokenCreated{}, invalid("expires_ms is in the past")
		}
		expires = &t
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = string(req.Kind)
	}
	pids, err := s.ProjectIDs(ctx, req.Projects)
	if err != nil {
		return api.TokenCreated{}, err
	}
	var role *string
	if req.Role != "" {
		r := string(req.Role)
		role = &r
	}
	raw := newSecret(prefix)
	var t TokenInfo
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO tokens (token_hash, kind, role, project_ids, name, prefix_hint, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			HashToken(raw), string(req.Kind), role, pids, name, prefixHint(raw), expires).Scan(&id); err != nil {
			return err
		}
		var pid int64
		if len(pids) == 1 {
			pid = pids[0]
		}
		if err := audit(ctx, tx, a, "token.create", pid, "token", strconv.FormatInt(id, 10),
			map[string]any{"kind": req.Kind, "name": name, "role": req.Role, "projects": req.Projects}); err != nil {
			return err
		}
		t, err = s.getToken(ctx, tx, id, apiTokenKinds)
		return err
	})
	if err != nil {
		return api.TokenCreated{}, dbErr(err)
	}
	return api.TokenCreated{Token: t.Token, Secret: raw}, nil
}

// RevokeToken revokes an upload or CLI token. Revoking twice is a no-op.
func (s *Service) RevokeToken(ctx context.Context, a Actor, id int64) (TokenInfo, error) {
	return s.revoke(ctx, a, id, apiTokenKinds, "token.revoke")
}

// RevokeDevice revokes a device; its next request gets 401.
func (s *Service) RevokeDevice(ctx context.Context, a Actor, id int64) (DeviceInfo, error) {
	t, err := s.revoke(ctx, a, id, deviceKinds, "device.revoke")
	if err != nil {
		return DeviceInfo{}, err
	}
	return t.device(), nil
}

func (s *Service) revoke(ctx context.Context, a Actor, id int64, kinds []string, action string) (TokenInfo, error) {
	var t TokenInfo
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var already bool
		err := tx.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM tokens WHERE id = $1 AND kind = ANY($2) FOR UPDATE`,
			id, kinds).Scan(&already)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("token %d not found", id)
		}
		if err != nil {
			return err
		}
		if !already {
			if _, err := tx.Exec(ctx, `UPDATE tokens SET revoked_at = now() WHERE id = $1`, id); err != nil {
				return err
			}
			if err := audit(ctx, tx, a, action, 0, "token", strconv.FormatInt(id, 10), nil); err != nil {
				return err
			}
		}
		t, err = s.getToken(ctx, tx, id, kinds)
		return err
	})
	if err != nil {
		return TokenInfo{}, dbErr(err)
	}
	s.InvalidateTokens()
	return t, nil
}

// RenameDevice changes a device's name.
func (s *Service) RenameDevice(ctx context.Context, a Actor, id int64, name string) (DeviceInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 {
		return DeviceInfo{}, invalid("device name must be 1–200 bytes")
	}
	var t TokenInfo
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE tokens SET name = $2 WHERE id = $1 AND kind = 'device'`, id, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return notFound("device %d not found", id)
		}
		if err := audit(ctx, tx, a, "device.rename", 0, "token", strconv.FormatInt(id, 10),
			map[string]any{"name": name}); err != nil {
			return err
		}
		t, err = s.getToken(ctx, tx, id, deviceKinds)
		return err
	})
	if err != nil {
		return DeviceInfo{}, dbErr(err)
	}
	s.InvalidateTokens()
	return t.device(), nil
}

// SetKeyVariant marks what a key ingests as one App variant of its project
// (D34); "" clears it. The variant must be one of the project's variants.
func (s *Service) SetKeyVariant(ctx context.Context, a Actor, id int64, variant string) (Key, error) {
	if variant != "" && !api.ValidVariantKey(variant) {
		return Key{}, invalid("bad variant %q", variant)
	}
	var k Key
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT $2 = '' OR EXISTS (SELECT 1 FROM ingest_keys k JOIN projects p ON p.id = k.project_id,
			jsonb_array_elements(coalesce(p.settings->'variants', '[]'::jsonb)) v WHERE k.id = $1 AND v->>'key' = $2)`,
			id, variant).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return invalid("the key's project has no variant %q (migrate-sources --map from=to:variant adds one)", variant)
		}
		tag, err := tx.Exec(ctx, `UPDATE ingest_keys SET variant = $2 WHERE id = $1`, id, variant)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return notFound("key %d", id)
		}
		if err := audit(ctx, tx, a, "key.variant", 0, "ingest_key", strconv.FormatInt(id, 10),
			map[string]any{"variant": variant}); err != nil {
			return err
		}
		k, err = scanKey(tx.QueryRow(ctx, `SELECT `+keyCols+` WHERE k.id = $1`, id))
		return err
	})
	if err != nil {
		return Key{}, dbErr(err)
	}
	s.Invalidate()
	return k, nil
}
