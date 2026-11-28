package grouping_test

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/xcc3641/hachi/internal/grouping"
)

func TestParseRelease(t *testing.T) {
	tests := []struct {
		in                  string
		pkg, version, build string
		ok                  bool
	}{
		{"com.acme.tide@1.5.1+27", "com.acme.tide", "1.5.1", "27", true},
		{" com.acme.tide@1.5.1+27 ", "com.acme.tide", "1.5.1", "27", true},
		{"com.acme.canvas@4.2.1", "com.acme.canvas", "4.2.1", "", true},
		{"1.5.0+24", "", "1.5.0", "24", true},
		{"v1.5", "", "v1.5", "", true},
		{"deadbeef", "", "deadbeef", "", true},
		{"@org/web@1.2.3+5", "@org/web", "1.2.3", "5", true},
		{"1.0+build.7+x", "", "1.0", "build.7+x", true},
		{"", "", "", "", false},
		{"@1.5.0", "", "", "", false},
		{"com.acme.tide@", "", "", "", false},
		{"2.7.0+", "", "", "", false},
		{"pkg@+1", "", "", "", false},
	}
	for _, tc := range tests {
		pkg, v, b, ok := grouping.ParseRelease(tc.in)
		if pkg != tc.pkg || v != tc.version || b != tc.build || ok != tc.ok {
			t.Errorf("ParseRelease(%q) = %q, %q, %q, %v", tc.in, pkg, v, b, ok)
		}
	}
}

func randomRelease(r *rand.Rand) string {
	pkgs := []string{"", "com.a@", "com.b@"}
	s := pkgs[r.IntN(len(pkgs))]
	if r.IntN(10) == 0 {
		return s + []string{"deadbeef", "v1", "1.2.3.4"}[r.IntN(3)]
	}
	if r.IntN(4) == 0 {
		s += "v"
	}
	s += fmt.Sprintf("%d.%d", r.IntN(3), r.IntN(3))
	if r.IntN(2) == 0 {
		s += fmt.Sprintf(".%d", r.IntN(3))
	}
	if r.IntN(3) == 0 {
		s += "-" + []string{"alpha", "beta.1", "rc.2", "rc.10", "1"}[r.IntN(5)]
	}
	if r.IntN(2) == 0 {
		s += "+" + []string{"0", "9", "10", "139", "a", "1.2"}[r.IntN(6)]
	}
	return s
}

// Antisymmetry and transitivity wherever the comparison is defined.
func TestCompareReleaseVersionsOrderProperties(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	for range 50000 {
		a, b, c := randomRelease(r), randomRelease(r), randomRelease(r)
		ab, okAB := grouping.CompareReleaseVersions(a, b)
		ba, okBA := grouping.CompareReleaseVersions(b, a)
		if okAB != okBA || (okAB && ab != -ba) {
			t.Fatalf("antisymmetry: %q vs %q = %d/%v, reverse %d/%v", a, b, ab, okAB, ba, okBA)
		}
		if aa, ok := grouping.CompareReleaseVersions(a, a); a != "" && (!ok || aa != 0) {
			t.Fatalf("reflexivity: %q", a)
		}
		bc, okBC := grouping.CompareReleaseVersions(b, c)
		ac, okAC := grouping.CompareReleaseVersions(a, c)
		if okAB && okBC && okAC {
			if ab <= 0 && bc <= 0 && ac > 0 {
				t.Fatalf("transitivity: %q <= %q <= %q but %q > %q", a, b, c, a, c)
			}
			if ab == 0 && bc == 0 && ac != 0 {
				t.Fatalf("equality transitivity: %q %q %q", a, b, c)
			}
		}
	}
}
