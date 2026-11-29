package kit

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/pkg/api"
)

// Icon sizing tiers (24-unit viewBox, unified 1.75 stroke width):
//   - IconSM (14): inline status, StatCard titles, platform/source markers, chevrons
//   - IconMD (16): sidebar navigation, chart/card titles, toolbar buttons
//   - IconLG (20): compact card empty states
//   - IconXL (24): full-page empty and error states
const (
	IconSM float32 = 14
	IconMD float32 = 16
	IconLG float32 = 20
	IconXL float32 = 24
)

// icon makes a Lucide line icon on a 24-unit box from official SVG
// shapes, stroked in currentColor with one stroke width (1.75) and
// round caps/joins so every icon in the console reads as one family.
func icon(body string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
}

// starPath is Lucide v1.83.0 "star".
const starPath = `<path d="M11.525 2.295a.53.53 0 0 1 .95 0l2.31 4.679a2.123 2.123 0 0 0 1.595 1.16l5.166.756a.53.53 0 0 1 .294.904l-3.736 3.638a2.123 2.123 0 0 0-.611 1.878l.882 5.14a.53.53 0 0 1-.771.56l-4.618-2.428a2.122 2.122 0 0 0-1.973 0L6.396 21.01a.53.53 0 0 1-.77-.56l.881-5.139a2.122 2.122 0 0 0-.611-1.879L2.16 9.795a.53.53 0 0 1 .294-.906l5.165-.755a2.122 2.122 0 0 0 1.597-1.16z"/>`

