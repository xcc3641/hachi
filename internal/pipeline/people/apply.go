package people

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
	"github.com/xcc3641/hachi/internal/privacy"
	"github.com/xcc3641/hachi/internal/spool"
)

// ApplierOptions configures the Postgres half. Zero values take the defaults.
type ApplierOptions struct {
	PG       *pgxpool.Pool
	Consumer *spool.Consumer // the analytics queue's "people" consumer
	Log      *slog.Logger

	BatchSize     int           // records per transaction; default 500
	BatchWait     time.Duration // max wait to fill a batch; default 1s
	TxTimeout     time.Duration // hard limit of one transaction; default 10s (Projector.Lookback must exceed it)
	MaxBackoff    time.Duration // retry backoff cap after a failed transaction; default 30s
	SeenRetention time.Duration // how long sdk_stats ids are remembered; default 7 days
}

const (
	defaultBatchSize     = 500
	defaultBatchWait     = time.Second
	defaultTxTimeout     = 10 * time.Second
	defaultMaxBackoff    = 30 * time.Second
	defaultSeenRetention = 7 * 24 * time.Hour
	seenPruneEvery       = time.Hour
)

// Applier folds profile records into Postgres. One Applier per process;
// concurrent appliers stay correct (rows are locked in key order) but are
// not needed.
type Applier struct {
	o ApplierOptions

	beforeCommit func(context.Context, pgx.Tx) error // test hook
}

// NewApplier fills defaults.
func NewApplier(o ApplierOptions) *Applier {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.BatchSize <= 0 {
		o.BatchSize = defaultBatchSize
	}
	if o.BatchWait <= 0 {
		o.BatchWait = defaultBatchWait
	}
	if o.TxTimeout <= 0 {
		o.TxTimeout = defaultTxTimeout
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = defaultMaxBackoff
	}
	if o.SeenRetention <= 0 {
		o.SeenRetention = defaultSeenRetention
	}
	return &Applier{o: o}
}

