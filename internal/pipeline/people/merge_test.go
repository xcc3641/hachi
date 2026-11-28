package people

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"
)

func set(t int64, id, key, val string) Op {
	return Op{Stamp: Stamp{T: t, I: id, K: OpSet}, Key: key, Value: json.RawMessage(val)}
}
func once(t int64, id, key, val string) Op {
	return Op{Stamp: Stamp{T: t, I: id, K: OpOnce}, Key: key, Value: json.RawMessage(val)}
}
func unset(t int64, id, key string) Op {
	return Op{Stamp: Stamp{T: t, I: id, K: OpUnset}, Key: key}
}

func TestMergeRules(t *testing.T) {
	cases := []struct {
		name  string
		ops   []Op
		want  string // props as JSON, "" = key absent
		stamp Stamp
	}{
		{"set newest wins", []Op{set(2, "b", "k", `2`), set(1, "a", "k", `1`)}, `2`, Stamp{2, "b", OpSet}},
		{"set tie by id", []Op{set(5, "b", "k", `"b"`), set(5, "a", "k", `"a"`)}, `"b"`, Stamp{5, "b", OpSet}},
		{"once oldest wins", []Op{once(1, "a", "k", `"A"`), once(2, "b", "k", `"B"`)}, `"A"`, Stamp{1, "a", OpOnce}},
		{"once oldest wins, late arrival", []Op{once(2, "b", "k", `"B"`), once(1, "a", "k", `"A"`)}, `"A"`, Stamp{1, "a", OpOnce}},
		{"once tie by smaller id", []Op{once(5, "b", "k", `"b"`), once(5, "a", "k", `"a"`)}, `"a"`, Stamp{5, "a", OpOnce}},
		{"once never over set", []Op{set(9, "s", "k", `"S"`), once(1, "o", "k", `"O"`)}, `"S"`, Stamp{9, "s", OpSet}},
		{"set over earlier once", []Op{once(1, "o", "k", `"O"`), set(0, "s", "k", `"S"`)}, `"S"`, Stamp{0, "s", OpSet}},
		{"unset tombstone beats older set", []Op{unset(5, "u", "k"), set(4, "s", "k", `1`)}, "", Stamp{5, "u", OpUnset}},
		{"set unset set", []Op{set(1, "a", "k", `1`), unset(2, "b", "k"), set(3, "c", "k", `3`)}, `3`, Stamp{3, "c", OpSet}},
		{"once after unset does nothing", []Op{unset(1, "u", "k"), once(9, "o", "k", `1`)}, "", Stamp{1, "u", OpUnset}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _ := Merge(State{}, c.ops...)
			got, ok := s.Props["k"]
			if c.want == "" && ok || c.want != "" && string(got) != c.want {
				t.Fatalf("props[k] = %s (present %v), want %q", got, ok, c.want)
			}
			if s.Stamps["k"] != c.stamp {
				t.Fatalf("props_ts[k] = %+v, want %+v", s.Stamps["k"], c.stamp)
			}
		})
	}
}

func TestMergeSeenAndDelete(t *testing.T) {
	// A losing op still moves first_seen (a plain last-write-wins rule would not).
	s, _ := Merge(State{}, set(10, "b", "k", `1`), set(5, "a", "k", `0`), Op{Stamp: Stamp{T: 20, I: "c", K: OpTouch}})
	if s.FirstSeen != 5 || s.LastSeen != 20 || string(s.Props["k"]) != "1" {
		t.Fatalf("got %+v", s)
	}
	d := State{Props: map[string]json.RawMessage{}, Stamps: map[string]Stamp{}, FirstSeen: 5, LastSeen: 20, DeletedAt: 30}
	d2, changed := Merge(d, set(30, "x", "k", `1`), set(25, "y", "j", `1`))
	if changed || len(d2.Props) != 0 {
		t.Fatalf("ops at or before the delete applied: %+v", d2)
	}
	d3, changed := Merge(d, set(31, "x", "k", `1`))
	if !changed || string(d3.Props["k"]) != "1" || d3.LastSeen != 31 {
		t.Fatalf("op after the delete ignored: %+v", d3)
	}
	// Replaying is a no-op and reports no change.
	if _, changed := Merge(d3, set(31, "x", "k", `1`)); changed {
		t.Fatal("replay reported a change")
	}
}

