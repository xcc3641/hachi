package ch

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
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

//go:embed migrations/*.sql
var embedded embed.FS

var (
	fileRe   = regexp.MustCompile(`^([0-9]{4})_([a-z0-9_]+)\.sql$`)
	dbNameRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
)

// Migration is one forward-only file of ClickHouse statements.
//
// File format: statements end at a line whose last non-blank character is
// ";". Statements made only of comments are skipped. ClickHouse has no
// transactions, so every statement must be idempotent (CREATE … IF NOT
// EXISTS, ALTER … ADD COLUMN IF NOT EXISTS, …): a file that failed half-way
// is simply re-run from the top, and its ledger row is written only after the
// last statement succeeded.
//
// Placeholders, replaced at apply time (the checksum covers the file as
// written, not the rendered text):
//
//	{{db}}        the connection's current database (identifier, unquoted)
//	{{user}}      the connection's user, escaped for a '…' literal
//	{{password}}  its password, escaped for a '…' literal
//
// They exist for dict_alias, whose CLICKHOUSE() source logs in again as a
// client and needs credentials plus a database-qualified query.
type Migration struct {
	Version    int
	Name       string // file name without .sql, e.g. "0001_events"
	Statements []string
	Checksum   string // sha256 hex of the file bytes
	Accepted []string // older checksums of the same migration that stay valid (legacy.go)
}

// State of one migration as seen from this binary (same words as pg).
const (
	StateApplied  = "applied"
	StatePending  = "pending"
	StateModified = "modified" // applied, but the file in this binary differs: Migrate refuses
	StateUnknown  = "unknown"  // applied by a newer binary; ignored
)

// MigrationStatus is one row of `hachi migrate --status`.
type MigrationStatus struct {
	Version   int        `json:"version"`
	Name      string     `json:"name"`
	State     string     `json:"state"`
	AppliedAt *time.Time `json:"applied_at,omitempty"`
}

// Credentials are what dict_alias logs in with (see Migration). Take them from
// the same DSN the connection was opened with: CredentialsFromDSN.
type Credentials struct {
	User     string
	Password string
}

// CredentialsFromDSN extracts the user and password of a native DSN.
func CredentialsFromDSN(dsn string) (Credentials, error) {
	o, err := Options(dsn)
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{User: o.Auth.Username, Password: o.Auth.Password}, nil
}

// Migrations returns the migrations embedded in this binary, by version.
func Migrations() ([]Migration, error) {
	sub, err := fs.Sub(embedded, "migrations")
	if err != nil {
		return nil, err
	}
	return loadMigrations(sub)
}

// Migrate applies every pending embedded migration, in version order, to the
// connection's current database. Re-running is a no-op. It refuses to run
// (and applies nothing) when an already applied file has changed.
//
// There is no lock: two concurrent callers may both run a pending file, which
// is harmless because statements are idempotent and the ledger is a
// ReplacingMergeTree keyed by version.
func Migrate(ctx context.Context, conn driver.Conn, cred Credentials) error {
	ms, err := Migrations()
	if err != nil {
		return err
	}
	return migrate(ctx, conn, cred, ms)
}

// Status reports every embedded migration plus any applied version this binary
// doesn't know. It creates nothing.
func Status(ctx context.Context, conn driver.Conn) ([]MigrationStatus, error) {
	ms, err := Migrations()
	if err != nil {
		return nil, err
	}
	return status(ctx, conn, ms)
}

// Ready is the "ClickHouse schema is in place" signal (D13):
// ClickHouse is not a startup dependency, so `hachi serve` runs Ready.Run in
// the background and the events consumer waits on Done before its first
// insert.
type Ready struct {
	once sync.Once
	done chan struct{}
}

// NewReady returns an unsignalled Ready.
func NewReady() *Ready { return &Ready{done: make(chan struct{})} }

// Done is closed once migrations have been applied.
func (r *Ready) Done() <-chan struct{} { return r.done }

// IsReady reports whether Done is closed.
func (r *Ready) IsReady() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// Wait blocks until ready or ctx ends.
func (r *Ready) Wait(ctx context.Context) error {
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Retry backoff of Ready.Run.
const (
	retryMin = time.Second
	retryMax = 30 * time.Second
)

// Run retries Migrate until it succeeds or ctx ends, then closes Done. It
// returns nil on success and ctx.Err() on cancellation. A changed applied
// migration is retried too (logged at error level): the fix is a new binary.
func (r *Ready) Run(ctx context.Context, conn driver.Conn, cred Credentials) error {
	wait := retryMin
	for attempt := 1; ; attempt++ {
		err := Migrate(ctx, conn, cred)
		if err == nil {
			// Re-create the credentialed dictionaries with the current
			// password (dict.go): a changed password heals on restart.
			err = EnsureDictionaries(ctx, conn, cred)
		}
		if err == nil {
			r.once.Do(func() { close(r.done) })
			slog.Info("ch: schema ready", "attempts", attempt)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("ch: migrate failed, retrying", "attempt", attempt, "in", wait.String(), "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(wait*2, retryMax)
	}
}

func loadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("ch: read migrations: %w", err)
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
			return nil, fmt.Errorf("ch: migration %q: want NNNN_name.sql (lowercase, digits, _)", n)
		}
		v, _ := strconv.Atoi(m[1])
		if v == 0 {
			return nil, fmt.Errorf("ch: migration %q: version 0000 is reserved", n)
		}
		if prev, dup := seen[v]; dup {
			return nil, fmt.Errorf("ch: migrations %q and %q share version %04d", prev, n, v)
		}
		seen[v] = n
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, fmt.Errorf("ch: read migration %q: %w", n, err)
		}
		stmts := splitStatements(string(b))
		if len(stmts) == 0 {
			return nil, fmt.Errorf("ch: migration %q has no statements", n)
		}
		sum := sha256.Sum256(b)
		ms = append(ms, Migration{Version: v, Name: n[:len(n)-len(".sql")], Statements: stmts, Checksum: hex.EncodeToString(sum[:]), Accepted: acceptedChecksums[n[:len(n)-len(".sql")]]})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].Version < ms[j].Version })
	return ms, nil
}

