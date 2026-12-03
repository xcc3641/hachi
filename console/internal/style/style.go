// Package style is the console's design system in one place: the Coral
// 50–900 accent scale, Porcelain light & Graphite dark semantic color tokens,
// surfaces, status colors, chart palettes, type scale, spacing grid, and
// project stand-in tiles. Pages and widgets take colors exclusively from
// c.Theme() and from this package — never raw hex or RGBA values of their own.
package style

import (
	"hash/fnv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// ThemeMode selects light, dark, or system appearance.
type ThemeMode string

const (
	ThemeLight  ThemeMode = "light"
	ThemeDark   ThemeMode = "dark"
	ThemeSystem ThemeMode = "system"
)

// ParseThemeMode normalizes a persisted theme string; unknown or empty values
// fall back to ThemeLight.
func ParseThemeMode(s string) ThemeMode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(ThemeDark):
		return ThemeDark
	case string(ThemeSystem):
		return ThemeSystem
	default:
		return ThemeLight
	}
}

// Label is the Chinese display name of m.
func (m ThemeMode) Label() string {
	switch m {
	case ThemeDark:
		return "深色"
	case ThemeSystem:
		return "跟随系统"
	default:
		return "浅色"
	}
}

// Coral 50–900 accent scale (--coral-500 = #DC5B3E, warm terracotta coral).
// On white, Coral500 reaches 3.75:1 (AA large / UI controls), while body and
// small text on light backgrounds map to Coral600 / Coral700 (>= 5.6:1).
var (
	Coral50  = ui.Hex("#FFF4F1")
	Coral100 = ui.Hex("#FFE4DE")
	Coral200 = ui.Hex("#FEC9BD")
	Coral300 = ui.Hex("#FFA28C")
	Coral400 = ui.Hex("#EB7A60")
	Coral500 = ui.Hex("#DC5B3E")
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
	{"400", "#EB7A60", Coral400},
	{"500", "#DC5B3E", Coral500},
	{"600", "#B1432C", Coral600},
	{"700", "#8D2E1A", Coral700},
	{"800", "#6A1A08", Coral800},
	{"900", "#470A01", Coral900},
}

