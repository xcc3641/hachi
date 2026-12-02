package kit

import (
	"testing"

	"github.com/xcc3641/hachi/console/internal/style"
)

func TestPlatformLabelAndIcon(t *testing.T) {
	cases := []struct {
		raw       string
		wantLabel string
		wantIcon  *anySVG
		wantKnown bool
	}{
		{"ios", "iOS", &anySVG{brandIcons["apple"]}, true},
		{"iOS", "iOS", &anySVG{brandIcons["apple"]}, true},
		{"  IOS  ", "iOS", &anySVG{brandIcons["apple"]}, true},
		{"iphone os", "iOS", &anySVG{brandIcons["apple"]}, true},
		{"ipados", "iPadOS", &anySVG{brandIcons["apple"]}, true},
		{"android", "Android", &anySVG{brandIcons["android"]}, true},
		{"ANDROID", "Android", &anySVG{brandIcons["android"]}, true},
		{"macos", "macOS", &anySVG{brandIcons["apple"]}, true},
		{"Mac OS X", "macOS", &anySVG{brandIcons["apple"]}, true},
		{"darwin", "macOS", &anySVG{brandIcons["apple"]}, true},
		{"web", "Web", &anySVG{IconGlobe}, true},
		{"Web", "Web", &anySVG{IconGlobe}, true},
		{"flutter", "Flutter", &anySVG{brandIcons["flutter"]}, true},
		{"dart", "Dart", &anySVG{brandIcons["dart"]}, true},
		{"windows", "Windows", &anySVG{brandIcons["windows"]}, true},
		{"linux", "Linux", &anySVG{brandIcons["linux"]}, true},
		{"chromeos", "ChromeOS", &anySVG{brandIcons["chrome"]}, true},
		{"cocoa", "Cocoa", &anySVG{brandIcons["apple"]}, true},
		{"javascript", "JavaScript", &anySVG{IconGlobe}, true},
		{"go", "Go", &anySVG{IconServer}, true},
		{"node", "Node.js", &anySVG{IconServer}, true},
		// Unknown values stay verbatim and use the generic fallback icon.
		{"other", "other", &anySVG{IconMonitor}, false},
		{"Fuchsia", "Fuchsia", &anySVG{IconMonitor}, false},
		{"  custom-sdk  ", "custom-sdk", &anySVG{IconMonitor}, false},
		{"", "", &anySVG{IconMonitor}, false},
	}

	for _, tc := range cases {
		got := LookupPlatform(tc.raw)
		if got.Label != tc.wantLabel {
			t.Errorf("LookupPlatform(%q).Label = %q, want %q", tc.raw, got.Label, tc.wantLabel)
		}
		if got.Known != tc.wantKnown {
			t.Errorf("LookupPlatform(%q).Known = %v, want %v", tc.raw, got.Known, tc.wantKnown)
		}
		if got.Icon == nil {
			t.Fatalf("LookupPlatform(%q).Icon = nil", tc.raw)
		}
		if got.Icon != tc.wantIcon.svg {
			t.Errorf("LookupPlatform(%q).Icon did not match expected icon", tc.raw)
		}
		if PlatformLabel(tc.raw) != tc.wantLabel {
			t.Errorf("PlatformLabel(%q) = %q, want %q", tc.raw, PlatformLabel(tc.raw), tc.wantLabel)
		}
		if PlatformIcon(tc.raw) != tc.wantIcon.svg {
			t.Errorf("PlatformIcon(%q) did not match expected icon", tc.raw)
		}
	}
}

type anySVG struct{ svg any }

func TestPlatformIconsDistinctForMajorPlatforms(t *testing.T) {
	major := []string{"ios", "android", "web", "flutter", "dart", "windows", "linux", "other"}
	seen := map[any]string{}
	for _, p := range major {
		ic := PlatformIcon(p)
		if ic == nil {
			t.Fatalf("PlatformIcon(%q) = nil", p)
		}
		if prev, dup := seen[ic]; dup {
			t.Errorf("PlatformIcon(%q) shares icon with %q", p, prev)
		}
		seen[ic] = p
	}
}

func TestPlatformBreakdownLabel(t *testing.T) {
	cases := []struct {
		raw, want string
	}{
		{"ios", "iOS"},
		{"android", "Android"},
		{"web", "Web"},
		{"macos", "macOS"},
		{"other", "other"},
		{"$other", "其他"},
		{"其他", "其他"},
		{"", "（未设置）"},
		{"$not_set", "（未设置）"},
		{"(not set)", "（未设置）"},
		{"（未设置）", "（未设置）"},
	}
	for _, tc := range cases {
		if got := PlatformBreakdownLabel(tc.raw); got != tc.want {
			t.Errorf("PlatformBreakdownLabel(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestPlatformColorDistinctAndStable(t *testing.T) {
	muted := style.TextMuted
	// Major platforms must all have distinct, fixed colors (especially iOS vs Android vs Web).
	major := []string{"ios", "android", "web", "macos", "windows", "linux", "flutter"}
	seen := map[any]string{}
	for _, p := range major {
		col := PlatformColor(p, muted)
		if col.A == 0 || col == muted {
			t.Fatalf("PlatformColor(%q) = %v, want non-muted color", p, col)
		}
		if prev, dup := seen[col]; dup {
			t.Errorf("PlatformColor(%q) collides with %q (%v)", p, prev, col)
		}
		seen[col] = p
	}
	// Case / alias variants resolve to the exact same color as their canonical label.
	if PlatformColor("iOS", muted) != PlatformColor("ios", muted) ||
		PlatformColor("iphoneos", muted) != PlatformColor("ios", muted) {
		t.Errorf("iOS aliases produced different colors")
	}
	if PlatformColor("Android", muted) != PlatformColor("android", muted) {
		t.Errorf("Android aliases produced different colors")
	}
	if PlatformColor("Web", muted) != PlatformColor("web", muted) {
		t.Errorf("Web aliases produced different colors")
	}
	// Unknown platforms stay deterministic and never collide with iOS / Web / Android.
	u1 := PlatformColor("Fuchsia", muted)
	if u1 != PlatformColor("fuchsia", muted) {
		t.Errorf("unknown platform color not case-stable")
	}
	for _, primary := range []string{"ios", "web", "android"} {
		if u1 == PlatformColor(primary, muted) {
			t.Errorf("unknown platform color collided with primary %q", primary)
		}
	}
	// Special / empty breakdown values resolve to muted.
	for _, special := range []string{"", "$other", "其他", "$not_set", "（未设置）"} {
		if got := PlatformColor(special, muted); got != muted {
			t.Errorf("PlatformColor(%q) = %v, want muted", special, got)
		}
	}
}
