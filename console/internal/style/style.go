// Package style is the console's design system in one place: the Coral
// 50–900 accent scale, light-theme semantic color tokens, surfaces, status
// colors, chart palettes, type scale, spacing grid, and project stand-in
// tiles. Pages and widgets take colors exclusively from c.Theme() and from
// this package — never raw hex or RGBA values of their own.
package style

import (
	"hash/fnv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// Coral 50–900 accent scale (--coral-500 = #E2664B, RGB 226 102 75,
// OKLCH 65.7% 0.161 34). On white, Coral500 reaches 3.4:1 (AA large / UI
// controls only), so body and small text on light backgrounds map to
// Coral600 / Coral700.
var (
	Coral50  = ui.Hex("#FFF4F1")
	Coral100 = ui.Hex("#FFE4DE")
	Coral200 = ui.Hex("#FEC9BD")
	Coral300 = ui.Hex("#FFA28C")
	Coral400 = ui.Hex("#EC7E65")
	Coral500 = ui.Hex("#E2664B")
	Coral600 = ui.Hex("#B1432C")
	Coral700 = ui.Hex("#8D2E1A")
	Coral800 = ui.Hex("#6A1A08")
	Coral900 = ui.Hex("#470A01")
)

// Swatch names one step of a scale for inspection and tests.
type Swatch struct {
	Name  string
	Hex   string
	Color ui.Color
}

// CoralScale lists the full Coral 50–900 ramp in order.
var CoralScale = []Swatch{
	{"50", "#FFF4F1", Coral50},
	{"100", "#FFE4DE", Coral100},
	{"200", "#FEC9BD", Coral200},
	{"300", "#FFA28C", Coral300},
	{"400", "#EC7E65", Coral400},
	{"500", "#E2664B", Coral500},
	{"600", "#B1432C", Coral600},
	{"700", "#8D2E1A", Coral700},
	{"800", "#6A1A08", Coral800},
	{"900", "#470A01", Coral900},
}

// Semantic tokens for the console's light theme.
var (
	// Surfaces & neutral ink.
	White          = ui.Hex("#FFFFFF")
	CanvasColor    = ui.Hex("#F7F7F8")
	Surface        = ui.Hex("#F1F1F3")
	SurfaceHover   = ui.Hex("#E9E9EC")
	SurfacePressed = ui.Hex("#E1E1E5")
	BorderColor    = ui.Hex("#E2E2E6")
	HairlineColor  = ui.Hex("#EAEAEF")
	SkeletonColor  = ui.Hex("#EFEFF2")
	CodeBg         = ui.Hex("#F4F4F6")
	TextPrimary    = ui.Hex("#18181B")
	TextMuted      = ui.Hex("#63636D")
	InverseBg      = ui.Hex("#18181B")
	InverseText    = ui.Hex("#FAFAFA")
	InkDark        = ui.Hex("#18181B")
	InkLight       = White

	// Sidebar neutral overrides (kept quiet so Coral stays scarce on the canvas).
	sidebarAccent         = ui.Hex("#5E5E68")
	sidebarSurfaceHover   = ui.Hex("#ECECEF")
	sidebarSurfacePressed = ui.Hex("#E4E4E9")

	// Accent semantic tokens mapped onto Coral 50–900.
	Accent            = Coral500            // primary buttons, switches, active tabs, chart lead
	AccentHover       = Coral600            // hovered primary control
	AccentPressed     = Coral700            // pressed primary control
	AccentText        = White               // text / icons on solid Accent
	AccentSubtle      = Coral50             // quiet tinted fill (chips, active cells)
	AccentSubtleHover = Coral100            // hovered subtle coral surface
	AccentBorder      = Coral200            // soft border around coral-tinted chips
	AccentInk         = Coral600            // AA normal text on white (5.66:1): links, small labels, checkmarks
	AccentInkStrong   = Coral700            // AA/AAA small text on AccentSubtle (7.6:1) or white (8.3:1)
	Link              = Coral600            // inline interactive links
	LinkHover         = Coral700            // hovered links
	Selection         = Coral500.Alpha(0.18) // selected text highlight
	Focus             = Coral500.Alpha(0.45) // keyboard focus ring
	ChartPrimary      = Coral500            // primary chart line / bar

	// Status tokens: hue-separated from warm terracotta Coral (#E2664B, ~11°),
	// each reaching WCAG AA (>= 4.5:1) on white and on its subtle badge fill.
	Danger        = ui.Hex("#C81E4B") // cool crimson-rose (~344°), clearly apart from Coral
	DangerSubtle  = ui.Hex("#FDF2F5")
	Warning       = ui.Hex("#9A6700") // deep ochre-gold (~40°), clearly apart from Coral
	WarningSubtle = ui.Hex("#FEF8E7")
	Success       = ui.Hex("#1F7F4C") // crisp emerald (~148°)
	SuccessSubtle = ui.Hex("#ECF8F1")
	Info          = ui.Hex("#2E5FA8") // quiet cobalt (~216°)
	InfoSubtle    = ui.Hex("#F0F5FC")
	MutedSubtle   = Surface

	// Elevation & overlays.
	ScrollbarColor = ui.RGBA(0, 0, 0, 0.20)
	ShadowControl  = ui.RGBA(0, 0, 0, 0.04)
	ShadowPopover  = ui.RGBA(0, 0, 0, 0.14)
	ShadowTooltip  = ui.RGBA(0, 0, 0, 0.16)
	ShadowModal    = ui.RGBA(0, 0, 0, 0.24)
	BackdropColor  = ui.RGBA(0, 0, 0, 0.36)
)

// ChartSeries are the 8 categorical chart colors in fixed order: Coral leads,
// followed by cobalt, teal, violet, berry, sky, emerald, and ochre — apart in
// hue and lightness (CVD-safe), green and crimson never adjacent.
var ChartSeries = []ui.Color{
	ChartPrimary,      // 0: coral
	ui.Hex("#3B63D6"), // 1: cobalt
	ui.Hex("#0F9488"), // 2: teal
	ui.Hex("#7C56E0"), // 3: violet
	ui.Hex("#C94277"), // 4: berry
	ui.Hex("#2589C9"), // 5: sky
	ui.Hex("#2E9656"), // 6: emerald
	ui.Hex("#B57B14"), // 7: ochre
}

// RetentionRamp is the 9-step sequential Coral ramp (low to high) for heat
// maps. Every step pairs with InkDark or InkLight at >= 4.5:1 WCAG AA.
var RetentionRamp = []ui.Color{
	Coral50,
	Coral100,
	Coral200,
	Coral300,
	Coral400,
	Coral500,
	Coral600,
	Coral700,
	Coral800,
}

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
	SizeNumber float32 = 28
	SizeBody   float32 = 13
	SizeSmall  float32 = 12
	SizeTiny   float32 = 11
)

