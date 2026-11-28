package privacy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// IDHash is lower(hex(sha256(id))): how a deleted id is stored (deleted_users,
// audit_log) and matched in ClickHouse; the raw id is never written.
func IDHash(id string) string {
	s := sha256.Sum256([]byte(id))
	return hex.EncodeToString(s[:])
}

// lockKey serializes a deletion against the people applier
// (pg_advisory_xact_lock, exclusive here, shared there): an applier
// transaction either finishes before the deletion or reads its tombstones.
const lockKey int64 = 0x6861636869646c75 // "hachidlu"

// Key names one id of one project.
type Key struct {
	Project int64
	ID      string
}

// Tombstones maps a deleted id to its deletion time (Unix ms).
type Tombstones map[Key]int64

// Suppressed reports whether an operation on k at ts (Unix ms) predates k's
// deletion and must be dropped. Later operations count again: the user
// came back and starts from an empty profile.
func (t Tombstones) Suppressed(k Key, ts int64) bool {
	at, ok := t[k]
	return ok && ts <= at
}

// LoadTombstones takes the shared side of the deletion lock (for the rest of
// tx) and returns the tombstones of keys. Call it inside the transaction
// that applies operations on those keys.
func LoadTombstones(ctx context.Context, tx pgx.Tx, keys []Key) (Tombstones, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, lockKey); err != nil {
		return nil, fmt.Errorf("privacy: lock: %w", err)
	}
	if len(keys) == 0 {
		return nil, nil
	}
	byHash := make(map[Key]Key, len(keys))
	pids := make([]int64, 0, len(keys))
	hashes := make([]string, 0, len(keys))
	for _, k := range keys {
		hk := Key{k.Project, IDHash(k.ID)}
		if _, dup := byHash[hk]; dup {
			continue
		}
		byHash[hk] = k
		pids = append(pids, hk.Project)
		hashes = append(hashes, hk.ID)
	}
	rows, err := tx.Query(ctx, `
SELECT d.project_id, d.id_sha256, d.deleted_at
FROM deleted_users d JOIN unnest($1::bigint[], $2::text[]) AS u(p, h) ON d.project_id = u.p AND d.id_sha256 = u.h`, pids, hashes)
	if err != nil {
		return nil, fmt.Errorf("privacy: tombstones: %w", err)
	}
	defer rows.Close()
	var out Tombstones
	for rows.Next() {
		var hk Key
		var at time.Time
		if err := rows.Scan(&hk.Project, &hk.ID, &at); err != nil {
			return nil, fmt.Errorf("privacy: tombstones: %w", err)
		}
		if out == nil {
			out = Tombstones{}
		}
		out[byHash[hk]] = at.UnixMilli()
	}
	return out, rows.Err()
}

// AliasRow is one aliases row: anon → distinct, single hop.
type AliasRow struct{ Anon, Distinct string }

// IDSet is who a deletion covers.
type IDSet struct {
	Given  string   // the id asked for
	Target string   // the person Given is an anonymous id of; "" = none
	IDs    []string // every id deleted, sorted
}

// IDRule explains ResolveIDs; reports print it.
const IDRule = "deleted ids = the given id + every anonymous id aliased to it (aliases.distinct_id = given). " +
	"If the given id is itself an anonymous id of a person, its alias row goes, but that person stays unless " +
	"--include-target: then the person and every anonymous id aliased to them go too. One hop only (no chains)."

// ResolveIDs applies IDRule to the alias rows that mention given (and, with
// includeTarget, its target).
func ResolveIDs(given string, rows []AliasRow, includeTarget bool) IDSet {
	set := map[string]bool{given: true}
	s := IDSet{Given: given}
	for _, r := range rows {
		if r.Anon == given && r.Distinct != given {
			s.Target = r.Distinct
		}
	}
	people := []string{given}
	if includeTarget && s.Target != "" {
		people = append(people, s.Target)
		set[s.Target] = true
	}
	for _, r := range rows {
		for _, p := range people {
			if r.Distinct == p && r.Anon != "" {
				set[r.Anon] = true
			}
		}
	}
	for id := range set {
		s.IDs = append(s.IDs, id)
	}
	sort.Strings(s.IDs)
	return s
}

// Hashes returns IDHash of each id, sorted and deduplicated.
func Hashes(ids []string) []string {
	m := map[string]bool{}
	for _, id := range ids {
		m[IDHash(id)] = true
	}
	out := make([]string, 0, len(m))
	for h := range m {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}