// Run reads batches from the consumer, applies each in one transaction and
// commits the checkpoint only after the transaction committed. A failed
// transaction is retried with backoff (1s doubling to MaxBackoff) and the
// checkpoint stays put. Returns ctx.Err() or spool.ErrClosed.
func (a *Applier) Run(ctx context.Context) error {
	lastPrune := time.Time{}
	for {
		es, err := a.o.Consumer.Read(ctx, a.o.BatchSize, a.o.BatchWait)
		if err != nil {
			return err
		}
		recs := make([]analytics.Record, 0, len(es))
		for _, e := range es {
			r, err := analytics.Decode(e.Data)
			if errors.Is(err, analytics.ErrVersion) {
				// A newer build wrote this; skipping would lose it. Stall until upgraded.
				a.o.Log.Error("people: record from a newer version; waiting for upgrade", "seq", e.Pos.Seq, "err", err)
				<-ctx.Done()
				return ctx.Err()
			}
			if err != nil {
				a.o.Log.Warn("people: skip undecodable record", "seq", e.Pos.Seq, "err", err)
				continue
			}
			recs = append(recs, r)
		}

		backoff := min(time.Second, a.o.MaxBackoff)
		for attempt := 1; ; attempt++ {
			err := a.Apply(ctx, recs)
			if err == nil {
				if attempt > 1 {
					a.o.Log.Info("people: postgres back, batch applied", "attempts", attempt)
				}
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			a.o.Log.Warn("people: apply failed; retrying", "attempt", attempt, "records", len(recs), "err", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, a.o.MaxBackoff)
		}
		if err := a.o.Consumer.Commit(es[len(es)-1].Pos); err != nil {
			return err
		}

		if time.Since(lastPrune) >= seenPruneEvery {
			if err := a.PruneSeen(ctx); err != nil {
				a.o.Log.Warn("people: prune sdk_stats_seen failed", "err", err)
			} else {
				lastPrune = time.Now()
			}
		}
	}
}

// PruneSeen forgets sdk_stats ids older than SeenRetention.
func (a *Applier) PruneSeen(ctx context.Context) error {
	_, err := a.o.PG.Exec(ctx, `DELETE FROM sdk_stats_seen WHERE seen_at < now() - $1::interval`,
		fmt.Sprintf("%d seconds", int64(a.o.SeenRetention/time.Second)))
	return err
}

type profileKey struct {
	project  int64
	distinct string
}

type aliasKey struct {
	project int64
	anon    string
}

type statsRec struct {
	id      string
	project int64
	day     string
	dropped map[string]int64
}

// batch is a decoded set of records, grouped for one transaction.
type batch struct {
	ops     map[profileKey][]Op
	aliases map[aliasKey]Alias
	stats   map[string]statsRec // by record id
}

// group sorts records into the batch. Profile operations and identifies
// that predate a per-user deletion of either id (tomb) are left out before
// anything is reduced, so the result stays independent of batching.
// recordIDs are every (project, id) the profile records of recs name.
func recordIDs(recs []analytics.Record) []privacy.Key {
	var out []privacy.Key
	for _, r := range recs {
		switch r.Kind {
		case analytics.KindIdentify:
			out = append(out, privacy.Key{Project: r.ProjectID, ID: r.AnonID})
			fallthrough
		case analytics.KindPeopleSet, analytics.KindPeopleSetOnce, analytics.KindPeopleUnset:
			out = append(out, privacy.Key{Project: r.ProjectID, ID: r.DistinctID})
		}
	}
	return out
}

func (a *Applier) group(recs []analytics.Record, tomb privacy.Tombstones) batch {
	b := batch{ops: map[profileKey][]Op{}, aliases: map[aliasKey]Alias{}, stats: map[string]statsRec{}}
	for _, r := range recs {
		switch r.Kind {
		case analytics.KindPeopleSet, analytics.KindPeopleSetOnce, analytics.KindPeopleUnset, analytics.KindIdentify:
		case analytics.KindSDKStats:
			if !isUUID(r.ID) {
				a.o.Log.Warn("people: skip sdk_stats with bad id", "id", r.ID)
				continue
			}
			b.stats[r.ID] = statsRec{id: r.ID, project: r.ProjectID, day: time.UnixMilli(r.TS).UTC().Format(time.DateOnly), dropped: r.Dropped}
			continue
		default:
			continue // track and anything newer: not ours, checkpoint still advances
		}
		if r.DistinctID == "" {
			continue
		}
		if tomb.Suppressed(privacy.Key{Project: r.ProjectID, ID: r.DistinctID}, r.TS) ||
			r.Kind == analytics.KindIdentify && tomb.Suppressed(privacy.Key{Project: r.ProjectID, ID: r.AnonID}, r.TS) {
			continue
		}
		if r.Kind == analytics.KindIdentify {
			if r.AnonID == "" || r.AnonID == r.DistinctID {
				continue
			}
			if !isUUID(r.ID) {
				a.o.Log.Warn("people: skip identify with bad id", "id", r.ID)
				continue
			}
			k := aliasKey{r.ProjectID, r.AnonID}
			in := Alias{DistinctID: r.DistinctID, TS: r.TS, RecordID: r.ID}
			if cur, ok := b.aliases[k]; !ok || in.Precedes(cur) {
				b.aliases[k] = in
			}
		}
		if ops := Ops(r); len(ops) > 0 {
			k := profileKey{r.ProjectID, r.DistinctID}
			b.ops[k] = append(b.ops[k], ops...)
		}
	}
	return b
}

// Apply writes one batch in one transaction (bounded by TxTimeout). Records
// of projects that no longer exist are dropped. Applying the same records
// again, in any order, leaves profiles and aliases unchanged; sdk_stats are
// counted once per record id within SeenRetention.
func (a *Applier) Apply(ctx context.Context, recs []analytics.Record) error {
	b := a.group(recs, nil)
	if len(b.ops) == 0 && len(b.aliases) == 0 && len(b.stats) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, a.o.TxTimeout)
	defer cancel()
	tx, err := a.o.PG.Begin(ctx)
	if err != nil {
		return fmt.Errorf("people: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// M6-1: drop what predates a per-user deletion (deleted_users).
	tomb, err := privacy.LoadTombstones(ctx, tx, recordIDs(recs))
	if err != nil {
		return fmt.Errorf("people: %w", err)
	}
	if len(tomb) > 0 {
		b = a.group(recs, tomb)
	}

	if err := a.dropMissingProjects(ctx, tx, &b); err != nil {
		return err
	}
	if err := applyProfiles(ctx, tx, b.ops); err != nil {
		return err
	}
	if err := applyAliases(ctx, tx, b.aliases); err != nil {
		return err
	}
	if err := applyStats(ctx, tx, b.stats); err != nil {
		return err
	}
	if a.beforeCommit != nil {
		if err := a.beforeCommit(ctx, tx); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("people: commit: %w", err)
	}
	return nil
}

// dropMissingProjects removes records whose project is gone (deleted, or a
// HACHI_DEV_KEYS project never created); their foreign keys would fail the
// transaction forever.
func (a *Applier) dropMissingProjects(ctx context.Context, tx pgx.Tx, b *batch) error {
	want := map[int64]bool{}
	for k := range b.ops {
		want[k.project] = true
	}
	for k := range b.aliases {
		want[k.project] = true
	}
	for _, s := range b.stats {
		want[s.project] = true
	}
	ids := make([]int64, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	rows, err := tx.Query(ctx, `SELECT id FROM projects WHERE id = ANY($1)`, ids)
	if err != nil {
		return fmt.Errorf("people: projects: %w", err)
	}
	have, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("people: projects: %w", err)
	}
	exists := map[int64]bool{}
	for _, id := range have {
		exists[id] = true
	}
	dropped := 0
	for k := range b.ops {
		if !exists[k.project] {
			delete(b.ops, k)
			dropped++
		}
	}
	for k := range b.aliases {
		if !exists[k.project] {
			delete(b.aliases, k)
			dropped++
		}
	}
	for id, s := range b.stats {
		if !exists[s.project] {
			delete(b.stats, id)
			dropped++
		}
	}
	if dropped > 0 {
		a.o.Log.Warn("people: dropped records of unknown projects", "groups", dropped)
	}
	return nil
}

// applyProfiles: make sure every row exists (placeholder insert), lock them
// all in key order, merge in Go, write back the changed ones. Key order on
// both the insert and the lock keeps concurrent appliers deadlock-free.
func applyProfiles(ctx context.Context, tx pgx.Tx, ops map[profileKey][]Op) error {
	if len(ops) == 0 {
		return nil
	}
	keys := make([]profileKey, 0, len(ops))
	for k := range ops {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].project != keys[j].project {
			return keys[i].project < keys[j].project
		}
		return keys[i].distinct < keys[j].distinct
	})
	pids := make([]int64, len(keys))
	dids := make([]string, len(keys))
	firsts := make([]time.Time, len(keys))
	lasts := make([]time.Time, len(keys))
	for i, k := range keys {
		pids[i], dids[i] = k.project, k.distinct
		lo, hi := ops[k][0].T, ops[k][0].T
		for _, op := range ops[k] {
			lo, hi = min(lo, op.T), max(hi, op.T)
		}
		firsts[i], lasts[i] = time.UnixMilli(lo), time.UnixMilli(hi)
	}
	// A new row starts as {} with first/last = the group's min/max ts, which is
	// exactly what merging the group into an empty state yields for them.
	if _, err := tx.Exec(ctx, `
INSERT INTO profiles (project_id, distinct_id, first_seen, last_seen, updated_at)
SELECT p, d, f, l, clock_timestamp()
FROM unnest($1::bigint[], $2::text[], $3::timestamptz[], $4::timestamptz[]) AS u(p, d, f, l)
ORDER BY p, d
ON CONFLICT (project_id, distinct_id) DO NOTHING`, pids, dids, firsts, lasts); err != nil {
		return fmt.Errorf("people: create profiles: %w", err)
	}

	rows, err := tx.Query(ctx, `
SELECT project_id, distinct_id, props::text, props_ts::text, first_seen, last_seen, deleted_at
FROM profiles
WHERE (project_id, distinct_id) IN (SELECT * FROM unnest($1::bigint[], $2::text[]))
ORDER BY project_id, distinct_id
FOR UPDATE`, pids, dids)
	if err != nil {
		return fmt.Errorf("people: lock profiles: %w", err)
	}
	type loaded struct {
		k profileKey
		s State
	}
	var cur []loaded
	for rows.Next() {
		var (
			l             loaded
			props, stamps string
			first, last   time.Time
			deleted       *time.Time
		)
		if err := rows.Scan(&l.k.project, &l.k.distinct, &props, &stamps, &first, &last, &deleted); err != nil {
			rows.Close()
			return fmt.Errorf("people: scan profile: %w", err)
		}
		if err := json.Unmarshal([]byte(props), &l.s.Props); err != nil {
			rows.Close()
			return fmt.Errorf("people: profile %d/%s props: %w", l.k.project, l.k.distinct, err)
		}
		if err := json.Unmarshal([]byte(stamps), &l.s.Stamps); err != nil {
			rows.Close()
			return fmt.Errorf("people: profile %d/%s props_ts: %w", l.k.project, l.k.distinct, err)
		}
		l.s.FirstSeen, l.s.LastSeen = first.UnixMilli(), last.UnixMilli()
		if deleted != nil {
			l.s.DeletedAt = deleted.UnixMilli()
		}
		cur = append(cur, l)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("people: lock profiles: %w", err)
	}

	var (
		upPid            []int64
		upDid, upP, upTS []string
		upFirst, upLast  []time.Time
	)
	for _, l := range cur {
		next, changed := Merge(l.s, ops[l.k]...)
		if !changed {
			continue
		}
		p, err := json.Marshal(next.Props)
		if err != nil {
			return fmt.Errorf("people: profile %d/%s: %w", l.k.project, l.k.distinct, err)
		}
		ts, err := json.Marshal(next.Stamps)
		if err != nil {
			return fmt.Errorf("people: profile %d/%s: %w", l.k.project, l.k.distinct, err)
		}
		upPid = append(upPid, l.k.project)
		upDid = append(upDid, l.k.distinct)
		upP = append(upP, string(p))
		upTS = append(upTS, string(ts))
		upFirst = append(upFirst, time.UnixMilli(next.FirstSeen))
		upLast = append(upLast, time.UnixMilli(next.LastSeen))
	}
	if len(upPid) == 0 {
		return nil
	}
	// updated_at strictly increases per row, by at least 1 ms (ClickHouse keeps
	// it at ms precision and uses it as the ReplacingMergeTree version).
	if _, err := tx.Exec(ctx, `
UPDATE profiles AS p
SET props = u.props::jsonb, props_ts = u.ts::jsonb, first_seen = u.f, last_seen = u.l,
    updated_at = GREATEST(clock_timestamp(), p.updated_at + interval '1 millisecond')
FROM unnest($1::bigint[], $2::text[], $3::text[], $4::text[], $5::timestamptz[], $6::timestamptz[]) AS u(pid, did, props, ts, f, l)
WHERE p.project_id = u.pid AND p.distinct_id = u.did`, upPid, upDid, upP, upTS, upFirst, upLast); err != nil {
		return fmt.Errorf("people: update profiles: %w", err)
	}
	return nil
}

