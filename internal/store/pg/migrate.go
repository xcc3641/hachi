package pg

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var embedded embed.FS

// migrationLockKey is the session advisory lock held for a whole Migrate run.
// Advisory locks are per database, so parallel test databases don't contend.
const migrationLockKey int64 = 0x6861636869706731 // "hachipg1"

// startWait bounds how long MigrateOnStart waits for Postgres to answer.
const startWait = 60 * time.Second

var fileRe = regexp.MustCompile(`^([0-9]{4})_([a-z0-9_]+)\.sql$`)

// Migration is one forward-only SQL file, applied in its own transaction.
type Migration struct {
	Version  int
	Name     string // file name without the .sql suffix, e.g. "0001_projects_auth"
	SQL      string
	Checksum string // sha256 hex of the file bytes
	Accepted []string // older checksums of the same migration that stay valid (legacy.go)
}

// State of one migration as seen from this binary.
const (
	StateApplied  = "applied"  // recorded and the file is unchanged
	StatePending  = "pending"  // in this binary, not yet applied
	StateModified = "modified" // applied, but the file in this binary differs: Migrate refuses to run
	StateUnknown  = "unknown"  // applied by a newer binary; ignored (rollback to an older tag keeps working)
)

// MigrationStatus is one row of `hachi migrate --status`.
type MigrationStatus struct {
	Version   int        `json:"version"`
	Name      string     `json:"name"`
	State     string     `json:"state"`
	AppliedAt *time.Time `json:"applied_at,omitempty"`
}

// Migrations returns the migrations embedded in this binary, by version.
func Migrations() ([]Migration, error) {
	sub, err := fs.Sub(embedded, "migrations")
	if err != nil {
		return nil, err
	}
	return loadMigrations(sub)
}

// Migrate applies every pending embedded migration in version order. Each file
// runs in its own transaction together with its schema_migrations row; a
// session advisory lock serialises concurrent callers, so the second one waits
// and then finds nothing to do. It refuses to run (and applies nothing) when an
// already applied file has changed.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	ms, err := Migrations()
	if err != nil {
		return err
	}
	return migrate(ctx, pool, ms)
}

// Status reports every embedded migration plus any applied version this
// binary doesn't know. It takes no lock and creates nothing.
func Status(ctx context.Context, pool *pgxpool.Pool) ([]MigrationStatus, error) {
	ms, err := Migrations()
	if err != nil {
		return nil, err
	}
	return status(ctx, pool, ms)
}

// MigrateOnStart is what `hachi serve` runs before any module touches the
// database: wait up to a minute for Postgres to answer, apply migrations, and
// make sure crash_events has partitions for this month and the next two.
func MigrateOnStart(ctx context.Context, pool *pgxpool.Pool) error {
	if err := waitReady(ctx, pool, startWait); err != nil {
		return err
	}
	if err := Migrate(ctx, pool); err != nil {
		return err
	}
	now := time.Now().UTC()
	created, err := EnsureCrashEventPartitions(ctx, pool, now, now.AddDate(0, 2, 0))
	if err != nil {
		return err
	}
	if len(created) > 0 {
		slog.Info("pg: crash_events partitions created", "partitions", created)
	}
	return nil
}

func waitReady(ctx context.Context, pool *pgxpool.Pool, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := pool.Ping(pctx)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pg: not reachable after %s: %w", d, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func loadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("pg: read migrations: %w", err)
	}
	var ms []Migration
	seen := map[int]string{}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".sql") {
			continue
		}
		m := fileRe.FindStringSubmatch(n)
		if m == nil {
			return nil, fmt.Errorf("pg: migration %q: want NNNN_name.sql (lowercase, digits, _)", n)
		}
		v, _ := strconv.Atoi(m[1])
		if v == 0 {
			return nil, fmt.Errorf("pg: migration %q: version 0000 is reserved", n)
		}
		if prev, dup := seen[v]; dup {
			return nil, fmt.Errorf("pg: migrations %q and %q share version %04d", prev, n, v)
		}
		seen[v] = n
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, fmt.Errorf("pg: read migration %q: %w", n, err)
		}
		sum := sha256.Sum256(b)
		ms = append(ms, Migration{Version: v, Name: n[:len(n)-len(".sql")], SQL: string(b), Checksum: hex.EncodeToString(sum[:]), Accepted: acceptedChecksums[n[:len(n)-len(".sql")]]})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].Version < ms[j].Version })
	return ms, nil
}

