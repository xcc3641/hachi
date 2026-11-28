package web

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Monthly salts for the visitor hash (D30). One random 32-byte
// salt per UTC calendar month, kept in Postgres (web_salts) so a restart
// keeps visitor ids stable within the month. The ingest path never touches
// Postgres: Current answers from memory.
//
// Month change: the first request of a new month asks for a salt that is
// not loaded yet. Current then draws a temporary salt in memory and uses it
// at once; Run stores it (INSERT … ON CONFLICT DO NOTHING, then reads the
// row back) within a minute, or when Postgres is back. If another process
// stored a different salt first, the stored one wins from then on (visitors
// seen in between get a second id for that month).

// SaltDB is the Postgres side: *pgxpool.Pool.
type SaltDB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Salts holds the current month's salt.
type Salts struct {
	db  SaltDB
	log *slog.Logger
	now func() time.Time

	mu      sync.Mutex
	month   time.Time // UTC first of month of salt
	salt    []byte
	pending bool // salt drawn in memory, not stored yet
}

// NewSalts builds the store; call Load before serving and Run in the
// background. db nil = memory only (tests).
func NewSalts(db SaltDB, log *slog.Logger, now func() time.Time) *Salts {
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Salts{db: db, log: log, now: now}
}

func monthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

const saltTimeout = 5 * time.Second

// Load makes the current month's salt available. A Postgres error leaves a
// temporary in-memory salt that Run stores later; it is returned for
// logging only, serving goes on.
func (s *Salts) Load(ctx context.Context) error {
	s.Current(s.now())
	return s.sync(ctx)
}

// Current returns the salt for the month of t (normally now). Never blocks
// on Postgres.
func (s *Salts) Current(t time.Time) []byte {
	m := monthOf(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.salt == nil || !s.month.Equal(m) {
		s.month, s.salt, s.pending = m, randomSalt(), true
	}
	return s.salt
}

func randomSalt() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (Go ≥ 1.24)
	return b
}

// sync stores a pending salt (or adopts the one already stored for that
// month) and deletes salts older than the previous month.
func (s *Salts) sync(ctx context.Context) error {
	if s.db == nil {
		return nil
	}
	s.mu.Lock()
	m, salt, pending := s.month, s.salt, s.pending
	s.mu.Unlock()
	if !pending {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, saltTimeout)
	defer cancel()
	if _, err := s.db.Exec(ctx, `INSERT INTO web_salts (month, salt) VALUES ($1, $2) ON CONFLICT (month) DO NOTHING`, m, salt); err != nil {
		return err
	}
	var stored []byte
	if err := s.db.QueryRow(ctx, `SELECT salt FROM web_salts WHERE month = $1`, m).Scan(&stored); err != nil {
		return err
	}
	if len(stored) != 32 {
		return errors.New("web: stored salt has the wrong length")
	}
	s.mu.Lock()
	if s.month.Equal(m) {
		s.salt, s.pending = stored, false
	}
	s.mu.Unlock()
	if _, err := s.db.Exec(ctx, `DELETE FROM web_salts WHERE month < $1`, m.AddDate(0, -1, 0)); err != nil {
		return err
	}
	return nil
}

// Run checks every minute for a month change and stores pending salts,
// until ctx ends.
func (s *Salts) Run(ctx context.Context) error {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		s.Current(s.now())
		err := s.sync(ctx)
		switch {
		case err != nil && !failing:
			s.log.Warn("web salt: cannot store the month's salt; using it from memory", "err", err)
		case err == nil && failing:
			s.log.Info("web salt: stored")
		}
		failing = err != nil
	}
}
