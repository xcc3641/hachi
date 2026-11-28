package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// keySet is one full snapshot of ingest_keys + projects.
type keySet struct {
	ingest   map[string]keyEntry // "a:" + hk_pub_…
	sentry   map[string]keyEntry // "s:" + sentry_project + "\x00" + public key
	projects map[int64]projEntry
	bySlug   map[string]int64
}

type keyEntry struct {
	id       int64
	ref      ProjectRef
	disabled bool // key or its project disabled
}

type projEntry struct {
	ref      ProjectRef
	disabled bool
}

func ingestCacheKey(key string) string { return "a:" + key }
func websiteCacheKey(id string) string { return "w:" + id }
func sentryCacheKey(project, key string) string {
	return "s:" + project + "\x00" + key
}

// Refresh reloads every key and project from Postgres. On error the old
// cache stays in use (D13: ingest keeps working while Postgres is down).
func (s *Service) Refresh(ctx context.Context) error {
	s.loadMu.Lock()
	defer s.loadMu.Unlock()
	s.dbCalls.Add(1)
	set, err := s.loadAll(ctx)
	if err != nil {
		s.noteDBErr()
		return err
	}
	s.mu.Lock()
	s.set = set
	s.extra = map[string]keyEntry{}
	s.neg = map[string]time.Time{}
	s.mu.Unlock()
	s.loaded.Store(true)
	return nil
}

// Invalidate reloads the key cache now and forgets negative entries; the
// management methods call it after changing a key or project. The token
// cache is cleared as well (revocations take effect immediately).
func (s *Service) Invalidate() {
	s.mu.Lock()
	s.neg = map[string]time.Time{}
	s.mu.Unlock()
	s.InvalidateTokens()
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	if err := s.Refresh(ctx); err != nil {
		s.log.Warn("auth: invalidate: reload failed, keeping old cache", "err", err)
	}
}

func (s *Service) loadAll(ctx context.Context) (*keySet, error) {
	set := &keySet{
		ingest: map[string]keyEntry{}, sentry: map[string]keyEntry{},
		projects: map[int64]projEntry{}, bySlug: map[string]int64{},
	}
	rows, err := s.pool.Query(ctx, `SELECT id, slug, sentry_project,
		coalesce((settings->>'geo_enabled')::boolean, true), disabled_at IS NOT NULL FROM projects`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p projEntry
		if err := rows.Scan(&p.ref.ID, &p.ref.Slug, &p.ref.SentryProject, &p.ref.Geo, &p.disabled); err != nil {
			rows.Close()
			return nil, err
		}
		set.projects[p.ref.ID] = p
		set.bySlug[p.ref.Slug] = p.ref.ID
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `SELECT id, project_id, kind, key, disabled_at IS NOT NULL, variant FROM ingest_keys`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id, pid   int64
			kind, key string
			disabled  bool
			variant   string
		)
		if err := rows.Scan(&id, &pid, &kind, &key, &disabled, &variant); err != nil {
			return nil, err
		}
		p, ok := set.projects[pid]
		if !ok {
			continue
		}
		e := keyEntry{id: id, ref: p.ref, disabled: disabled || p.disabled}
		e.ref.Variant = variant
		switch kind {
		case KeySentry:
			set.sentry[sentryCacheKey(p.ref.SentryProject, key)] = e
		case KeyUmami:
			set.ingest[websiteCacheKey(key)] = e
		default:
			set.ingest[ingestCacheKey(key)] = e
		}
	}
	return set, rows.Err()
}

