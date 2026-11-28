package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Leases: one job_state row per job; locked_by / locked_until is the lock
//. It keeps two `hachi serve` processes, or serve and a
// `hachi admin` command, from running the same job at once. A holder renews
// it every TTL/3; a crashed holder's lease expires after TTL.

// ErrLeaseHeld: another owner holds an unexpired lease. errors.As gives *HeldError.
var ErrLeaseHeld = errors.New("jobs: lease held")

// ErrLeaseLost: a renew found the lease taken over (expired and re-acquired,
// or stolen with force).
var ErrLeaseLost = errors.New("jobs: lease lost")

// HeldError says who holds the lease.
type HeldError struct {
	Name  string
	Owner string
	Until time.Time
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("jobs: %s is locked by %s until %s", e.Name, e.Owner, e.Until.UTC().Format(time.RFC3339))
}

func (e *HeldError) Is(target error) bool { return target == ErrLeaseHeld }

// Lease is a held job_state lock.
type Lease struct {
	pg    *pgxpool.Pool
	Name  string
	Owner string
	TTL   time.Duration
	// Cursor is the job's cursor JSON at the time the lease was taken.
	Cursor json.RawMessage
}

// AcquireLease takes the lease on job name for owner. It succeeds when the
// lease is free, expired or already owner's; force takes it regardless (an
// explicit `--force` only). Otherwise it returns a *HeldError.
func AcquireLease(ctx context.Context, pg *pgxpool.Pool, name, owner string, ttl time.Duration, force bool) (*Lease, error) {
	if ttl < time.Second {
		return nil, fmt.Errorf("jobs: lease ttl %v too short", ttl)
	}
	if _, err := pg.Exec(ctx, `INSERT INTO job_state (name) VALUES ($1) ON CONFLICT (name) DO NOTHING`, name); err != nil {
		return nil, fmt.Errorf("jobs: lease %s: %w", name, err)
	}
	var cur []byte
	err := pg.QueryRow(ctx, `
UPDATE job_state SET locked_by = $2, locked_until = now() + make_interval(secs => $3)
WHERE name = $1 AND ($4 OR locked_until IS NULL OR locked_until < now() OR locked_by = $2)
RETURNING cursor`, name, owner, ttl.Seconds(), force).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) {
		h := &HeldError{Name: name}
		var by *string
		var until *time.Time
		if err := pg.QueryRow(ctx, `SELECT locked_by, locked_until FROM job_state WHERE name = $1`, name).Scan(&by, &until); err == nil {
			if by != nil {
				h.Owner = *by
			}
			if until != nil {
				h.Until = *until
			}
		}
		return nil, h
	}
	if err != nil {
		return nil, fmt.Errorf("jobs: lease %s: %w", name, err)
	}
	return &Lease{pg: pg, Name: name, Owner: owner, TTL: ttl, Cursor: cur}, nil
}

// Renew pushes locked_until to now + TTL. ErrLeaseLost when someone else owns it now.
func (l *Lease) Renew(ctx context.Context) error {
	tag, err := l.pg.Exec(ctx, `
UPDATE job_state SET locked_until = now() + make_interval(secs => $3)
WHERE name = $1 AND locked_by = $2`, l.Name, l.Owner, l.TTL.Seconds())
	if err != nil {
		return fmt.Errorf("jobs: renew %s: %w", l.Name, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// Release clears the lock if owner still holds it.
func (l *Lease) Release(ctx context.Context) error {
	_, err := l.pg.Exec(ctx, `
UPDATE job_state SET locked_by = NULL, locked_until = NULL
WHERE name = $1 AND locked_by = $2`, l.Name, l.Owner)
	if err != nil {
		return fmt.Errorf("jobs: release %s: %w", l.Name, err)
	}
	return nil
}

// Keep renews the lease every TTL/3 until stop is called. If a renew finds
// the lease lost, lost is called once (the runner cancels the job). Transient
// renew errors are retried on the next tick; the lease only lapses after TTL.
func (l *Lease) Keep(lost func()) (stop func()) {
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		t := time.NewTicker(l.TTL / 3)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				ctx, cancel := context.WithTimeout(context.Background(), l.TTL/3)
				err := l.Renew(ctx)
				cancel()
				if errors.Is(err, ErrLeaseLost) {
					lost()
					return
				}
			}
		}
	}()
	return func() { close(done); <-exited }
}
