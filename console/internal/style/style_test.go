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
	white := ui.Hex("#ffffff")
	for _, h := range avatarColors {
		if r := contrast(ui.Hex(h), white); r < 3 {
			t.Errorf("%s: contrast with white %.2f", h, r)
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