// reference computes the merge result independently of Merge: per key the
// maximum by rank, first / last seen = min / max over all ops.
func reference(ops []Op) State {
	s := State{Props: map[string]json.RawMessage{}, Stamps: map[string]Stamp{}}
	best := map[string]Op{}
	for i, op := range ops {
		if i == 0 || op.T < s.FirstSeen {
			s.FirstSeen = op.T
		}
		if i == 0 || op.T > s.LastSeen {
			s.LastSeen = op.T
		}
		if op.K == OpTouch {
			continue
		}
		if b, ok := best[op.Key]; !ok || rankLess(b.Stamp, op.Stamp) {
			best[op.Key] = op
		}
	}
	for k, op := range best {
		s.Stamps[k] = op.Stamp
		if op.K != OpUnset {
			s.Props[k] = op.Value
		}
	}
	return s
}

// rankLess spells out the merge tuple: (1, t, i) for set/unset,
// (0, -t, -i) for once.
func rankLess(a, b Stamp) bool {
	ra, rb := 0, 0
	if a.K != OpOnce {
		ra = 1
	}
	if b.K != OpOnce {
		rb = 1
	}
	if ra != rb {
		return ra < rb
	}
	if a.T != b.T {
		if ra == 1 {
			return a.T < b.T
		}
		return a.T > b.T
	}
	if ra == 1 {
		return a.I < b.I
	}
	return a.I > b.I
}

// randomOps builds ops the way records produce them: unique record ids, one
// (t, i) per record, timestamps from a narrow range so ties are common.
func randomOps(r *rand.Rand, records int) []Op {
	keys := []string{"plan", "name", "first_seen_at", "vip", "lang"}
	var ops []Op
	for n := 0; n < records; n++ {
		st := Stamp{T: 1000 + r.Int64N(8), I: fmt.Sprintf("%08x-0000-4000-8000-%012x", r.Uint32(), n)}
		switch r.IntN(4) {
		case 0, 1:
			st.K = OpSet
			if r.IntN(2) == 0 {
				st.K = OpOnce
			}
			for _, k := range keys[:1+r.IntN(len(keys))] {
				ops = append(ops, Op{Stamp: st, Key: k, Value: json.RawMessage(fmt.Sprintf(`"v%d"`, n))})
			}
		case 2:
			st.K = OpUnset
			ops = append(ops, Op{Stamp: st, Key: keys[r.IntN(len(keys))]})
		case 3:
			st.K = OpTouch
			ops = append(ops, Op{Stamp: st})
		}
	}
	return ops
}

// TestMergeOrderIndependent: random op sets, each shuffled with ~30 %
// duplicated, folded in random chunks; every fold equals the reference.
func TestMergeOrderIndependent(t *testing.T) {
	r := rand.New(rand.NewPCG(20261127, 3))
	const sets, perms = 200, 200
	for s := 0; s < sets; s++ {
		ops := randomOps(r, 5+r.IntN(60))
		want := reference(ops)
		for p := 0; p < perms; p++ {
			seq := append([]Op(nil), ops...)
			for _, op := range ops {
				if r.IntN(10) < 3 {
					seq = append(seq, op)
				}
			}
			r.Shuffle(len(seq), func(i, j int) { seq[i], seq[j] = seq[j], seq[i] })
			got := State{}
			for len(seq) > 0 {
				n := 1 + r.IntN(len(seq))
				got, _ = Merge(got, seq[:n]...)
				seq = seq[n:]
			}
			if !got.Equal(want) {
				t.Fatalf("set %d perm %d:\n got  %+v\n want %+v", s, p, got, want)
			}
		}
	}
	t.Logf("pure merge: %d op sets × %d permutations (30%% duplicates, random chunking) all equal the reference", sets, perms)
}
