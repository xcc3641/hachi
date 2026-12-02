package style

import (
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestInitial(t *testing.T) {
	for _, c := range []struct{ name, slug, want string }{
		{"Clipapp", "clipapp", "C"},
		{"小样卡片", "greetcards", "小"},
		{"", "neon-scan", "N"},
		{"  -yak", "yak", "Y"},
		{"", "", "?"},
		{"—", "9lives", "9"},
		{"", "_x", "X"},
	} {
		if got := Initial(c.name, c.slug); got != c.want {
			t.Errorf("Initial(%q, %q) = %q, want %q", c.name, c.slug, got, c.want)
		}
	}
	if !IsWide("小") || IsWide("C") {
		t.Error("IsWide")
	}
}

func TestAvatarIndexIsStableAndSpread(t *testing.T) {
	// Fixed values: a change would recolor every project tile.
	if AvatarIndex("clipapp") != AvatarIndex("ClipApp") {
		t.Error("case changes the color")
	}
	seen := map[int]bool{}
	for _, s := range []string{"clipapp", "yak", "notepad", "ivory", "greetcards", "hachi-self",
		"lumina", "neon-scan", "acmesite", "notebook", "statuspage", "logo-forge"} {
		i := AvatarIndex(s)
		if i < 0 || i >= len(avatarColors) {
			t.Fatalf("%s: index %d", s, i)
		}
		if i != AvatarIndex(s) {
			t.Fatalf("%s: not stable", s)
		}
		seen[i] = true
	}
	if len(seen) < 5 {
		t.Errorf("12 slugs fall on %d colors", len(seen))
	}
}

// White letters stay readable on every tile.
func TestAvatarColorsCarryWhite(t *testing.T) {
	for i, col := range avatarColors {
		if r := contrast(col, White); r < 3 {
			t.Errorf("avatarColors[%d]: contrast with white %.2f", i, r)
		}
	}
}

// Identicon colors remain clearly legible on both light and dark avatar backgrounds.
func TestIdenticonColorsContrast(t *testing.T) {
	darkSurface := ui.Hex("#27272A")
	for i, col := range IdenticonColors {
		if r := contrast(col, Surface); r < 3.0 {
			t.Errorf("IdenticonColors[%d]: contrast on light Surface %.2f < 3.0", i, r)
		}
		if r := contrast(col, darkSurface); r < 3.0 {
			t.Errorf("IdenticonColors[%d]: contrast on dark surface %.2f < 3.0", i, r)
		}
	}
}

// Semantic text and badge tokens meet WCAG AA (>= 4.5:1) on their surfaces.
func TestSemanticTokenContrast(t *testing.T) {
	pairs := []struct {
		name   string
		fg, bg ui.Color
		min    float64
	}{
		{"TextPrimary on White", TextPrimary, White, 12.0},
		{"TextMuted on White", TextMuted, White, 4.5},
		{"TextMuted on Canvas", TextMuted, CanvasColor, 4.5},
		{"TextMuted on Surface", TextMuted, Surface, 4.5},
		{"AccentInk on White", AccentInk, White, 4.5},
		{"AccentInkStrong on AccentSubtle", AccentInkStrong, AccentSubtle, 4.5},
		{"Link on White", Link, White, 4.5},
		{"Danger on White", Danger, White, 4.5},
		{"Danger on DangerSubtle", Danger, DangerSubtle, 4.5},
		{"Warning on White", Warning, White, 4.5},
		{"Warning on WarningSubtle", Warning, WarningSubtle, 4.5},
		{"Success on White", Success, White, 4.5},
		{"Success on SuccessSubtle", Success, SuccessSubtle, 4.5},
		{"Info on White", Info, White, 4.5},
		{"Info on InfoSubtle", Info, InfoSubtle, 4.5},
		{"Accent (Coral500) UI contrast on White", Accent, White, 3.0},
	}
	for _, p := range pairs {
		if got := contrast(p.fg, p.bg); got < p.min {
			t.Errorf("%s: contrast %.2f < %.1f", p.name, got, p.min)
		}
	}
}

func contrast(a, b ui.Color) float64 {
	lum := func(c ui.Color) float64 {
		lin := func(v uint8) float64 {
			x := float64(v) / 255
			if x <= 0.04045 {
				return x / 12.92
			}
			return math.Pow((x+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
	}
	la, lb := lum(a), lum(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}
