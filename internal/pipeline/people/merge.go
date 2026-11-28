// Package people is the M1-3 profile pipeline, in two independent halves:
//
//   - Applier consumes the "people" consumer of the analytics queue and writes
//     Postgres only: profile operations folded into profiles (props +
//     props_ts), identify into aliases, sdk_stats into ingest_counters.
//   - Projector copies changed profiles / aliases rows from Postgres to
//     ClickHouse in the background; ClickHouse being down never stalls the
//     applier.
//
// Merge (this file) is the truth of the merge rules; the database layer only
// loads state, calls it and writes the result back. See
// the rules below.
package people

import (
	"bytes"
	"encoding/json"
	"maps"
	"sort"

	"github.com/xcc3641/hachi/internal/ingest/analytics"
)

// OpKind is what one operation does to one key. Set, Once and Unset are the
// values stored in props_ts[key].k; Touch never is.
type OpKind string

const (
	OpSet   OpKind = "set"   // people_set: newest ts wins
	OpOnce  OpKind = "once"  // people_set_once: oldest ts wins, never over a set / unset
	OpUnset OpKind = "unset" // people_unset: like set, leaves a tombstone
	OpTouch OpKind = "touch" // identify target: only first_seen / last_seen
)

// Stamp identifies the operation that currently owns a key:
// props_ts[key] = {"t": ms, "i": record id, "k": kind}.
type Stamp struct {
	T int64  `json:"t"`
	I string `json:"i"`
	K OpKind `json:"k"`
}

// Op is one key of one profile record. Every key of a record shares the
// record's (T, I).
type Op struct {
	Stamp
	Key   string          // "" for OpTouch
	Value json.RawMessage // set / once only
}

// State is one profiles row as the merge sees it. FirstSeen = LastSeen = 0
// means no operation has been applied yet.
type State struct {
	Props     map[string]json.RawMessage
	Stamps    map[string]Stamp // props_ts
	FirstSeen int64            // Unix ms
	LastSeen  int64            // Unix ms
	DeletedAt int64            // Unix ms (floor) of deleted_at; 0 = never deleted
}

// Outranks reports whether a beats b. Any set / unset beats any once; among
// set / unset the larger (t, i) wins, among once the smaller (t, i) wins.
// Equal stamps do not outrank each other (a replay changes nothing).
func Outranks(a, b Stamp) bool {
	ac, bc := a.K != OpOnce, b.K != OpOnce
	if ac != bc {
		return ac
	}
	if a.T != b.T {
		return (a.T > b.T) == ac
	}
	if a.I != b.I {
		return (a.I > b.I) == ac
	}
	return false
}

// Merge folds ops into a copy of s and reports whether anything changed.
// The result depends only on the set of ops (any order, any duplicates):
// each key ends up owned by its highest-ranked op and first / last seen are
// min / max over every op not cut off by DeletedAt.
func Merge(s State, ops ...Op) (State, bool) {
	out := State{
		Props:     maps.Clone(s.Props),
		Stamps:    maps.Clone(s.Stamps),
		FirstSeen: s.FirstSeen,
		LastSeen:  s.LastSeen,
		DeletedAt: s.DeletedAt,
	}
	if out.Props == nil {
		out.Props = map[string]json.RawMessage{}
	}
	if out.Stamps == nil {
		out.Stamps = map[string]Stamp{}
	}
	changed := false
	for _, op := range ops {
		if out.apply(op) {
			changed = true
		}
	}
	return out, changed
}

func (s *State) apply(op Op) bool {
	if s.DeletedAt != 0 && op.T <= s.DeletedAt {
		return false // before the per-user delete
	}
	changed := false
	// first / last seen count every op, winner or not (the profile table only
	// updates them for winners, which makes them depend on arrival order).
	if s.FirstSeen == 0 && s.LastSeen == 0 {
		s.FirstSeen, s.LastSeen, changed = op.T, op.T, true
	}
	if op.T < s.FirstSeen {
		s.FirstSeen, changed = op.T, true
	}
	if op.T > s.LastSeen {
		s.LastSeen, changed = op.T, true
	}
	if op.K == OpTouch {
		return changed
	}
	if cur, ok := s.Stamps[op.Key]; ok && !Outranks(op.Stamp, cur) {
		return changed
	}
	s.Stamps[op.Key] = op.Stamp
	if op.K == OpUnset {
		delete(s.Props, op.Key)
	} else {
		s.Props[op.Key] = op.Value
	}
	return true
}

// Equal compares two states; values compare by bytes.
func (s State) Equal(o State) bool {
	if s.FirstSeen != o.FirstSeen || s.LastSeen != o.LastSeen || s.DeletedAt != o.DeletedAt {
		return false
	}
	return maps.Equal(s.Stamps, o.Stamps) &&
		maps.EqualFunc(s.Props, o.Props, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
}

// Ops splits one queue record into the profile operations it applies to
// Record.DistinctID: one per key for people_set / people_set_once /
// people_unset, one OpTouch for identify. Other kinds, and identify of an
// id to itself, yield nothing.
func Ops(r analytics.Record) []Op {
	st := func(k OpKind) Stamp { return Stamp{T: r.TS, I: r.ID, K: k} }
	var ops []Op
	switch r.Kind {
	case analytics.KindPeopleSet, analytics.KindPeopleSetOnce:
		k := OpSet
		if r.Kind == analytics.KindPeopleSetOnce {
			k = OpOnce
		}
		for _, key := range sortedKeys(r.Props) {
			ops = append(ops, Op{Stamp: st(k), Key: key, Value: r.Props[key]})
		}
	case analytics.KindPeopleUnset:
		for _, key := range r.UnsetKeys {
			ops = append(ops, Op{Stamp: st(OpUnset), Key: key})
		}
	case analytics.KindIdentify:
		if r.AnonID != r.DistinctID {
			ops = append(ops, Op{Stamp: st(OpTouch)})
		}
	}
	return ops
}

// Alias is the winning identify for one anonymous id.
type Alias struct {
	DistinctID string
	TS         int64  // Unix ms
	RecordID   string // lower-case UUID
}

// Precedes reports whether a wins over b: the smaller (ts, record id).
// Same rule as the aliases upsert in Postgres.
func (a Alias) Precedes(b Alias) bool {
	if a.TS != b.TS {
		return a.TS < b.TS
	}
	return a.RecordID < b.RecordID
}

func sortedKeys(m map[string]json.RawMessage) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
