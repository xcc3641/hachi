package kit

import (
	"hash/fnv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/console/internal/style"
	"github.com/xcc3641/hachi/pkg/api"
)

// PlatformMeta describes how a raw platform or OS value is presented:
// its canonical display label, its monochrome SVG icon (currentColor),
// its fixed chart color from style.ChartSeries, and whether the value
// matched a known platform.
type PlatformMeta struct {
	Label string
	Icon  *ui.SVG
	Color ui.Color
	Known bool
}

type platformSpec struct {
	label string
	icon  *ui.SVG
	color ui.Color
}

var (
	// Fixed platform colors drawn from style.ChartSeries so iOS, Android,
	// Web and desktop platforms stay distinct across every chart and card:
	//   iOS     -> Coral   (#E2664B, series[0])
	//   Web     -> Cobalt  (#3B63D6, series[1])
	//   Android -> Teal    (#0F9488, series[2])
	//   macOS   -> Violet  (#7C56E0, series[3])
	//   Flutter -> Berry   (#C94277, series[4])
	//   Windows -> Sky     (#2589C9, series[5])
	//   Server  -> Emerald (#2E9656, series[6])
	//   Linux   -> Ochre   (#B57B14, series[7])
	platIOS        = platformSpec{"iOS", brandIcons["apple"], style.ChartSeries[0]}
	platIPadOS     = platformSpec{"iPadOS", brandIcons["apple"], style.ChartSeries[0]}
	platMacOS      = platformSpec{"macOS", brandIcons["apple"], style.ChartSeries[3]}
	platWatchOS    = platformSpec{"watchOS", brandIcons["apple"], style.ChartSeries[0]}
	platTVOS       = platformSpec{"tvOS", brandIcons["apple"], style.ChartSeries[0]}
	platVisionOS   = platformSpec{"visionOS", brandIcons["apple"], style.ChartSeries[0]}
	platCocoa      = platformSpec{"Cocoa", brandIcons["apple"], style.ChartSeries[0]}
	platSwift      = platformSpec{"Swift", brandIcons["apple"], style.ChartSeries[0]}
	platObjC       = platformSpec{"Objective-C", brandIcons["apple"], style.ChartSeries[0]}
	platAndroid    = platformSpec{"Android", brandIcons["android"], style.ChartSeries[2]}
	platWeb        = platformSpec{"Web", IconGlobe, style.ChartSeries[1]}
	platJavaScript = platformSpec{"JavaScript", IconGlobe, style.ChartSeries[1]}
	platTypeScript = platformSpec{"TypeScript", IconGlobe, style.ChartSeries[1]}
	platFlutter    = platformSpec{"Flutter", brandIcons["flutter"], style.ChartSeries[4]}
	platDart       = platformSpec{"Dart", brandIcons["dart"], style.ChartSeries[4]}
	platWindows    = platformSpec{"Windows", brandIcons["windows"], style.ChartSeries[5]}
	platLinux      = platformSpec{"Linux", brandIcons["linux"], style.ChartSeries[7]}
	platChromeOS   = platformSpec{"ChromeOS", brandIcons["chrome"], style.ChartSeries[6]}
	platGo         = platformSpec{"Go", IconServer, style.ChartSeries[6]}
	platPython     = platformSpec{"Python", IconServer, style.ChartSeries[6]}
	platNode       = platformSpec{"Node.js", IconServer, style.ChartSeries[6]}
	platJava       = platformSpec{"Java", IconServer, style.ChartSeries[6]}
	platKotlin     = platformSpec{"Kotlin", IconSmartphone, style.ChartSeries[2]}
	platServer     = platformSpec{"Server", IconServer, style.ChartSeries[6]}
	platDesktop    = platformSpec{"Desktop", IconLaptop, style.ChartSeries[3]}
	platMobile     = platformSpec{"Mobile", IconSmartphone, style.ChartSeries[4]}
	platTablet     = platformSpec{"Tablet", IconTablet, style.ChartSeries[4]}
)