// ensureLoaded loads lazily when nobody called Load (or it failed) so a
// request never sees an empty cache just because startup raced Postgres.
func (s *Service) ensureLoaded(ctx context.Context) {
	if s.loaded.Load() || s.dbBackingOff() {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	_ = s.Refresh(lctx)
}

// IngestKey resolves an analytics ingest key (hk_pub_…) from memory.
func (s *Service) IngestKey(ctx context.Context, key string) (ProjectRef, error) {
	ref, err := s.resolveKey(ctx, ingestCacheKey(key), key, KeyAnalytics, "")
	if errors.Is(err, ErrInvalidKey) && s.opt.DevFallback && s.opt.Static != nil {
		return s.opt.Static.IngestKey(ctx, key)
	}
	return ref, err
}

// WebsiteKey resolves an Umami website id (ingest_keys.kind = umami, a UUID)
// from memory, like IngestKey. Upper-case input is folded to lower case.
func (s *Service) WebsiteKey(ctx context.Context, websiteID string) (ProjectRef, error) {
	id := strings.ToLower(websiteID)
	return s.resolveKey(ctx, websiteCacheKey(id), id, KeyUmami, "")
}

// SentryKey resolves a DSN (project path segment + public key) from memory.
func (s *Service) SentryKey(ctx context.Context, sentryProject, publicKey string) (ProjectRef, error) {
	ref, err := s.resolveKey(ctx, sentryCacheKey(sentryProject, publicKey), publicKey, KeySentry, sentryProject)
	if errors.Is(err, ErrInvalidKey) && s.opt.DevFallback && s.opt.Static != nil {
		return s.opt.Static.SentryKey(ctx, sentryProject, publicKey)
	}
	return ref, err
}

func (s *Service) resolveKey(ctx context.Context, ck, key, kind, sentryProject string) (ProjectRef, error) {
	if !wellFormedKey(kind, key) {
		return ProjectRef{}, ErrInvalidKey // never cached: junk must not grow memory
	}
	s.ensureLoaded(ctx)
	now := s.now()

	s.mu.RLock()
	e, ok := s.lookupCached(kind, ck)
	until, isNeg := s.neg[ck]
	s.mu.RUnlock()
	if ok {
		return s.useKey(e)
	}
	if isNeg && now.Before(until) {
		return ProjectRef{}, ErrInvalidKey
	}
	if s.dbBackingOff() {
		return ProjectRef{}, ErrInvalidKey
	}

	// Not in the last full load: maybe created since by `hachi admin` in
	// another process. One indexed lookup, then remember the answer.
	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	s.dbCalls.Add(1)
	var gotKind, gotProject string
	var p projEntry
	var keyDisabled bool
	err := s.pool.QueryRow(lctx, `SELECT k.id, k.kind, k.disabled_at IS NOT NULL,
			p.id, p.slug, p.sentry_project, coalesce((p.settings->>'geo_enabled')::boolean, true), p.disabled_at IS NOT NULL, k.variant
		FROM ingest_keys k JOIN projects p ON p.id = k.project_id WHERE k.key = $1`, key).
		Scan(&e.id, &gotKind, &keyDisabled, &p.ref.ID, &p.ref.Slug, &gotProject, &p.ref.Geo, &p.disabled, &p.ref.Variant)
	p.ref.SentryProject = gotProject
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && (gotKind != kind || (kind == KeySentry && gotProject != sentryProject)):
		s.mu.Lock()
		if len(s.neg) >= maxNegative {
			s.neg = map[string]time.Time{}
		}
		s.neg[ck] = now.Add(s.opt.NegativeTTL)
		s.mu.Unlock()
		return ProjectRef{}, ErrInvalidKey
	case err != nil:
		s.noteDBErr()
		return ProjectRef{}, ErrInvalidKey
	}
	e.ref = p.ref
	e.disabled = keyDisabled || p.disabled
	s.mu.Lock()
	s.extra[ck] = e
	s.mu.Unlock()
	return s.useKey(e)
}

// lookupCached must be called with s.mu held.
func (s *Service) lookupCached(kind, ck string) (keyEntry, bool) {
	if s.set != nil {
		m := s.set.ingest
		if kind == KeySentry {
			m = s.set.sentry
		}
		if e, ok := m[ck]; ok {
			return e, true
		}
	}
	e, ok := s.extra[ck]
	return e, ok
}

func (s *Service) useKey(e keyEntry) (ProjectRef, error) {
	if e.disabled {
		return ProjectRef{}, ErrDisabled
	}
	s.touchKey(e.id)
	return e.ref, nil
}

func wellFormedKey(kind, key string) bool {
	switch kind {
	case KeySentry:
		return isHex(key, 32)
	case KeyUmami:
		return isUUID(key)
	}
	rest, ok := strings.CutPrefix(key, PrefixIngestKey)
	return ok && isHex(rest, 32)
}

// ResolveProject finds a project by slug or numeric id, from the cache when
// possible. Disabled projects resolve too. Unknown → *api.Error not_found.
func (s *Service) ResolveProject(ctx context.Context, ref string) (ProjectRef, error) {
	s.ensureLoaded(ctx)
	s.mu.RLock()
	if s.set != nil {
		id, ok := s.set.bySlug[ref]
		if !ok {
			if n, err := strconv.ParseInt(ref, 10, 64); err == nil {
				id, ok = n, true
			}
		}
		if p, hit := s.set.projects[id]; ok && hit {
			s.mu.RUnlock()
			return p.ref, nil
		}
	}
	s.mu.RUnlock()
	p, err := s.GetProject(ctx, ref)
	if err != nil {
		return ProjectRef{}, err
	}
	return ProjectRef{ID: p.ID, Slug: p.Slug, SentryProject: p.SentryProject, Geo: p.Settings.GeoEnabled}, nil
}
