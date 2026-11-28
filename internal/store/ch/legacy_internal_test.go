package ch

import "testing"

// Every accepted checksum belongs to an embedded migration and is not its
// current checksum; matches takes both.
func TestAcceptedChecksums(t *testing.T) {
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Migration{}
	for _, m := range ms {
		byName[m.Name] = m
	}
	for name, sums := range acceptedChecksums {
		m, ok := byName[name]
		if !ok {
			t.Errorf("%s: no such migration", name)
			continue
		}
		for _, s := range sums {
			if len(s) != 64 || s == m.Checksum || !m.matches(s) {
				t.Errorf("%s: accepted %s (current %s)", name, s, m.Checksum)
			}
		}
		if !m.matches(m.Checksum) || m.matches("0000") {
			t.Errorf("%s: matches", name)
		}
	}
}