// applyAliases is the identify upsert, one statement for the
// batch (pre-reduced to one winner per anon id), in key order.
func applyAliases(ctx context.Context, tx pgx.Tx, aliases map[aliasKey]Alias) error {
	if len(aliases) == 0 {
		return nil
	}
	keys := make([]aliasKey, 0, len(aliases))
	for k := range aliases {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].project != keys[j].project {
			return keys[i].project < keys[j].project
		}
		return keys[i].anon < keys[j].anon
	})
	pids := make([]int64, len(keys))
	anons := make([]string, len(keys))
	dids := make([]string, len(keys))
	tss := make([]time.Time, len(keys))
	rids := make([]string, len(keys))
	for i, k := range keys {
		al := aliases[k]
		pids[i], anons[i], dids[i], tss[i], rids[i] = k.project, k.anon, al.DistinctID, time.UnixMilli(al.TS), al.RecordID
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO aliases AS a (project_id, anon_id, distinct_id, ts, record_id, updated_at)
SELECT p, an, d, t, r::uuid, clock_timestamp()
FROM unnest($1::bigint[], $2::text[], $3::text[], $4::timestamptz[], $5::text[]) AS u(p, an, d, t, r)
ORDER BY p, an
ON CONFLICT (project_id, anon_id) DO UPDATE
   SET distinct_id = EXCLUDED.distinct_id, ts = EXCLUDED.ts, record_id = EXCLUDED.record_id,
       updated_at = GREATEST(clock_timestamp(), a.updated_at + interval '1 millisecond')
 WHERE (EXCLUDED.ts, EXCLUDED.record_id) < (a.ts, a.record_id)`, pids, anons, dids, tss, rids); err != nil {
		return fmt.Errorf("people: upsert aliases: %w", err)
	}
	return nil
}

// applyStats counts sdk_stats.dropped into ingest_counters (kind
// sdk_dropped, day = UTC day of the record ts), each record id once:
// only ids that sdk_stats_seen did not have yet are counted.
func applyStats(ctx context.Context, tx pgx.Tx, stats map[string]statsRec) error {
	if len(stats) == 0 {
		return nil
	}
	ids := make([]string, 0, len(stats))
	for id := range stats {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	pids := make([]int64, len(ids))
	for i, id := range ids {
		pids[i] = stats[id].project
	}
	rows, err := tx.Query(ctx, `
INSERT INTO sdk_stats_seen (record_id, project_id)
SELECT r::uuid, p FROM unnest($1::text[], $2::bigint[]) AS u(r, p)
ORDER BY 1
ON CONFLICT (record_id) DO NOTHING
RETURNING record_id::text`, ids, pids)
	if err != nil {
		return fmt.Errorf("people: sdk_stats_seen: %w", err)
	}
	fresh, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("people: sdk_stats_seen: %w", err)
	}
	type ck struct {
		project     int64
		day, reason string
	}
	sum := map[ck]int64{}
	for _, id := range fresh {
		s := stats[id]
		for reason, n := range s.dropped {
			if n > 0 && reason != "" {
				sum[ck{s.project, s.day, reason}] += n
			}
		}
	}
	if len(sum) == 0 {
		return nil
	}
	cks := make([]ck, 0, len(sum))
	for k := range sum {
		cks = append(cks, k)
	}
	sort.Slice(cks, func(i, j int) bool {
		a, b := cks[i], cks[j]
		if a.project != b.project {
			return a.project < b.project
		}
		if a.day != b.day {
			return a.day < b.day
		}
		return a.reason < b.reason
	})
	cp := make([]int64, len(cks))
	cd := make([]string, len(cks))
	cr := make([]string, len(cks))
	cn := make([]int64, len(cks))
	for i, k := range cks {
		cp[i], cd[i], cr[i], cn[i] = k.project, k.day, k.reason, sum[k]
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO ingest_counters (project_id, day, kind, reason, n)
SELECT p, d::date, 'sdk_dropped', r, n FROM unnest($1::bigint[], $2::text[], $3::text[], $4::bigint[]) AS u(p, d, r, n)
ORDER BY p, d, r
ON CONFLICT (project_id, day, kind, reason) DO UPDATE SET n = ingest_counters.n + EXCLUDED.n`, cp, cd, cr, cn); err != nil {
		return fmt.Errorf("people: ingest_counters: %w", err)
	}
	return nil
}

// isUUID accepts the canonical 8-4-4-4-12 hex form (the ingest handler
// already rejects anything else with bad_id; this keeps a ::uuid cast from
// failing a whole transaction forever).
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}
