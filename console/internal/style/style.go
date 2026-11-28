// Package style is the console's look in one place: the light and dark
// themes, the few colors the themes have no field for (the canvas behind
// the cards, the sidebar's), the type scale, and the stand-in icon of a
// project that has none. Pages take colors from c.Theme() and from here,
// never hex of their own.
package style

import (
	"hash/fnv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// Brand is hachi's orange, the color of the logo.
var Brand = ui.Hex("#E8692E")

// The 8 pt grid: gaps and paddings are these.
const (
	S1 float32 = 4
	S2 float32 = 8
	S3 float32 = 12
	S4 float32 = 16
	S5 float32 = 20
	S6 float32 = 24
	S8 float32 = 32
)

// Radii: cards, and controls and chips.
const (
	RadiusCard    float32 = 12
	RadiusControl float32 = 8
	RadiusChip    float32 = 6
)

// The type scale: page titles, card titles, big numbers, body, small.
const (
	SizeTitle  float32 = 18
	SizeCard   float32 = 13
	SizeNumber float32 = 26
	SizeBody   float32 = 13
	SizeSmall  float32 = 12
	SizeTiny   float32 = 11
)

// Tabular figures, for numbers that line up and do not jump.
const Tnum = "tnum"

// Light is the light theme: white cards on a faint gray canvas, zinc
// grays, the brand orange as the accent.
func Light() *ui.Theme {
	t := ui.LightTheme()
	t.Background = ui.Hex("#ffffff")
	t.Surface = ui.Hex("#f1f1f3")
	t.SurfaceHover = ui.Hex("#e9e9ec")
	t.SurfacePressed = ui.Hex("#e1e1e5")
	t.Border = ui.Hex("#e3e3e7")
	t.Text = ui.Hex("#18181b")
	t.TextMuted = ui.Hex("#6f6f78")
	t.Accent = Brand
	t.AccentHover = ui.Hex("#db5c22")
	t.AccentPressed = ui.Hex("#c4511d")
	t.AccentText = ui.Hex("#ffffff")
	t.Danger = ui.Hex("#e5484d")
	t.Warning = ui.Hex("#c98a0b")
	t.Success = ui.Hex("#2f9e64")
	t.Selection = ui.RGBA(232, 105, 46, 0.22)
	t.Focus = ui.RGBA(232, 105, 46, 0.5)
	t.Inverse = ui.Hex("#18181b")
	t.InverseText = ui.Hex("#fafafa")
	t.Scrollbar = ui.RGBA(0, 0, 0, 0.22)
	t.Radius = RadiusControl
	return t
}

// Dark is the dark theme: near-black canvas, raised cards a step lighter.
func Dark() *ui.Theme {
	t := ui.DarkTheme()
	t.Background = ui.Hex("#161618")
	t.Surface = ui.Hex("#1f1f23")
	t.SurfaceHover = ui.Hex("#27272c")
	t.SurfacePressed = ui.Hex("#303036")
	t.Border = ui.Hex("#2c2c31")
	t.Text = ui.Hex("#ececef")
	t.TextMuted = ui.Hex("#8e8e99")
	t.Accent = ui.Hex("#ee7639")
	t.AccentHover = ui.Hex("#f28a52")
	t.AccentPressed = ui.Hex("#d9632b")
	t.AccentText = ui.Hex("#ffffff")
	t.Danger = ui.Hex("#ef5f63")
	t.Warning = ui.Hex("#e0a634")
	t.Success = ui.Hex("#3fb877")
	t.Selection = ui.RGBA(238, 118, 57, 0.35)
	t.Focus = ui.RGBA(238, 118, 57, 0.6)
	t.Inverse = ui.Hex("#ececef")
	t.InverseText = ui.Hex("#161618")
	t.Scrollbar = ui.RGBA(255, 255, 255, 0.25)
	t.Radius = RadiusControl
	return t
}

// For is the theme of an appearance: dark or light.
func For(dark bool) *ui.Theme {
	if dark {
		return Dark()
	}
	return Light()
}

// Sidebar is t for the sidebar: a muted gray in place of the accent, so
// its icons are quiet and the page chosen is a gray pill, not an orange
// one.
func Sidebar(t *ui.Theme) *ui.Theme {
	s := *t
	s.Background = Canvas(t)
	if t.Dark {
		s.Accent = ui.Hex("#8e8e99")
		s.AccentText = ui.Hex("#161618")
		s.SurfaceHover = ui.Hex("#1c1c20")
		s.SurfacePressed = ui.Hex("#242429")
	} else {
		s.Accent = ui.Hex("#6f6f78")
		s.AccentText = ui.Hex("#ffffff")
		s.SurfaceHover = ui.Hex("#ececef")
		s.SurfacePressed = ui.Hex("#e6e6ea")
	}
	s.InactiveAccent = s.Accent
	return &s
}

// Canvas is the page behind the cards (and the sidebar's color).
func Canvas(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#0e0e10")
	}
	return ui.Hex("#f7f7f8")
}

// Hairline is the border of cards and the lines between parts: softer
// than the controls' Border.
func Hairline(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#232327")
	}
	return ui.Hex("#eaeaed")
}

// Skeleton is the fill of a loading placeholder block.
func Skeleton(t *ui.Theme) ui.Color {
	if t.Dark {
		return ui.Hex("#222226")
	}
	return ui.Hex("#efeff2")
}

// Card styles e as a card: the card color, a hairline and round corners.
func Card(t *ui.Theme, e ui.Element) ui.Element {
	return e.Background(t.Background).Radius(RadiusCard).Border(1, Hairline(t))
}

// avatarColors are the tiles of projects without an icon: mid tones that
// carry white letters (≥ 3:1), apart in hue.
var avatarColors = []string{
	"#e8692e", // brand
	"#4f6bed", // indigo
	"#0f9488", // teal
	"#8b5cf6", // violet
	"#d9467a", // pink
	"#2f8fd0", // sky
	"#3f9a52", // green
	"#c2410c", // rust
	"#6366f1", // iris
	"#b45309", // amber
}

// AvatarColor is the tile color of a project without an icon, stable for
// its slug.
func AvatarColor(slug string) ui.Color {
	return ui.Hex(avatarColors[AvatarIndex(slug)])
}

// AvatarIndex picks one of the tile colors for slug: an FNV-1a hash, so
// a slug keeps its color across runs and machines.
func AvatarIndex(slug string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(slug)))
	return int(h.Sum32() % uint32(len(avatarColors)))
}

// Initial is the letter on a project's tile: the first letter or digit of
// its name (else of its slug), upper-cased; a CJK name gives its first
// character.
func Initial(name, slug string) string {
	for _, s := range []string{name, slug} {
		for _, r := range s {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return strings.ToUpper(string(r))
			}
		}
	}
	return "?"
}

// IsWide reports whether an initial is a wide (CJK) character, which is
// set a little smaller to fit the tile.
func IsWide(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}
