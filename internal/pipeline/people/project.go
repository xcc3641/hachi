package people

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/store/ch"
)

// Sink is where the projector writes. CHSink is the real one; tests use fakes.
type Sink interface {
	InsertProfiles(ctx context.Context, rows []ch.ProfileRow) error
	InsertAliases(ctx context.Context, rows []ch.AliasRow) error
	ReloadAliases(ctx context.Context) error
}

// CHSink writes to ClickHouse through internal/store/ch.
func CHSink(conn driver.Conn) Sink { return chSink{conn} }

type chSink struct{ conn driver.Conn }

func (s chSink) InsertProfiles(ctx context.Context, rows []ch.ProfileRow) error {
	return ch.InsertProfiles(ctx, s.conn, rows)
}
func (s chSink) InsertAliases(ctx context.Context, rows []ch.AliasRow) error {
	return ch.InsertAliases(ctx, s.conn, rows)
}
func (s chSink) ReloadAliases(ctx context.Context) error { return ch.ReloadAliases(ctx, s.conn) }

// ProjectorOptions configures the ClickHouse half. Zero values take the
// defaults.
type ProjectorOptions struct {
	PG    *pgxpool.Pool
	Sink  Sink
	Ready interface{ Wait(context.Context) error } // *ch.Ready; nil = don't wait
	Log   *slog.Logger

	JobName     string        // job_state row holding the cursor; default "people-projector"
	Interval    time.Duration // between rounds; default 5s
	Lookback    time.Duration // re-read window behind the cursor; default 30s, must exceed ApplierOptions.TxTimeout
	PageSize    int           // rows per keyset page / ClickHouse insert; default 1000
	ReloadEvery time.Duration // min gap between dict_alias reloads after new aliases; default 10s; <0 = never reload
}

const (
	defaultJobName     = "people-projector"
	defaultInterval    = 5 * time.Second
	defaultLookback    = 30 * time.Second
	defaultPageSize    = 1000
	defaultReloadEvery = 10 * time.Second
)

// Projector copies changed profiles / aliases rows from Postgres to
// ClickHouse. Cursor = largest updated_at projected, per table, in
// job_state. Each round re-reads [cursor − Lookback, ∞) so a transaction
// that committed after a later one was already projected is still picked up;
// rows already sent with the same updated_at are skipped from memory, and
// re-sending is harmless anyway (ReplacingMergeTree by updated_at).
type Projector struct {
	o ProjectorOptions

	loaded     bool
	cursor     projCursor
	sentProf   map[profileKey]time.Time
	sentAlias  map[aliasKey]time.Time
	lastReload time.Time
}

type projCursor struct {
	Profiles time.Time `json:"profiles_at"`
	Aliases  time.Time `json:"aliases_at"`
}

// RoundStats is what one round sent.
type RoundStats struct {
	Profiles, Aliases int
	Reloaded          bool
}

// NewProjector fills defaults.
func NewProjector(o ProjectorOptions) *Projector {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.JobName == "" {
		o.JobName = defaultJobName
	}
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	if o.Lookback <= 0 {
		o.Lookback = defaultLookback
	}
	if o.PageSize <= 0 {
		o.PageSize = defaultPageSize
	}
	if o.ReloadEvery == 0 {
		o.ReloadEvery = defaultReloadEvery
	}
	return &Projector{o: o, sentProf: map[profileKey]time.Time{}, sentAlias: map[aliasKey]time.Time{}}
}

