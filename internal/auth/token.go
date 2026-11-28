package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/pkg/api"
)

// Principal is the identity behind a bearer token.
type Principal struct {
	TokenID    int64
	Kind       api.TokenKind // device | cli | upload
	Role       api.Role      // "" for upload tokens
	ProjectIDs []int64       // nil = all projects
	Name       string
}

// Can reports whether the principal may call an endpoint needing min.
// Upload tokens have no role and can nothing on /v1.
func (p Principal) Can(min api.Role) bool {
	return p.Kind != api.TokenUpload && p.Role.Allows(min)
}

// CanProject reports whether the project is inside the principal's scope.
func (p Principal) CanProject(id int64) bool {
	return p.ProjectIDs == nil || slices.Contains(p.ProjectIDs, id)
}

// AllProjects reports whether the principal is not limited to some projects.
func (p Principal) AllProjects() bool { return p.ProjectIDs == nil }

// Actor is the audit identity of the principal.
func (p Principal) Actor() Actor {
	return Actor{TokenID: p.TokenID, Name: string(p.Kind) + ":" + p.Name}
}

type tokEntry struct {
	found   bool
	hash    string
	p       Principal
	revoked bool
	expires *time.Time
	fetched time.Time
}

// Authenticate resolves a bearer secret. Known kinds by prefix: hk_dev_,
// hk_cli_, hk_up_, tindra_. Lookups are by SHA-256 and cached for at most
// TokenTTL, so a revocation made by another process takes effect within that
// time; revocations through this Service take effect at once.
//
// Errors: ErrUnauthorized (malformed, unknown, revoked, expired),
// ErrUnavailable (Postgres down and nothing cached).
func (s *Service) Authenticate(ctx context.Context, raw string) (Principal, error) {
	kind, ok := TokenKindOf(raw)
	if !ok {
		return Principal{}, ErrUnauthorized
	}
	h := HashToken(raw)
	now := s.now()

	s.tokMu.Lock()
	e, hit := s.toks[h]
	s.tokMu.Unlock()
	if !hit || now.Sub(e.fetched) >= s.opt.TokenTTL {
		fresh, err := s.lookupToken(ctx, h)
		switch {
		case err == nil:
			fresh.fetched = now
			e = fresh
			s.tokMu.Lock()
			if len(s.toks) >= maxTokenCache {
				s.toks = map[string]tokEntry{}
			}
			s.toks[h] = e
			s.tokMu.Unlock()
		case !hit:
			s.noteDBErr()
			return Principal{}, ErrUnavailable
		default:
			// Postgres down: keep using what we had.
			s.noteDBErr()
		}
	}
	if !e.found || subtle.ConstantTimeCompare([]byte(e.hash), []byte(h)) != 1 || e.p.Kind != kind {
		return Principal{}, ErrUnauthorized
	}
	if e.revoked || (e.expires != nil && !now.Before(*e.expires)) {
		return Principal{}, ErrUnauthorized
	}
	s.touchToken(e.p.TokenID)
	return e.p, nil
}

func (s *Service) lookupToken(ctx context.Context, hash string) (tokEntry, error) {
	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	s.dbCalls.Add(1)
	e := tokEntry{found: true}
	var role string
	err := s.pool.QueryRow(lctx, `SELECT id, token_hash, kind, coalesce(role, ''), project_ids, name,
			expires_at, revoked_at IS NOT NULL
		FROM tokens WHERE token_hash = $1`, hash).
		Scan(&e.p.TokenID, &e.hash, &e.p.Kind, &role, &e.p.ProjectIDs, &e.p.Name, &e.expires, &e.revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return tokEntry{}, nil
	}
	if err != nil {
		return tokEntry{}, err
	}
	e.p.Role = api.Role(role)
	return e, nil
}

// InvalidateTokens drops the token cache; the next request of every token
// reads Postgres again.
func (s *Service) InvalidateTokens() {
	s.tokMu.Lock()
	s.toks = map[string]tokEntry{}
	s.tokMu.Unlock()
}
