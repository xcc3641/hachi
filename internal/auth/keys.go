// Package auth resolves keys and tokens to projects and principals.
//
// This file is the small surface the ingest handlers depend on (D14). The
// Postgres-backed Service lives next to it; Static is the in-memory
// implementation used by tests and by `hachi serve` in dev before a real
// project exists.
package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
)

// ProjectRef is what an ingest handler needs to know about the project a key
// belongs to.
type ProjectRef struct {
	ID            int64
	Slug          string
	SentryProject string
	Geo           bool   // read CF-IPCountry only when the project turned geo on
	Variant       string // the ingest key's App variant (D34); "" for none
}

var (
	// ErrInvalidKey: the key does not exist (→ 401 invalid_key).
	ErrInvalidKey = errors.New("auth: invalid key")
	// ErrDisabled: the key or its project is disabled (→ 403 project_disabled).
	ErrDisabled = errors.New("auth: key or project disabled")
)

// KeyResolver maps public ingest credentials to a project. Implementations
// answer from memory: ingest must keep working while Postgres is down.
type KeyResolver interface {
	// IngestKey resolves an analytics ingest key (hk_pub_…).
	IngestKey(ctx context.Context, key string) (ProjectRef, error)
	// SentryKey resolves a DSN: the project path segment plus its public key.
	SentryKey(ctx context.Context, sentryProject, publicKey string) (ProjectRef, error)
}

// Static is a fixed in-memory KeyResolver.
type Static struct {
	mu     sync.RWMutex
	ingest map[string]ProjectRef
	sentry map[string]ProjectRef // sentryProject + "\x00" + publicKey
}

func NewStatic() *Static {
	return &Static{ingest: map[string]ProjectRef{}, sentry: map[string]ProjectRef{}}
}

func (s *Static) AddIngestKey(key string, p ProjectRef) {
	s.mu.Lock()
	s.ingest[key] = p
	s.mu.Unlock()
}

func (s *Static) AddSentryKey(publicKey string, p ProjectRef) {
	s.mu.Lock()
	s.sentry[p.SentryProject+"\x00"+publicKey] = p
	s.mu.Unlock()
}

func (s *Static) IngestKey(_ context.Context, key string) (ProjectRef, error) {
	s.mu.RLock()
	p, ok := s.ingest[key]
	s.mu.RUnlock()
	if !ok {
		return ProjectRef{}, ErrInvalidKey
	}
	return p, nil
}

func (s *Static) SentryKey(_ context.Context, sentryProject, publicKey string) (ProjectRef, error) {
	s.mu.RLock()
	p, ok := s.sentry[sentryProject+"\x00"+publicKey]
	s.mu.RUnlock()
	if !ok {
		return ProjectRef{}, ErrInvalidKey
	}
	return p, nil
}

// StaticFromSpec parses HACHI_DEV_KEYS, a comma-separated list of
//
//	hk_pub_<hex>=<project id>                      analytics ingest key
//	sentry:<sentry_project>:<public key>=<project id>   DSN
//
// Dev and tests only; production keys live in Postgres.
func StaticFromSpec(spec string) (*Static, error) {
	s := NewStatic()
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		k, v, ok := strings.Cut(item, "=")
		id, err := strconv.ParseInt(v, 10, 64)
		if !ok || err != nil {
			return nil, errors.New("auth: bad HACHI_DEV_KEYS item: " + item)
		}
		if rest, isSentry := strings.CutPrefix(k, "sentry:"); isSentry {
			proj, pub, ok := strings.Cut(rest, ":")
			if !ok {
				return nil, errors.New("auth: bad HACHI_DEV_KEYS item: " + item)
			}
			s.AddSentryKey(pub, ProjectRef{ID: id, Slug: "dev", SentryProject: proj})
			continue
		}
		s.AddIngestKey(k, ProjectRef{ID: id, Slug: "dev"})
	}
	return s, nil
}