// Run waits for ClickHouse migrations, then runs a round every Interval
// until ctx is cancelled. A failed round (Postgres or ClickHouse down) is
// logged once per outage and retried next tick; it never affects the applier.
func (p *Projector) Run(ctx context.Context) error {
	if p.o.Ready != nil {
		if err := p.o.Ready.Wait(ctx); err != nil {
			return err
		}
	}
	t := time.NewTicker(p.o.Interval)
	defer t.Stop()
	failing := false
	for {
		_, err := p.Round(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			if !failing {
				p.o.Log.Warn("people: projection round failed; retrying every interval", "err", err)
			}
			failing = true
			p.noteError(ctx, err)
		case err == nil && failing:
			p.o.Log.Info("people: projection recovered")
			failing = false
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Round projects everything changed since the cursor (minus Lookback),
// page by page, saving the cursor after each page ClickHouse accepted.
func (p *Projector) Round(ctx context.Context) (RoundStats, error) {
	var st RoundStats
	if !p.loaded {
		if err := p.loadCursor(ctx); err != nil {
			return st, err
		}
		p.loaded = true
	}
	n, err := p.profiles(ctx)
	st.Profiles = n
	if err != nil {
		return st, err
	}
	n, err = p.aliases(ctx)
	st.Aliases = n
	if err != nil {
		return st, err
	}
	if n > 0 && p.o.ReloadEvery > 0 && time.Since(p.lastReload) >= p.o.ReloadEvery {
		if err := p.o.Sink.ReloadAliases(ctx); err != nil {
			// The dictionary refreshes itself within 60 s; not worth failing the round.
			p.o.Log.Warn("people: reload dict_alias failed", "err", err)
		} else {
			p.lastReload = time.Now()
			st.Reloaded = true
		}
	}
	p.prune()
	return st, nil
}

func (p *Projector) profiles(ctx context.Context) (int, error) {
	afterTS, afterP, afterD := p.windowStart(p.cursor.Profiles), int64(-1), ""
	sent := 0
	for {
		rows, err := p.o.PG.Query(ctx, `
SELECT project_id, distinct_id, props::text, first_seen, last_seen, deleted_at, updated_at
FROM profiles
WHERE (updated_at, project_id, distinct_id) > ($1, $2, $3)
ORDER BY updated_at, project_id, distinct_id
LIMIT $4`, afterTS, afterP, afterD, p.o.PageSize)
		if err != nil {
			return sent, fmt.Errorf("people: read profiles: %w", err)
		}
		var (
			out  []ch.ProfileRow
			keys []profileKey
			got  int
		)
		for rows.Next() {
			var (
				r       ch.ProfileRow
				deleted *time.Time
			)
			if err := rows.Scan(&r.ProjectID, &r.DistinctID, &r.Props, &r.FirstSeen, &r.LastSeen, &deleted, &r.UpdatedAt); err != nil {
				rows.Close()
				return sent, fmt.Errorf("people: scan profile: %w", err)
			}
			got++
			afterTS, afterP, afterD = r.UpdatedAt, r.ProjectID, r.DistinctID
			k := profileKey{r.ProjectID, r.DistinctID}
			if prev, ok := p.sentProf[k]; ok && prev.Equal(r.UpdatedAt) {
				continue
			}
			// Deleted = deleted_at set and nothing applied after it (an op later
			// than the delete brings the user back).
			r.IsDeleted = deleted != nil && r.LastSeen.UnixMilli() <= deleted.UnixMilli()
			out = append(out, r)
			keys = append(keys, k)
		}
		if err := rows.Err(); err != nil {
			return sent, fmt.Errorf("people: read profiles: %w", err)
		}
		if err := p.o.Sink.InsertProfiles(ctx, out); err != nil {
			return sent, err
		}
		for i, k := range keys {
			p.sentProf[k] = out[i].UpdatedAt
		}
		sent += len(out)
		if got > 0 && afterTS.After(p.cursor.Profiles) {
			p.cursor.Profiles = afterTS
			if err := p.saveCursor(ctx); err != nil {
				return sent, err
			}
		}
		if got < p.o.PageSize {
			return sent, nil
		}
	}
}

func (p *Projector) aliases(ctx context.Context) (int, error) {
	afterTS, afterP, afterA := p.windowStart(p.cursor.Aliases), int64(-1), ""
	sent := 0
	for {
		rows, err := p.o.PG.Query(ctx, `
SELECT project_id, anon_id, distinct_id, updated_at
FROM aliases
WHERE (updated_at, project_id, anon_id) > ($1, $2, $3)
ORDER BY updated_at, project_id, anon_id
LIMIT $4`, afterTS, afterP, afterA, p.o.PageSize)
		if err != nil {
			return sent, fmt.Errorf("people: read aliases: %w", err)
		}
		var (
			out  []ch.AliasRow
			keys []aliasKey
			got  int
		)
		for rows.Next() {
			var r ch.AliasRow
			if err := rows.Scan(&r.ProjectID, &r.AnonID, &r.DistinctID, &r.UpdatedAt); err != nil {
				rows.Close()
				return sent, fmt.Errorf("people: scan alias: %w", err)
			}
			got++
			afterTS, afterP, afterA = r.UpdatedAt, r.ProjectID, r.AnonID
			k := aliasKey{r.ProjectID, r.AnonID}
			if prev, ok := p.sentAlias[k]; ok && prev.Equal(r.UpdatedAt) {
				continue
			}
			out = append(out, r)
			keys = append(keys, k)
		}
		if err := rows.Err(); err != nil {
			return sent, fmt.Errorf("people: read aliases: %w", err)
		}
		if err := p.o.Sink.InsertAliases(ctx, out); err != nil {
			return sent, err
		}
		for i, k := range keys {
			p.sentAlias[k] = out[i].UpdatedAt
		}
		sent += len(out)
		if got > 0 && afterTS.After(p.cursor.Aliases) {
			p.cursor.Aliases = afterTS
			if err := p.saveCursor(ctx); err != nil {
				return sent, err
			}
		}
		if got < p.o.PageSize {
			return sent, nil
		}
	}
}

// windowStart is where a round starts reading: Lookback behind the cursor,
// or the epoch before anything was projected.
func (p *Projector) windowStart(cursor time.Time) time.Time {
	if cursor.IsZero() {
		return time.Unix(0, 0)
	}
	return cursor.Add(-p.o.Lookback)
}

// prune forgets sent markers that fell out of the re-read window.
func (p *Projector) prune() {
	pf := p.cursor.Profiles.Add(-p.o.Lookback)
	for k, t := range p.sentProf {
		if t.Before(pf) {
			delete(p.sentProf, k)
		}
	}
	af := p.cursor.Aliases.Add(-p.o.Lookback)
	for k, t := range p.sentAlias {
		if t.Before(af) {
			delete(p.sentAlias, k)
		}
	}
}

func (p *Projector) loadCursor(ctx context.Context) error {
	var raw []byte
	err := p.o.PG.QueryRow(ctx, `SELECT cursor FROM job_state WHERE name = $1`, p.o.JobName).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		p.cursor = projCursor{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("people: load cursor: %w", err)
	}
	var c projCursor
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("people: cursor of %s: %w", p.o.JobName, err)
	}
	p.cursor = c
	return nil
}

func (p *Projector) saveCursor(ctx context.Context) error {
	raw, err := json.Marshal(p.cursor)
	if err != nil {
		return err
	}
	if _, err := p.o.PG.Exec(ctx, `
INSERT INTO job_state (name, cursor, last_run_at, last_ok_at, updated_at) VALUES ($1, $2, now(), now(), now())
ON CONFLICT (name) DO UPDATE
   SET cursor = EXCLUDED.cursor, last_run_at = now(), last_ok_at = now(), last_error = NULL, updated_at = now()`,
		p.o.JobName, raw); err != nil {
		return fmt.Errorf("people: save cursor: %w", err)
	}
	return nil
}

// noteError records the last failure in job_state (best effort: Postgres may
// be the thing that is down).
func (p *Projector) noteError(ctx context.Context, cause error) {
	_, _ = p.o.PG.Exec(ctx, `
INSERT INTO job_state (name, last_run_at, last_error, updated_at) VALUES ($1, now(), $2, now())
ON CONFLICT (name) DO UPDATE SET last_run_at = now(), last_error = EXCLUDED.last_error, updated_at = now()`,
		p.o.JobName, cause.Error())
}