// Semantic tokens for Porcelain Light (default) and Graphite Dark.
var (
	// Porcelain Light surfaces & warm stone neutral ink.
	White          = ui.Hex("#FFFFFF")
	CanvasColor    = ui.Hex("#F5F4F0")
	SidebarBg      = ui.Hex("#EFECE6")
	Surface        = ui.Hex("#F2F0EB")
	SurfaceHover   = ui.Hex("#EAE7DF")
	SurfacePressed = ui.Hex("#E0DDD3")
	BorderColor    = ui.Hex("#DDD9CE")
	HairlineColor  = ui.Hex("#E7E4DC")
	SkeletonColor  = ui.Hex("#ECE9E2")
	CodeBg         = ui.Hex("#F4F2EC")
	TextPrimary    = ui.Hex("#181715")
	TextMuted      = ui.Hex("#6C6860")
	InverseBg      = ui.Hex("#1A1917")
	InverseText    = ui.Hex("#FAF9F7")
	InkDark        = ui.Hex("#181715")
	InkLight       = White

	// Sidebar neutral overrides (light).
	sidebarAccent         = ui.Hex("#5B574F")
	sidebarSurfaceHover   = ui.Hex("#E7E3DA")
	sidebarSurfacePressed = ui.Hex("#DDD9CE")

	// Graphite Dark surfaces & warm off-white ink.
	DarkCard           = ui.Hex("#1A1A1E")
	DarkCanvas         = ui.Hex("#111113")
	DarkSidebarBg      = ui.Hex("#151518")
	DarkSurface        = ui.Hex("#232328")
	DarkSurfaceHover   = ui.Hex("#2B2B32")
	DarkSurfacePressed = ui.Hex("#33333C")
	DarkBorder         = ui.Hex("#32323B")
	DarkHairline       = ui.Hex("#27272F")
	DarkSkeleton       = ui.Hex("#24242B")
	DarkCodeBg         = ui.Hex("#141417")
	DarkTextPrimary    = ui.Hex("#F2F1EC")
	DarkTextMuted      = ui.Hex("#9B9890")
	DarkInverseBg      = ui.Hex("#F2F1EC")
	DarkInverseText    = ui.Hex("#141416")

	// Sidebar neutral overrides (dark).
	darkSidebarAccent         = ui.Hex("#A19E96")
	darkSidebarSurfaceHover   = ui.Hex("#222228")
	darkSidebarSurfacePressed = ui.Hex("#2A2A32")

	// Accent semantic tokens mapped onto Coral 50–900 (light).
	Accent            = Coral500             // primary buttons, switches, active tabs, chart lead
	AccentHover       = Coral600             // hovered primary control
	AccentPressed     = Coral700             // pressed primary control
	AccentText        = White                // text / icons on solid Accent
	AccentSubtle      = Coral50              // quiet tinted fill (chips, active cells)
	AccentSubtleHover = Coral100             // hovered subtle coral surface
	AccentBorder      = Coral200             // soft border around coral-tinted chips
	AccentInk         = Coral600             // AA normal text on white (>= 5.6:1): links, small labels, checkmarks
	AccentInkStrong   = Coral700             // AA/AAA small text on AccentSubtle or white
	Link              = Coral600             // inline interactive links
	LinkHover         = Coral700             // hovered links
	Selection         = Coral500.Alpha(0.18) // selected text highlight
	Focus             = Coral500.Alpha(0.45) // keyboard focus ring
	ChartPrimary      = Coral500             // primary chart line / bar

	// Accent semantic tokens (dark).
	DarkAccent        = ui.Hex("#E87458")
	DarkAccentHover   = ui.Hex("#F0876E")
	DarkAccentPressed = ui.Hex("#D45A3E")
	DarkAccentInk     = ui.Hex("#F18D75")
	DarkAccentSubtle  = ui.RGBA(232, 116, 88, 0.16)
	DarkAccentBorder  = ui.RGBA(232, 116, 88, 0.34)

	// Status tokens (light): hue-separated from terracotta Coral, WCAG AA >= 4.5:1.
	Danger        = ui.Hex("#C41E45")
	DangerSubtle  = ui.Hex("#FDF2F5")
	Warning       = ui.Hex("#946200")
	WarningSubtle = ui.Hex("#FEF8E7")
	Success       = ui.Hex("#1B7A47")
	SuccessSubtle = ui.Hex("#ECF8F1")
	Info          = ui.Hex("#2B5CA3")
	InfoSubtle    = ui.Hex("#EFF5FC")
	MutedSubtle   = Surface

	// Status tokens (dark): high legibility on #1A1A1E (>= 5.0:1).
	DarkDanger        = ui.Hex("#F2688A")
	DarkDangerSubtle  = ui.RGBA(242, 104, 138, 0.16)
	DarkWarning       = ui.Hex("#EAB348")
	DarkWarningSubtle = ui.RGBA(234, 179, 72, 0.16)
	DarkSuccess       = ui.Hex("#47C785")
	DarkSuccessSubtle = ui.RGBA(71, 199, 133, 0.15)
	DarkInfo          = ui.Hex("#74A9F6")
	DarkInfoSubtle    = ui.RGBA(116, 169, 246, 0.16)
	DarkMutedSubtle   = DarkSurface

	// Elevation & overlays.
	ScrollbarColor     = ui.RGBA(24, 20, 14, 0.18)
	DarkScrollbarColor = ui.RGBA(255, 255, 255, 0.20)
	ShadowCard         = ui.RGBA(24, 20, 14, 0.04)
	DarkShadowCard     = ui.RGBA(0, 0, 0, 0.28)
	ShadowControl      = ui.RGBA(24, 20, 14, 0.04)
	ShadowPopover      = ui.RGBA(24, 20, 14, 0.13)
	DarkShadowPopover  = ui.RGBA(0, 0, 0, 0.45)
	ShadowTooltip      = ui.RGBA(24, 20, 14, 0.15)
	ShadowModal        = ui.RGBA(24, 20, 14, 0.22)
	DarkShadowModal    = ui.RGBA(0, 0, 0, 0.56)
	BackdropColor      = ui.RGBA(18, 16, 14, 0.34)
	DarkBackdropColor  = ui.RGBA(0, 0, 0, 0.58)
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

// DarkChartSeries are slightly lifted categorical colors for crisp legibility
// on dark card surfaces (#1A1A1E).
var DarkChartSeries = []ui.Color{
	DarkAccent,        // 0: coral
	ui.Hex("#6B8FF2"), // 1: cobalt
	ui.Hex("#2EC4B6"), // 2: teal
	ui.Hex("#A285F5"), // 3: violet
	ui.Hex("#E66A99"), // 4: berry
	ui.Hex("#55B1E6"), // 5: sky
	ui.Hex("#47C785"), // 6: emerald
	ui.Hex("#E3A93A"), // 7: ochre
}

// RetentionRamp is the 9-step sequential Coral ramp (low to high) for heat
// maps on light surfaces. Every step pairs with InkDark or InkLight at >= 4.5:1.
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

// DarkRetentionRamp is the 9-step sequential Coral ramp for dark heat maps,
// climbing from deep charcoal-clay to bright coral.
var DarkRetentionRamp = []ui.Color{
	ui.Hex("#231D1C"),
	ui.Hex("#33221E"),
	ui.Hex("#492922"),
	ui.Hex("#643227"),
	ui.Hex("#823C2D"),
	ui.Hex("#A34935"),
	ui.Hex("#C4583F"),
	ui.Hex("#DF6D51"),
	ui.Hex("#F0866B"),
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
	SizeTitle  float32 = 19
	SizeCard   float32 = 13.5
	SizeNumber float32 = 28
	SizeBody   float32 = 13
	SizeSmall  float32 = 12
	SizeTiny   float32 = 11
)

// Tabular figures, for numbers that line up and do not jump.
const Tnum = "tnum"

// Light is Porcelain Light: pure white elevated cards on a warm stone canvas,
// warm charcoal ink, restrained terracotta Coral accent, and crisp status hues.
func Light() *ui.Theme {
	t := ui.LightTheme()
	t.Dark = false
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

// Dark is Graphite Dark: calm dark-slate cards on deep charcoal canvas, warm
// off-white ink, lifted terracotta Coral, and accessible dark status hues.
func Dark() *ui.Theme {
	t := ui.DarkTheme()
	t.Dark = true
	t.Background = DarkCard
	t.Surface = DarkSurface
	t.SurfaceHover = DarkSurfaceHover
	t.SurfacePressed = DarkSurfacePressed
	t.Border = DarkBorder
	t.Text = DarkTextPrimary
	t.TextMuted = DarkTextMuted
	t.Accent = DarkAccent
	t.AccentHover = DarkAccentHover
	t.AccentPressed = DarkAccentPressed
	t.AccentText = White
	t.Danger = DarkDanger
	t.Warning = DarkWarning
	t.Success = DarkSuccess
	t.Selection = DarkAccent.Alpha(0.24)
	t.Focus = DarkAccent.Alpha(0.55)
	t.Inverse = DarkInverseBg
	t.InverseText = DarkInverseText
	t.Scrollbar = DarkScrollbarColor
	t.Radius = RadiusControl
	return t
}

// Sidebar is t tuned for the navigation rail: a softly recessed neutral surface
// and muted selection accent so Coral stays scarce on the content canvas.
func Sidebar(t *ui.Theme) *ui.Theme {
	s := *t
	if isDark(t) {
		s.Background = DarkSidebarBg
		s.Accent = darkSidebarAccent
		s.AccentText = White
		s.SurfaceHover = darkSidebarSurfaceHover
		s.SurfacePressed = darkSidebarSurfacePressed
		s.InactiveAccent = s.Accent
		return &s
	}
	s.Background = SidebarBg
	s.Accent = sidebarAccent
	s.AccentText = White
	s.SurfaceHover = sidebarSurfaceHover
	s.SurfacePressed = sidebarSurfacePressed
	s.InactiveAccent = s.Accent
	return &s
}

// Table is t tuned for virtual data tables: selected rows use a calm
// neutral surface highlight with primary ink instead of a full-width
// saturated coral bar, keeping status pills, meters, and muted metadata
// legible without visual clutter.
func Table(t *ui.Theme) *ui.Theme {
	s := *t
	if isDark(t) {
		s.Accent = DarkSurfacePressed
		s.InactiveAccent = DarkSurfaceHover
		s.AccentText = DarkTextPrimary
		return &s
	}
	s.Accent = SurfacePressed
	s.InactiveAccent = SurfaceHover
	s.AccentText = TextPrimary
	return &s
}

// PopoverTheme returns the main elevated theme matching t's polarity so
// popovers opened inside a recessed container (such as the sidebar) still
// render on a crisp floating card surface with the full accent palette.
func PopoverTheme(t *ui.Theme) *ui.Theme {
	if isDark(t) {
		return Dark()
	}
	return Light()
}

func isDark(t *ui.Theme) bool { return t != nil && t.Dark }

// Canvas is the page behind the cards.
func Canvas(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkCanvas
	}
	return CanvasColor
}

// SidebarCanvas is the softly recessed sidebar background.
func SidebarCanvas(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkSidebarBg
	}
	return SidebarBg
}