type appliedRow struct {
	name     string
	checksum string
	at       time.Time
}

const createLedger = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER     PRIMARY KEY,
    name       TEXT        NOT NULL,
    checksum   TEXT        NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE schema_migrations IS 'hachi 迁移器的账本：已应用的版本 + 文件 SHA-256（internal/store/pg/migrate.go）';
COMMENT ON INDEX schema_migrations_pkey IS '迁移器按版本判断已应用 / 待应用'`

func readApplied(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) (map[int]appliedRow, error) {
	rows, err := q.Query(ctx, `SELECT version, name, checksum, applied_at FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("pg: read schema_migrations: %w", err)
	}
	defer rows.Close()
	out := map[int]appliedRow{}
	for rows.Next() {
		var v int
		var r appliedRow
		if err := rows.Scan(&v, &r.name, &r.checksum, &r.at); err != nil {
			return nil, fmt.Errorf("pg: scan schema_migrations: %w", err)
		}
		out[v] = r
	}
	return out, rows.Err()
}

func migrate(ctx context.Context, pool *pgxpool.Pool, ms []Migration) (err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("pg: acquire: %w", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockKey); err != nil {
		conn.Release()
		return fmt.Errorf("pg: migration lock: %w", err)
	}
	defer func() {
		if _, uerr := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, migrationLockKey); uerr != nil {
			// Never hand a connection that may still hold the lock back to the pool.
			_ = conn.Hijack().Close(context.WithoutCancel(ctx))
			return
		}
		conn.Release()
	}()

	if _, err := conn.Exec(ctx, createLedger); err != nil {
		return fmt.Errorf("pg: create schema_migrations: %w", err)
	}
	applied, err := readApplied(ctx, conn)
	if err != nil {
		return err
	}

	var pending []Migration
	var changed []string
	for _, m := range ms {
		a, ok := applied[m.Version]
		switch {
		case !ok:
			pending = append(pending, m)
		case !m.matches(a.checksum):
			changed = append(changed, fmt.Sprintf("%s (applied as %s)", m.Name, a.name))
		}
	}
	if len(changed) > 0 {
		return fmt.Errorf("pg: applied migrations changed on disk, refusing to migrate: %v — never edit an applied migration, add a new file", changed)
	}

	for _, m := range pending {
		start := time.Now()
		if err := applyOne(ctx, conn.Conn(), m); err != nil {
			return err
		}
		slog.Info("pg: migration applied", "migration", m.Name, "ms", time.Since(start).Milliseconds())
	}
	return nil
}

func applyOne(ctx context.Context, conn *pgx.Conn, m Migration) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("pg: %s: begin: %w", m.Name, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// No arguments → simple protocol, so one file may hold many statements.
	if _, err := tx.Exec(ctx, m.SQL); err != nil {
		return fmt.Errorf("pg: %s: %w", m.Name, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
		m.Version, m.Name, m.Checksum); err != nil {
		return fmt.Errorf("pg: %s: record: %w", m.Name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pg: %s: commit: %w", m.Name, err)
	}
	return nil
}

func status(ctx context.Context, pool *pgxpool.Pool, ms []Migration) ([]MigrationStatus, error) {
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("pg: status: %w", err)
	}
	applied := map[int]appliedRow{}
	if exists {
		var err error
		if applied, err = readApplied(ctx, pool); err != nil {
			return nil, err
		}
	}
	out := make([]MigrationStatus, 0, len(ms)+len(applied))
	known := map[int]bool{}
	for _, m := range ms {
		known[m.Version] = true
		s := MigrationStatus{Version: m.Version, Name: m.Name, State: StatePending}
		if a, ok := applied[m.Version]; ok {
			at := a.at.UTC()
			s.AppliedAt = &at
			s.State = StateApplied
			if !m.matches(a.checksum) {
				s.State = StateModified
			}
		}
		out = append(out, s)
	}
	for v, a := range applied {
		if !known[v] {
			at := a.at.UTC()
			out = append(out, MigrationStatus{Version: v, Name: a.name, State: StateUnknown, AppliedAt: &at})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}
