package privacy

import (
	"reflect"
	"strings"
	"testing"
)

func TestResolveIDs(t *testing.T) {
	rows := []AliasRow{
		{"anon-a1", "user-a"}, {"anon-a2", "user-a"}, // user-a's anonymous ids
		{"user-a", "person-x"},                       // user-a is itself an anonymous id of person-x
		{"anon-x", "person-x"}, {"anon-b", "user-b"}, // unrelated to user-a unless include-target
	}
	for _, c := range []struct {
		name          string
		given         string
		includeTarget bool
		ids           []string
		target        string
	}{
		{"person with anon ids", "user-a", false, []string{"anon-a1", "anon-a2", "user-a"}, "person-x"},
		{"include target", "user-a", true, []string{"anon-a1", "anon-a2", "anon-x", "person-x", "user-a"}, "person-x"},
		{"anon id only", "anon-a1", false, []string{"anon-a1"}, "user-a"},
		{"anon id + its person (one hop)", "anon-a1", true, []string{"anon-a1", "anon-a2", "user-a"}, "user-a"},
		{"unknown id", "nobody", true, []string{"nobody"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := ResolveIDs(c.given, rows, c.includeTarget)
			if !reflect.DeepEqual(s.IDs, c.ids) || s.Target != c.target || s.Given != c.given {
				t.Errorf("got %+v, want ids %v target %q", s, c.ids, c.target)
			}
		})
	}
}

func TestHashes(t *testing.T) {
	// sha256("abc"), the FIPS test vector.
	if IDHash("abc") != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Errorf("IDHash(abc) = %s", IDHash("abc"))
	}
	h := Hashes([]string{"b", "a", "b"})
	if len(h) != 2 || h[0] > h[1] {
		t.Errorf("Hashes %v", h)
	}
}

// TestStatementsCarryNoRawIDs: the ClickHouse plan names the project and id
// hashes only (ClickHouse keeps statement text in system.mutations and the
// query log); a non-hash string cannot be injected.
func TestStatementsCarryNoRawIDs(t *testing.T) {
	ids := []string{"user-a", "anon-a1"}
	hs := append(Hashes(ids), "x') OR 1=1 --")
	st := Statements(7, hs)
	if len(st) != 3 || !strings.HasPrefix(st[0], "ALTER TABLE events DELETE WHERE project_id = 7 AND ") ||
		!strings.HasPrefix(st[1], "ALTER TABLE profiles DELETE ") || !strings.HasPrefix(st[2], "ALTER TABLE aliases DELETE ") {
		t.Fatalf("statements %q", st)
	}
	for _, s := range st {
		for _, id := range ids {
			if strings.Contains(s, id) {
				t.Errorf("raw id %q in %s", id, s)
			}
		}
		if strings.Contains(s, "OR 1=1") {
			t.Errorf("unchecked hash inlined: %s", s)
		}
		for _, h := range Hashes(ids) {
			if !strings.Contains(s, "'"+h+"'") {
				t.Errorf("hash %s missing in %s", h, s)
			}
		}
	}
	if !strings.Contains(st[2], "SHA256(anon_id)") || !strings.Contains(st[2], "SHA256(distinct_id)") {
		t.Errorf("aliases must match both columns: %s", st[2])
	}
	if got := hashIn("c", nil); got != "lower(hex(SHA256(c))) IN ('')" {
		t.Errorf("empty: %s", got)
	}
}

func TestSuppressed(t *testing.T) {
	tomb := Tombstones{{1, "u"}: 1000}
	for _, c := range []struct {
		k    Key
		ts   int64
		want bool
	}{
		{Key{1, "u"}, 999, true}, {Key{1, "u"}, 1000, true}, {Key{1, "u"}, 1001, false},
		{Key{2, "u"}, 10, false}, {Key{1, "v"}, 10, false},
	} {
		if got := tomb.Suppressed(c.k, c.ts); got != c.want {
			t.Errorf("Suppressed(%v, %d) = %v", c.k, c.ts, got)
		}
	}
	var none Tombstones
	if none.Suppressed(Key{1, "u"}, 1) {
		t.Error("nil tombstones suppress")
	}
}