// splitStatements cuts a file at lines ending in ";" (see Migration). The
// trailing ";" is dropped; comment-only chunks are skipped.
func splitStatements(src string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		s := strings.TrimSpace(cur.String())
		cur.Reset()
		s = strings.TrimSpace(strings.TrimSuffix(s, ";"))
		if s != "" && !onlyComments(s) {
			out = append(out, s)
		}
	}
	for line := range strings.Lines(src) {
		cur.WriteString(line)
		if strings.HasSuffix(strings.TrimRight(line, " \t\r\n"), ";") && !strings.HasPrefix(strings.TrimSpace(line), "--") {
			flush()
		}
	}
	flush()
	return out
}

func onlyComments(s string) bool {
	for line := range strings.Lines(s) {
		t := strings.TrimSpace(line)
		if t != "" && !strings.HasPrefix(t, "--") {
			return false
		}
	}
	return true
}

func render(stmt, db string, cred Credentials) string {
	return strings.NewReplacer(
		"{{db}}", db,
		"{{user}}", quoteLiteral(cred.User),
		"{{password}}", quoteLiteral(cred.Password),
	).Replace(stmt)
}

// quoteLiteral escapes s for use inside a ClickHouse '…' string literal.
func quoteLiteral(s string) string {
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s)
}

const createLedger = `CREATE TABLE IF NOT EXISTS schema_migrations
(
    version    UInt32,
    name       String,
    checksum   String,
    applied_at DateTime64(3, 'UTC') DEFAULT now64(3)
)
ENGINE = ReplacingMergeTree(applied_at)
ORDER BY version
COMMENT 'hachi 迁移器的账本：已应用的版本 + 文件 SHA-256（internal/store/ch/migrate.go）'`

type appliedRow struct {
	name     string
	checksum string
	at       time.Time
}

func currentDB(ctx context.Context, conn driver.Conn) (string, error) {
	var db string
	if err := conn.QueryRow(ctx, `SELECT currentDatabase()`).Scan(&db); err != nil {
		return "", fmt.Errorf("ch: current database: %w", err)
	}
	if !dbNameRe.MatchString(db) {
		return "", fmt.Errorf("ch: database name %q: want [A-Za-z0-9_]+", db)
	}
	return db, nil
}

func readApplied(ctx context.Context, conn driver.Conn) (map[int]appliedRow, error) {
	// argMin: the first successful apply is the one that counts.
	rows, err := conn.Query(ctx, `SELECT version, argMin(name, applied_at), argMin(checksum, applied_at), min(applied_at)
FROM schema_migrations GROUP BY version`)
	if err != nil {
		return nil, fmt.Errorf("ch: read schema_migrations: %w", err)
	}
	defer rows.Close()
	out := map[int]appliedRow{}
	for rows.Next() {
		var v uint32
		var r appliedRow
		if err := rows.Scan(&v, &r.name, &r.checksum, &r.at); err != nil {
			return nil, fmt.Errorf("ch: scan schema_migrations: %w", err)
		}
		out[int(v)] = r
	}
	return out, rows.Err()
}

func migrate(ctx context.Context, conn driver.Conn, cred Credentials, ms []Migration) error {
	db, err := currentDB(ctx, conn)
	if err != nil {
		return err
	}
	if err := conn.Exec(ctx, createLedger); err != nil {
		return fmt.Errorf("ch: create schema_migrations: %w", err)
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
		return fmt.Errorf("ch: applied migrations changed on disk, refusing to migrate: %v — never edit an applied migration, add a new file", changed)
	}
	for _, m := range pending {
		start := time.Now()
		for i, s := range m.Statements {
			if err := conn.Exec(ctx, render(s, db, cred)); err != nil {
				return fmt.Errorf("ch: %s: statement %d: %w", m.Name, i+1, err)
			}
		}
		if err := conn.Exec(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES (?, ?, ?)`,
			uint32(m.Version), m.Name, m.Checksum); err != nil {
			return fmt.Errorf("ch: %s: record: %w", m.Name, err)
		}
		slog.Info("ch: migration applied", "migration", m.Name, "statements", len(m.Statements), "ms", time.Since(start).Milliseconds())
	}
	return nil
}

func status(ctx context.Context, conn driver.Conn, ms []Migration) ([]MigrationStatus, error) {
	var exists uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'schema_migrations'`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("ch: status: %w", err)
	}
	applied := map[int]appliedRow{}
	if exists > 0 {
		var err error
		if applied, err = readApplied(ctx, conn); err != nil {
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