var platformMap = map[string]platformSpec{
	"ios":         platIOS,
	"iphoneos":    platIOS,
	"iphone os":   platIOS,
	"iphone":      platIOS,
	"ipados":      platIPadOS,
	"ipad os":     platIPadOS,
	"ipad":        platIPadOS,
	"macos":       platMacOS,
	"mac os":      platMacOS,
	"mac os x":    platMacOS,
	"os x":        platMacOS,
	"darwin":      platMacOS,
	"watchos":     platWatchOS,
	"watch os":    platWatchOS,
	"tvos":        platTVOS,
	"tv os":       platTVOS,
	"visionos":    platVisionOS,
	"vision os":   platVisionOS,
	"cocoa":       platCocoa,
	"swift":       platSwift,
	"objc":        platObjC,
	"objective-c": platObjC,
	"android":     platAndroid,
	"android os":  platAndroid,
	"web":         platWeb,
	"browser":     platWeb,
	"javascript":  platJavaScript,
	"js":          platJavaScript,
	"typescript":  platTypeScript,
	"ts":          platTypeScript,
	"flutter":     platFlutter,
	"dart":        platDart,
	"windows":     platWindows,
	"win":         platWindows,
	"win32":       platWindows,
	"windows nt":  platWindows,
	"linux":       platLinux,
	"gnu/linux":   platLinux,
	"ubuntu":      platLinux,
	"debian":      platLinux,
	"fedora":      platLinux,
	"chromeos":    platChromeOS,
	"chrome os":   platChromeOS,
	"cros":        platChromeOS,
	"go":          platGo,
	"golang":      platGo,
	"python":      platPython,
	"node":        platNode,
	"nodejs":      platNode,
	"node.js":     platNode,
	"java":        platJava,
	"kotlin":      platKotlin,
	"server":      platServer,
	"backend":     platServer,
	"desktop":     platDesktop,
	"mobile":      platMobile,
	"tablet":      platTablet,
}

// LookupPlatform resolves a raw platform value to its canonical display
// name and monochrome icon. Unknown values keep their trimmed original
// text and receive the generic monitor icon.
func LookupPlatform(raw string) PlatformMeta {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return PlatformMeta{Label: "", Icon: IconMonitor, Known: false}
	}
	key := strings.ToLower(strings.Join(strings.Fields(trimmed), " "))
	if spec, ok := platformMap[key]; ok && spec.icon != nil {
		return PlatformMeta{Label: spec.label, Icon: spec.icon, Color: spec.color, Known: true}
	}
	return PlatformMeta{Label: trimmed, Icon: IconMonitor, Color: fallbackPlatformColor(key), Known: false}
}

// fallbackPlatformColor deterministically assigns an unknown platform name to
// one of the secondary ChartSeries colors (indices 3..7), avoiding collisions
// with the three primary platforms (iOS, Web, Android).
func fallbackPlatformColor(key string) ui.Color {
	rest := style.ChartSeries[3:]
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return rest[int(h.Sum32())%len(rest)]
}

// PlatformColor returns the fixed Coral-palette chart color for a raw or
// canonical platform value. Special breakdown buckets ("$other", "$not_set",
// "其他", "（未设置）", empty) always resolve to muted.
func PlatformColor(raw string, muted ui.Color) ui.Color {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "", "$other", "其他", api.BreakdownNotSet, "(not set)", "（未设置）":
		return muted
	}
	return LookupPlatform(trimmed).Color
}

// PlatformLabel returns the canonical display name for a raw platform
// value (e.g. "ios" -> "iOS", "android" -> "Android"). Unknown values
// are returned trimmed as-is.
func PlatformLabel(raw string) string {
	return LookupPlatform(raw).Label
}

// PlatformIcon returns the monochrome currentColor SVG icon for a raw
// platform value, falling back to IconMonitor for unknown values.
func PlatformIcon(raw string) *ui.SVG {
	return LookupPlatform(raw).Icon
}

// PlatformBreakdownLabel formats a Trends / Overview breakdown value when
// breaking down by the platform column: "$other" / "其他" stays "其他",
// unset values stay as "（未设置）", and known platforms use their
// canonical capitalization.
func PlatformBreakdownLabel(raw string) string {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "$other", "其他":
		return "其他"
	case "", api.BreakdownNotSet, "(not set)", "（未设置）":
		return "（未设置）"
	default:
		return PlatformLabel(trimmed)
	}
}
