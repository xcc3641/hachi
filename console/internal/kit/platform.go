package kit

import (
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/pkg/api"
)

// PlatformMeta describes how a raw platform or OS value is presented:
// its canonical display label, its monochrome SVG icon (currentColor),
// and whether the value matched a known platform.
type PlatformMeta struct {
	Label string
	Icon  *ui.SVG
	Known bool
}

type platformSpec struct {
	label string
	icon  *ui.SVG
}

var (
	platIOS        = platformSpec{"iOS", brandIcons["apple"]}
	platIPadOS     = platformSpec{"iPadOS", brandIcons["apple"]}
	platMacOS      = platformSpec{"macOS", brandIcons["apple"]}
	platWatchOS    = platformSpec{"watchOS", brandIcons["apple"]}
	platTVOS       = platformSpec{"tvOS", brandIcons["apple"]}
	platVisionOS   = platformSpec{"visionOS", brandIcons["apple"]}
	platCocoa      = platformSpec{"Cocoa", brandIcons["apple"]}
	platSwift      = platformSpec{"Swift", brandIcons["apple"]}
	platObjC       = platformSpec{"Objective-C", brandIcons["apple"]}
	platAndroid    = platformSpec{"Android", brandIcons["android"]}
	platWeb        = platformSpec{"Web", IconGlobe}
	platJavaScript = platformSpec{"JavaScript", IconGlobe}
	platTypeScript = platformSpec{"TypeScript", IconGlobe}
	platFlutter    = platformSpec{"Flutter", brandIcons["flutter"]}
	platDart       = platformSpec{"Dart", brandIcons["dart"]}
	platWindows    = platformSpec{"Windows", brandIcons["windows"]}
	platLinux      = platformSpec{"Linux", brandIcons["linux"]}
	platChromeOS   = platformSpec{"ChromeOS", brandIcons["chrome"]}
	platGo         = platformSpec{"Go", IconServer}
	platPython     = platformSpec{"Python", IconServer}
	platNode       = platformSpec{"Node.js", IconServer}
	platJava       = platformSpec{"Java", IconServer}
	platKotlin     = platformSpec{"Kotlin", IconSmartphone}
	platServer     = platformSpec{"Server", IconServer}
	platDesktop    = platformSpec{"Desktop", IconLaptop}
	platMobile     = platformSpec{"Mobile", IconSmartphone}
	platTablet     = platformSpec{"Tablet", IconTablet}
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
		return PlatformMeta{Label: spec.label, Icon: spec.icon, Known: true}
	}
	return PlatformMeta{Label: trimmed, Icon: IconMonitor, Known: false}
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