// Hairline is the border of cards and dividers between sections.
func Hairline(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkHairline
	}
	return HairlineColor
}

// Skeleton is the fill of a loading placeholder block.
func Skeleton(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkSkeleton
	}
	return SkeletonColor
}

// Code is the background of inline/block code and JSON containers.
func Code(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkCodeBg
	}
	return CodeBg
}

// AccentInkOf returns the accessible text accent for the active theme.
func AccentInkOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkAccentInk
	}
	return AccentInk
}

// AccentSubtleOf returns the subtle coral chip fill for the active theme.
func AccentSubtleOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkAccentSubtle
	}
	return AccentSubtle
}

// AccentBorderOf returns the subtle coral chip border for the active theme.
func AccentBorderOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkAccentBorder
	}
	return AccentBorder
}

// LinkOf returns the interactive link ink for the active theme.
func LinkOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkAccentInk
	}
	return Link
}

// DangerSubtleOf returns the quiet danger badge fill for the active theme.
func DangerSubtleOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkDangerSubtle
	}
	return DangerSubtle
}

// WarningSubtleOf returns the quiet warning badge fill for the active theme.
func WarningSubtleOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkWarningSubtle
	}
	return WarningSubtle
}

// SuccessSubtleOf returns the quiet success badge fill for the active theme.
func SuccessSubtleOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkSuccessSubtle
	}
	return SuccessSubtle
}

