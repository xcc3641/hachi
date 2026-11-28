package auth

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/xcc3641/hachi/pkg/api"
)

// querier is satisfied by *pgxpool.Pool and pgx.Tx.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Actor is who did a management action, for audit_log.
type Actor struct {
	TokenID int64  // 0 = server / system (audit_log.actor_token_id NULL)
	Name    string // readable snapshot, e.g. "device:小明的 MacBook", "server:hachi admin"
}

// ServerActor is `hachi admin …` run on the server against Postgres.
var ServerActor = Actor{Name: "server:hachi admin"}

func (a Actor) tokenID() *int64 {
	if a.TokenID == 0 {
		return nil
	}
	return &a.TokenID
}

// audit writes one audit_log row inside tx. details must never carry a
// secret (token, key hash, pair code) or a client address.
func audit(ctx context.Context, tx pgx.Tx, a Actor, action string, projectID int64, objType, objID string, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	d, err := json.Marshal(details)
	if err != nil {
		return err
	}
	var pid *int64
	if projectID != 0 {
		pid = &projectID
	}
	name := a.Name
	if name == "" {
		name = "system"
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (actor_token_id, actor, action, project_id, object_type, object_id, details)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, a.tokenID(), name, action, pid, objType, objID, d)
	return err
}

// --- errors ---

func invalid(format string, args ...any) error {
	return api.Errorf(api.CodeInvalidRequest, format, args...)
}

func notFound(format string, args ...any) error {
	return api.Errorf(api.CodeNotFound, format, args...)
}

func conflict(format string, args ...any) error {
	return api.Errorf(api.CodeConflict, format, args...)
}

// dbErr turns "cannot reach Postgres" into 503 unavailable; other errors
// stay as they are (→ 500 internal).
func dbErr(err error) error {
	if err == nil {
		return nil
	}
	var ae *api.Error
	if errors.As(err, &ae) {
		return err
	}
	var ce *pgconn.ConnectError
	if errors.As(err, &ce) || errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err) {
		return &api.Error{Code: api.CodeUnavailable, Message: "postgres unavailable", Status: api.CodeUnavailable.Status()}
	}
	return err
}

func uniqueViolation(err error) (constraint string, ok bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return pe.ConstraintName, true
	}
	return "", false
}