// Tabular figures, for numbers that line up and do not jump.
const Tnum = "tnum"

// Light is the console's theme: white cards on a faint neutral canvas, zinc
// grays, Coral as the restrained accent, and hue-separated status colors.
func Light() *ui.Theme {
	t := ui.LightTheme()
	t.Background = White
	t.Surface = Surface
	t.SurfaceHover = SurfaceHover
	t.SurfacePressed = SurfacePressed
	t.Border = BorderColor
	t.Text = TextPrimary
	t.TextMuted = TextMuted
	t.Accent = Accent
	t.AccentHover = AccentHover
	t.AccentPressed = AccentPressed
	t.AccentText = AccentText
	t.Danger = Danger
	t.Warning = Warning
	t.Success = Success
	t.Selection = Selection
	t.Focus = Focus
	t.Inverse = InverseBg
	t.InverseText = InverseText
	t.Scrollbar = ScrollbarColor
	t.Radius = RadiusControl
	return t
}

// Sidebar is t for the sidebar: a quiet muted gray in place of the accent, so
// navigation stays calm and Coral remains reserved for primary content accents.
func Sidebar(t *ui.Theme) *ui.Theme {
	s := *t
	s.Background = CanvasColor
	s.Accent = sidebarAccent
	s.AccentText = White
	s.SurfaceHover = sidebarSurfaceHover
	s.SurfacePressed = sidebarSurfacePressed
	s.InactiveAccent = s.Accent
	return &s
}

// Canvas is the page behind the cards (and the sidebar's background).
func Canvas(_ *ui.Theme) ui.Color { return CanvasColor }

// Hairline is the border of cards and the lines between parts: softer than
// controls' Border.
func Hairline(_ *ui.Theme) ui.Color { return HairlineColor }

// Skeleton is the fill of a loading placeholder block.
func Skeleton(_ *ui.Theme) ui.Color { return SkeletonColor }

// Card styles e as a card: the card color, a hairline and round corners.
func Card(t *ui.Theme, e ui.Element) ui.Element {
	return e.Background(t.Background).Radius(RadiusCard).Border(1, HairlineColor)
}

// avatarColors are the tiles of projects without an icon: mid tones that
// carry white letters (>= 3:1), apart in hue.
var avatarColors = []ui.Color{
	Coral500,          // coral
	ui.Hex("#3B63D6"), // cobalt
	ui.Hex("#0F9488"), // teal
	ui.Hex("#7C56E0"), // violet
	ui.Hex("#C94277"), // berry
	ui.Hex("#2589C9"), // sky
	ui.Hex("#2E9656"), // emerald
	Coral700,          // deep coral
	ui.Hex("#5B5CE6"), // iris
	ui.Hex("#A16207"), // ochre
}

// AvatarColor is the tile color of a project without an icon, stable for
// its slug.
func AvatarColor(slug string) ui.Color {
	return avatarColors[AvatarIndex(slug)]
}

// IdenticonColors is the restrained mid-tone palette used for deterministic
// user identicons. Every color stays legible on both light surfaces (Surface)
// and dark surfaces (#27272A) without harsh neon saturation.
var IdenticonColors = []ui.Color{
	ui.Hex("#D95C42"), // warm coral
	ui.Hex("#4971E0"), // cobalt
	ui.Hex("#0F9488"), // teal
	ui.Hex("#7C56E0"), // violet
	ui.Hex("#C94277"), // berry
	ui.Hex("#2589C9"), // sky
	ui.Hex("#2E9656"), // emerald
	ui.Hex("#B57B14"), // ochre
	ui.Hex("#6366F1"), // iris
	ui.Hex("#C76A2B"), // terracotta
	ui.Hex("#62738B"), // slate
	ui.Hex("#9662A3"), // plum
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