// InfoOf returns the accessible info ink for the active theme.
func InfoOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkInfo
	}
	return Info
}

// InfoSubtleOf returns the quiet info badge fill for the active theme.
func InfoSubtleOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkInfoSubtle
	}
	return InfoSubtle
}

// MutedSubtleOf returns the quiet neutral badge fill for the active theme.
func MutedSubtleOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkMutedSubtle
	}
	return MutedSubtle
}

// CardShadow returns the restrained resting shadow under cards.
func CardShadow(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkShadowCard
	}
	return ShadowCard
}

// PopoverShadow returns the drop shadow for popovers.
func PopoverShadow(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkShadowPopover
	}
	return ShadowPopover
}

// ModalShadow returns the drop shadow for modal dialogs.
func ModalShadow(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkShadowModal
	}
	return ShadowModal
}

// BackdropOf returns the modal scrim color for the active theme.
func BackdropOf(t *ui.Theme) ui.Color {
	if isDark(t) {
		return DarkBackdropColor
	}
	return BackdropColor
}

// Card styles e as a card: the card surface, a 1px hairline border, rounded
// corners, and a barely-there macOS resting elevation shadow.
func Card(t *ui.Theme, e ui.Element) ui.Element {
	return e.Background(t.Background).Radius(RadiusCard).Border(1, Hairline(t)).Shadow(0, 1, 3, 0, CardShadow(t))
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
