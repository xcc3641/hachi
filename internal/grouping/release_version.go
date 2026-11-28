// Ported from crashlite internal/storage/release_version.go @7ce0ebf (author: Hugo).

package grouping

import (
	"cmp"
	"strconv"
	"strings"
)

// ParsedRelease represents a parsed Sentry-style release string such as
// "com.acme.tide@1.5.0+24", "1.5.0+24", "v1.5.0-beta.1", or "1.5".
type ParsedRelease struct {
	Package    string
	Major      int
	Minor      int
	Patch      int
	Prerelease []string
	HasBuild   bool
	Build      string
}

// ReleasePackage extracts the package prefix before the last '@' in a release
// string (e.g. "com.acme.tide@1.5.0+24" -> "com.acme.tide"), or "" if none.
func ReleasePackage(raw string) string {
	raw = strings.TrimSpace(raw)
	if idx := strings.LastIndexByte(raw, '@'); idx > 0 {
		return raw[:idx]
	}
	return ""
}

// ParseReleaseVersion parses "[package@][v]major.minor[.patch][-prerelease][+build]".
// At least major.minor is required so plain strings like "v1" or hex SHAs
// return ok=false and fall back to timestamp ordering.
func ParseReleaseVersion(raw string) (ParsedRelease, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedRelease{}, false
	}

	var out ParsedRelease
	if idx := strings.LastIndexByte(s, '@'); idx >= 0 {
		if idx == 0 || idx == len(s)-1 {
			return ParsedRelease{}, false
		}
		out.Package = s[:idx]
		s = s[idx+1:]
	}

	if len(s) > 1 && (s[0] == 'v' || s[0] == 'V') && s[1] >= '0' && s[1] <= '9' {
		s = s[1:]
	}

	if plus := strings.IndexByte(s, '+'); plus >= 0 {
		build := s[plus+1:]
		if build == "" {
			return ParsedRelease{}, false
		}
		out.HasBuild = true
		out.Build = build
		s = s[:plus]
	}

	if dash := strings.IndexByte(s, '-'); dash >= 0 {
		pre := s[dash+1:]
		if pre == "" {
			return ParsedRelease{}, false
		}
		parts := strings.Split(pre, ".")
		for _, p := range parts {
			if p == "" {
				return ParsedRelease{}, false
			}
		}
		out.Prerelease = parts
		s = s[:dash]
	}

	core := strings.Split(s, ".")
	if len(core) != 2 && len(core) != 3 {
		return ParsedRelease{}, false
	}
	nums := make([]int, 3)
	for i, part := range core {
		if !isAllDigits(part) {
			return ParsedRelease{}, false
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return ParsedRelease{}, false
		}
		nums[i] = n
	}
	out.Major = nums[0]
	out.Minor = nums[1]
	out.Patch = nums[2]
	return out, true
}

// CompareReleaseVersions compares two release strings by semver and build number.
// Returns (cmp, true) where cmp is -1, 0, or 1 if the two releases can be
// ordered directly, or (0, false) if either fails to parse or they belong to
// different non-empty package prefixes (signaling callers to fall back to the
// releases table).
func CompareReleaseVersions(a, b string) (int, bool) {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return 0, false
	}
	if a == b {
		return 0, true
	}

	pa, okA := ParseReleaseVersion(a)
	pb, okB := ParseReleaseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	if pa.Package != "" && pb.Package != "" && pa.Package != pb.Package {
		return 0, false
	}

	if c := cmp.Or(
		cmp.Compare(pa.Major, pb.Major),
		cmp.Compare(pa.Minor, pb.Minor),
		cmp.Compare(pa.Patch, pb.Patch),
	); c != 0 {
		return c, true
	}

	if c := comparePrerelease(pa.Prerelease, pb.Prerelease); c != 0 {
		return c, true
	}

	return compareBuild(pa.HasBuild, pa.Build, pb.HasBuild, pb.Build), true
}

func comparePrerelease(a, b []string) int {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	// Release version has higher precedence than a pre-release version.
	if len(a) == 0 {
		return 1
	}
	if len(b) == 0 {
		return -1
	}
	n := min(len(a), len(b))
	for i := range n {
		if c := compareIdentifier(a[i], b[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}

func compareBuild(hasA bool, a string, hasB bool, b string) int {
	if !hasA && !hasB {
		return 0
	}
	if !hasA {
		return -1
	}
	if !hasB {
		return 1
	}
	partsA := strings.Split(a, ".")
	partsB := strings.Split(b, ".")
	n := min(len(partsA), len(partsB))
	for i := range n {
		if c := compareIdentifier(partsA[i], partsB[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(partsA), len(partsB))
}

func compareIdentifier(a, b string) int {
	numA := isAllDigits(a)
	numB := isAllDigits(b)
	switch {
	case numA && numB:
		return compareDigits(a, b)
	case numA:
		return -1
	case numB:
		return 1
	default:
		return cmp.Compare(a, b)
	}
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareDigits(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}
	return cmp.Compare(a, b)
}

// ParseRelease splits a Sentry release "<package>@<version>+<build>" into its
// three parts as text, for joining crash releases with analytics
// app_version / build (D17). It does not require semver: "deadbeef" is a
// version without package or build. ok is false for an empty release, an
// empty version ("pkg@", "@1.0") or an empty build ("1.0+").
func ParseRelease(s string) (pkg, version, build string, ok bool) {
	s = strings.TrimSpace(s)
	if idx := strings.LastIndexByte(s, '@'); idx >= 0 {
		if idx == 0 {
			return "", "", "", false
		}
		pkg, s = s[:idx], s[idx+1:]
	}
	if plus := strings.IndexByte(s, '+'); plus >= 0 {
		build = s[plus+1:]
		s = s[:plus]
		if build == "" {
			return "", "", "", false
		}
	}
	if s == "" {
		return "", "", "", false
	}
	return pkg, s, build, true
}