// All console icons come from Lucide Icons v1.83.0 (ISC License,
// https://lucide.dev; see THIRD_PARTY.md and NOTICE).
var (
	// Navigation & toolbar
	IconHome              = icon(`<path d="M15 21v-8a1 1 0 0 0-1-1h-4a1 1 0 0 0-1 1v8"/><path d="M3 10a2 2 0 0 1 .709-1.528l7-6a2 2 0 0 1 2.582 0l7 6A2 2 0 0 1 21 10v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`)
	IconOverview          = icon(`<rect width="7" height="7" x="3" y="3" rx="1"/><rect width="7" height="7" x="14" y="3" rx="1"/><rect width="7" height="7" x="14" y="14" rx="1"/><rect width="7" height="7" x="3" y="14" rx="1"/>`)
	IconTrends            = icon(`<path d="M16 7h6v6"/><path d="m22 7-8.5 8.5-5-5L2 17"/>`)
	IconFunnel            = icon(`<path d="M10 20a1 1 0 0 0 .553.895l2 1A1 1 0 0 0 14 21v-7a2 2 0 0 1 .517-1.341L21.74 4.67A1 1 0 0 0 21 3H3a1 1 0 0 0-.742 1.67l7.225 7.989A2 2 0 0 1 10 14z"/>`)
	IconRetention         = icon(`<rect width="18" height="18" x="3" y="3" rx="2"/><path d="M3 9h18"/><path d="M3 15h18"/><path d="M9 3v18"/><path d="M15 3v18"/>`)
	IconEvents            = icon(`<path d="M3 5h.01"/><path d="M3 12h.01"/><path d="M3 19h.01"/><path d="M8 5h13"/><path d="M8 12h13"/><path d="M8 19h13"/>`)
	IconUsers             = icon(`<path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><path d="M16 3.128a4 4 0 0 1 0 7.744"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><circle cx="9" cy="7" r="4"/>`)
	IconWeb               = icon(`<circle cx="12" cy="12" r="10"/><path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/><path d="M2 12h20"/>`)
	IconIssues            = icon(`<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3"/><path d="M12 9v4"/><path d="M12 17h.01"/>`)
	IconReleases          = icon(`<path d="M12.586 2.586A2 2 0 0 0 11.172 2H4a2 2 0 0 0-2 2v7.172a2 2 0 0 0 .586 1.414l8.704 8.704a2.426 2.426 0 0 0 3.42 0l6.58-6.58a2.426 2.426 0 0 0 0-3.42z"/><circle cx="7.5" cy="7.5" r=".5" fill="currentColor"/>`)
	IconSettings          = icon(`<path d="M9.671 4.136a2.34 2.34 0 0 1 4.659 0 2.34 2.34 0 0 0 3.319 1.915 2.34 2.34 0 0 1 2.33 4.033 2.34 2.34 0 0 0 0 3.831 2.34 2.34 0 0 1-2.33 4.033 2.34 2.34 0 0 0-3.319 1.915 2.34 2.34 0 0 1-4.659 0 2.34 2.34 0 0 0-3.32-1.915 2.34 2.34 0 0 1-2.33-4.033 2.34 2.34 0 0 0 0-3.831A2.34 2.34 0 0 1 6.35 6.051a2.34 2.34 0 0 0 3.319-1.915"/><circle cx="12" cy="12" r="3"/>`)
	IconGallery           = icon(`<path d="M15.536 11.293a1 1 0 0 0 0 1.414l2.376 2.377a1 1 0 0 0 1.414 0l2.377-2.377a1 1 0 0 0 0-1.414l-2.377-2.377a1 1 0 0 0-1.414 0z"/><path d="M2.297 11.293a1 1 0 0 0 0 1.414l2.377 2.377a1 1 0 0 0 1.414 0l2.377-2.377a1 1 0 0 0 0-1.414L6.088 8.916a1 1 0 0 0-1.414 0z"/><path d="M8.916 17.912a1 1 0 0 0 0 1.415l2.377 2.376a1 1 0 0 0 1.414 0l2.377-2.376a1 1 0 0 0 0-1.415l-2.377-2.376a1 1 0 0 0-1.414 0z"/><path d="M8.916 4.674a1 1 0 0 0 0 1.414l2.377 2.376a1 1 0 0 0 1.414 0l2.377-2.376a1 1 0 0 0 0-1.414l-2.377-2.377a1 1 0 0 0-1.414 0z"/>`)
	IconChevron           = icon(`<path d="m6 9 6 6 6-6"/>`)
	IconUpDown            = icon(`<path d="m7 15 5 5 5-5"/><path d="m7 9 5-5 5 5"/>`)
	IconCheck             = icon(`<path d="M20 6 9 17l-5-5"/>`)
	IconRefresh           = icon(`<path d="M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8"/><path d="M21 3v5h-5"/><path d="M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16"/><path d="M8 16H3v5"/>`)
	IconInbox             = icon(`<polyline points="22 12 16 12 14 15 10 15 8 12 2 12"/><path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z"/>`)
	IconStar              = icon(starPath)
	IconStarOn            = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="currentColor" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">` + starPath + `</svg>`))
	IconArrow             = icon(`<path d="m9 18 6-6-6-6"/>`)
	IconAlert             = icon(`<circle cx="12" cy="12" r="10"/><line x1="12" x2="12" y1="8" y2="12"/><line x1="12" x2="12.01" y1="16" y2="16"/>`)
	IconSlidersHorizontal = icon(`<path d="M10 5H3"/><path d="M12 19H3"/><path d="M14 3v4"/><path d="M16 17v4"/><path d="M21 12h-9"/><path d="M21 19h-5"/><path d="M21 5h-7"/><path d="M8 10v4"/><path d="M8 12H3"/>`)

	// Metrics, platforms, charts & status
	IconMetricUsers = IconUsers
	IconActivity    = icon(`<path d="M22 12h-2.48a2 2 0 0 0-1.93 1.46l-2.35 8.36a.25.25 0 0 1-.48 0L9.24 2.18a.25.25 0 0 0-.48 0l-2.35 8.36A2 2 0 0 1 4.49 12H2"/>`)
	IconEye         = icon(`<path d="M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0"/><circle cx="12" cy="12" r="3"/>`)
	IconClick       = icon(`<path d="M14 4.1 12 6"/><path d="m5.1 8-2.9-.8"/><path d="m6 12-1.9 2"/><path d="M7.2 2.2 8 5.1"/><path d="M9.037 9.69a.498.498 0 0 1 .653-.653l11 4.5a.5.5 0 0 1-.074.949l-4.349 1.041a1 1 0 0 0-.74.739l-1.04 4.35a.5.5 0 0 1-.95.074z"/>`)
	IconBounce      = icon(`<path d="m16 17 5-5-5-5"/><path d="M21 12H9"/><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/>`)
	IconClock       = icon(`<circle cx="12" cy="12" r="10"/><path d="M12 6v6l4 2"/>`)
	IconBug         = icon(`<path d="M12 20v-9"/><path d="M14 7a4 4 0 0 1 4 4v3a6 6 0 0 1-12 0v-3a4 4 0 0 1 4-4z"/><path d="M14.12 3.88 16 2"/><path d="M21 21a4 4 0 0 0-3.81-4"/><path d="M21 5a4 4 0 0 1-3.55 3.97"/><path d="M22 13h-4"/><path d="M3 21a4 4 0 0 1 3.81-4"/><path d="M3 5a4 4 0 0 0 3.55 3.97"/><path d="M6 13H2"/><path d="m8 2 1.88 1.88"/><path d="M9 7.13V6a3 3 0 1 1 6 0v1.13"/>`)
	IconRotateCcw   = icon(`<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/>`)
	IconShieldCheck = icon(`<path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/><path d="m9 12 2 2 4-4"/>`)
	IconSmartphone  = icon(`<rect x="6" y="2" width="12" height="20" rx="2" ry="2"/><path d="M12 18h.01"/>`)
	IconTablet      = icon(`<rect width="16" height="20" x="4" y="2" rx="2" ry="2"/><line x1="12" x2="12.01" y1="18" y2="18"/>`)
	IconGlobe       = IconWeb
	IconTrendingUp  = IconTrends
	IconChartColumn = icon(`<path d="M3 3v16a2 2 0 0 0 2 2h16"/><path d="M18 17V9"/><path d="M13 17V5"/><path d="M8 17v-3"/>`)
	IconZap         = icon(`<path d="M15.914 4a1.5 1.5 0 00-2.474-1.561l-9 9A1.5 1.5 0 005.5 14h4.002a.5.5 0 01.471.666L8.086 20a1.5 1.5 0 002.475 1.56l9-9A1.5 1.5 0 0018.5 10h-3.997a.5.5 0 01-.472-.667z"/>`)
	IconFileText    = icon(`<path d="M6 22a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h8a2.4 2.4 0 0 1 1.704.706l3.588 3.588A2.4 2.4 0 0 1 20 8v12a2 2 0 0 1-2 2z"/><path d="M14 2v5a1 1 0 0 0 1 1h5"/><path d="M10 9H8"/><path d="M16 13H8"/><path d="M16 17H8"/>`)
	IconLink2       = icon(`<path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/>`)
	IconTag         = IconReleases
	IconCompass     = icon(`<circle cx="12" cy="12" r="10"/><path d="m16.24 7.76-1.804 5.411a2 2 0 0 1-1.265 1.265L7.76 16.24l1.804-5.411a2 2 0 0 1 1.265-1.265z"/>`)
	IconMonitor     = icon(`<rect width="20" height="14" x="2" y="3" rx="2"/><line x1="8" x2="16" y1="21" y2="21"/><line x1="12" x2="12" y1="17" y2="21"/>`)
	IconLaptop      = icon(`<path d="M18 5a2 2 0 0 1 2 2v8.526a2 2 0 0 0 .212.897l1.068 2.127a1 1 0 0 1-.9 1.45H3.62a1 1 0 0 1-.9-1.45l1.068-2.127A2 2 0 0 0 4 15.526V7a2 2 0 0 1 2-2z"/><path d="M20.054 15.987H3.946"/>`)
	IconServer      = icon(`<rect width="20" height="8" x="2" y="2" rx="2" ry="2"/><rect width="20" height="8" x="2" y="14" rx="2" ry="2"/><line x1="6" x2="6.01" y1="6" y2="6"/><line x1="6" x2="6.01" y1="18" y2="18"/>`)
	IconCircleCheck = icon(`<circle cx="12" cy="12" r="10"/><path d="m16 9-5.5 5.5L8 12"/>`)
	IconHeartPulse  = icon(`<path d="M2 9.5a5.5 5.5 0 0 1 9.591-3.676.56.56 0 0 0 .818 0A5.49 5.49 0 0 1 22 9.5c0 2.29-1.5 4-3 5.5l-5.492 5.313a2 2 0 0 1-3 .019L5 15c-1.5-1.5-3-3.2-3-5.5"/><path d="M3.22 13H9.5l.5-1 2 4.5 2-7 1.5 3.5h5.27"/>`)
	IconLayers      = icon(`<path d="M12.83 2.18a2 2 0 0 0-1.66 0L2.6 6.08a1 1 0 0 0 0 1.83l8.58 3.91a2 2 0 0 0 1.66 0l8.58-3.9a1 1 0 0 0 0-1.83z"/><path d="M2 12a1 1 0 0 0 .58.91l8.6 3.91a2 2 0 0 0 1.65 0l8.58-3.9A1 1 0 0 0 22 12"/><path d="M2 17a1 1 0 0 0 .58.91l8.6 3.91a2 2 0 0 0 1.65 0l8.58-3.9A1 1 0 0 0 22 17"/>`)
)

