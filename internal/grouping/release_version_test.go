// Ported from crashlite internal/storage/release_version_test.go @7ce0ebf (author: Hugo).
// testify replaced by the standard library; cases unchanged.

package grouping_test

import (
	"testing"

	"github.com/xcc3641/hachi/internal/grouping"
)

func TestCompareReleaseVersions(t *testing.T) {
	tests := []struct {
		name string
		a    string
		b    string
		want int
		ok   bool
	}{
		// Equal
		{name: "exact match with package and build", a: "com.acme.tide@1.5.0+24", b: "com.acme.tide@1.5.0+24", want: 0, ok: true},
		{name: "exact match without build", a: "com.acme.tide@1.5.0", b: "com.acme.tide@1.5.0", want: 0, ok: true},
		{name: "with and without v prefix", a: "v1.5.0", b: "1.5.0", want: 0, ok: true},
		{name: "two-part equals zero patch", a: "1.5", b: "1.5.0", want: 0, ok: true},
		{name: "same version with and without package prefix", a: "com.acme.tide@1.5.0+24", b: "1.5.0+24", want: 0, ok: true},
		{name: "identical unparseable strings are equal", a: "deadbeef", b: "deadbeef", want: 0, ok: true},

		// Older / newer by semver
		{name: "older minor", a: "com.acme.tide@1.4.1+22", b: "com.acme.tide@1.5.0+24", want: -1, ok: true},
		{name: "newer minor", a: "com.acme.tide@1.5.0+24", b: "com.acme.tide@1.4.1+22", want: 1, ok: true},
		{name: "older minor with larger build still older", a: "com.acme.tide@1.4.1+999", b: "com.acme.tide@1.5.0+1", want: -1, ok: true},
		{name: "major bump", a: "com.acme.canvas@4.2.0+5", b: "com.acme.canvas@5.0.0+1", want: -1, ok: true},
		{name: "patch numeric ordering not lexicographical", a: "1.2.9", b: "1.2.10", want: -1, ok: true},

		// Build number comparisons
		{name: "older build same semver", a: "com.acme.tide@1.5.0+23", b: "com.acme.tide@1.5.0+24", want: -1, ok: true},
		{name: "newer build same semver", a: "com.acme.tide@1.5.0+25", b: "com.acme.tide@1.5.0+24", want: 1, ok: true},
		{name: "numeric build comparison 9 vs 10", a: "com.acme.tide@1.5.0+9", b: "com.acme.tide@1.5.0+10", want: -1, ok: true},
		{name: "with build is newer than without build", a: "com.acme.tide@1.5.0+24", b: "com.acme.tide@1.5.0", want: 1, ok: true},
		{name: "without build is older than with build", a: "com.acme.tide@1.5.0", b: "com.acme.tide@1.5.0+24", want: -1, ok: true},
		{name: "build zero is newer than no build", a: "com.acme.gallery@1.2.1+0", b: "com.acme.gallery@1.2.1", want: 1, ok: true},
		{name: "older semver without build vs newer with build", a: "com.acme.tide@1.4.1", b: "com.acme.tide@1.5.0+24", want: -1, ok: true},
		{name: "scoped npm package", a: "@org/web@1.2.3+5", b: "@org/web@1.2.3+12", want: -1, ok: true},

		// Pre-release comparisons
		{name: "prerelease older than release", a: "com.acme.tide@1.5.0-beta.1+335", b: "com.acme.tide@1.5.0+24", want: -1, ok: true},
		{name: "prerelease ordering", a: "1.5.0-alpha.1", b: "1.5.0-beta.1", want: -1, ok: true},
		{name: "prerelease numeric ordering", a: "1.5.0-rc.2", b: "1.5.0-rc.10", want: -1, ok: true},

		// Malformed / unparseable / mismatched packages -> fallback
		{name: "empty strings", a: "", b: "1.5.0", want: 0, ok: false},
		{name: "git sha vs semver", a: "a1b2c3d", b: "1.5.0", want: 0, ok: false},
		{name: "two different git shas", a: "a1b2c3d", b: "e4f5a6b", want: 0, ok: false},
		{name: "single number v1 vs v2", a: "v1", b: "v2", want: 0, ok: false},
		{name: "trailing plus", a: "2.7.0+", b: "1.5.0+1", want: 0, ok: false},
		{name: "four-part version", a: "1.2.3.4", b: "1.2.3.5", want: 0, ok: false},
		{name: "leading at sign", a: "@1.5.0", b: "1.5.0", want: 0, ok: false},
		{name: "different packages fall back", a: "com.example.clipapp@0.9.2+9", b: "com.acme.tide@1.4.1+22", want: 0, ok: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := grouping.CompareReleaseVersions(tc.a, tc.b)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("CompareReleaseVersions(%q, %q) = %d, %v; want %d, %v", tc.a, tc.b, got, ok, tc.want, tc.ok)
			}
		})
	}
}