// SourceIcon returns the Lucide icon representing an ingest source.
func SourceIcon(src api.Source) *ui.SVG {
	switch src {
	case api.SourceApp:
		return IconSmartphone
	case api.SourceWeb:
		return IconGlobe
	default:
		return IconLayers
	}
}

// PlatformIcon returns a neutral Lucide device icon for a platform name
// (no brand logos).
func PlatformIcon(platform string) *ui.SVG {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "web":
		return IconGlobe
	case "ipad", "ipados", "tablet":
		return IconTablet
	case "macos", "darwin", "windows", "linux", "desktop":
		return IconLaptop
	case "ios", "android", "mobile", "flutter":
		return IconSmartphone
	default:
		return IconMonitor
	}
}

// IconEntry documents one icon in the console's unified Lucide set.
type IconEntry struct {
	Name   string
	Lucide string
	SVG    *ui.SVG
}

// AllIcons is the complete deduplicated list of Lucide icons used in
// the console, shown in the gallery's icon sheet.
var AllIcons = []IconEntry{
	{"Home", "house", IconHome},
	{"Overview", "layout-grid", IconOverview},
	{"Trends", "trending-up", IconTrends},
	{"Funnel", "funnel", IconFunnel},
	{"Retention", "grid-3x3", IconRetention},
	{"Events", "list", IconEvents},
	{"Users", "users", IconUsers},
	{"Web / Globe", "globe", IconWeb},
	{"Issues / Warn", "triangle-alert", IconIssues},
	{"Releases / Tag", "tag", IconReleases},
	{"Settings", "settings", IconSettings},
	{"Gallery", "component", IconGallery},
	{"Refresh", "refresh-cw", IconRefresh},
	{"Filter", "sliders-horizontal", IconSlidersHorizontal},
	{"Star", "star", IconStar},
	{"StarOn", "star (filled)", IconStarOn},
	{"Chevron", "chevron-down", IconChevron},
	{"Arrow", "chevron-right", IconArrow},
	{"UpDown", "chevrons-up-down", IconUpDown},
	{"Check", "check", IconCheck},
	{"CircleCheck", "circle-check", IconCircleCheck},
	{"Alert", "circle-alert", IconAlert},
	{"Inbox", "inbox", IconInbox},
	{"Activity", "activity", IconActivity},
	{"ChartColumn", "chart-column", IconChartColumn},
	{"Zap", "zap", IconZap},
	{"Bug", "bug", IconBug},
	{"RotateCcw", "rotate-ccw", IconRotateCcw},
	{"ShieldCheck", "shield-check", IconShieldCheck},
	{"Smartphone", "smartphone", IconSmartphone},
	{"Tablet", "tablet", IconTablet},
	{"Laptop", "laptop", IconLaptop},
	{"Monitor", "monitor", IconMonitor},
	{"Server", "server", IconServer},
	{"Eye", "eye", IconEye},
	{"Click", "mouse-pointer-click", IconClick},
	{"Bounce", "log-out", IconBounce},
	{"Clock", "clock", IconClock},
	{"FileText", "file-text", IconFileText},
	{"Link2", "link-2", IconLink2},
	{"Compass", "compass", IconCompass},
	{"HeartPulse", "heart-pulse", IconHeartPulse},
	{"Layers", "layers", IconLayers},
}
