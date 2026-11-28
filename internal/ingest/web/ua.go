package web

import (
	"strconv"
	"strings"
)

// A small User-Agent parser, good enough for a web overview: browser
// family, OS family and device class. No third-party UA library. The values
// are the ones listed below; the Umami history import
// (internal/importer/umami.go) normalises Umami's names onto the same set.

// Browser families.
const (
	BrowserChrome  = "Chrome"
	BrowserSafari  = "Safari"
	BrowserFirefox = "Firefox"
	BrowserEdge    = "Edge"
	BrowserOpera   = "Opera"
	BrowserSamsung = "Samsung Internet"
	BrowserWeChat  = "WeChat"
	BrowserOther   = "Other"
)

// OS families.
const (
	OSiOS      = "iOS"
	OSAndroid  = "Android"
	OSmacOS    = "macOS"
	OSWindows  = "Windows"
	OSLinux    = "Linux"
	OSChromeOS = "ChromeOS"
	OSOther    = "Other"
)

// Device classes, as Umami: desktop / laptop / tablet / mobile.
const (
	DeviceDesktop = "desktop"
	DeviceLaptop  = "laptop"
	DeviceTablet  = "tablet"
	DeviceMobile  = "mobile"
)

// Client is what the parser makes of one User-Agent (+ screen).
type Client struct {
	Browser string
	OS      string
	Device  string
}

type rule struct {
	needle string
	value  string
}

// browserRules: first match wins. Wrappers and forks come before the engine
// they embed (every Chromium fork also says "Chrome/", everything on Apple
// WebKit says "Safari/").
var browserRules = []rule{
	{"MicroMessenger", BrowserWeChat},
	{"SamsungBrowser", BrowserSamsung},
	{"OPR/", BrowserOpera},
	{"OPT/", BrowserOpera},
	{"OPiOS", BrowserOpera},
	{"Opera", BrowserOpera},
	{"Edg/", BrowserEdge},
	{"EdgA/", BrowserEdge},
	{"EdgiOS/", BrowserEdge},
	{"Edge/", BrowserEdge},
	{"Firefox/", BrowserFirefox},
	{"FxiOS/", BrowserFirefox},
	{"CriOS/", BrowserChrome},
	{"Chrome/", BrowserChrome},
	{"Chromium/", BrowserChrome},
	{"Safari/", BrowserSafari},
}

var osRules = []rule{
	{"Windows", OSWindows},
	{"iPhone", OSiOS},
	{"iPad", OSiOS},
	{"iPod", OSiOS},
	{"Android", OSAndroid},
	{"CrOS", OSChromeOS},
	{"Macintosh", OSmacOS},
	{"Mac OS X", OSmacOS},
	{"Linux", OSLinux},
	{"X11", OSLinux},
}

// ParseUA classifies ua. screen ("1440x900") only refines the device the way
// Umami does: a desktop with a screen at most 1920 px wide is a laptop.
func ParseUA(ua, screen string) Client {
	c := Client{Browser: BrowserOther, OS: OSOther}
	for _, r := range browserRules {
		if strings.Contains(ua, r.needle) {
			c.Browser = r.value
			break
		}
	}
	// In-app views on Apple WebKit have no "Safari/" token.
	if c.Browser == BrowserOther && strings.Contains(ua, "AppleWebKit") &&
		(strings.Contains(ua, "iPhone") || strings.Contains(ua, "iPad") || strings.Contains(ua, "iPod")) {
		c.Browser = BrowserSafari
	}
	for _, r := range osRules {
		if strings.Contains(ua, r.needle) {
			c.OS = r.value
			break
		}
	}
	c.Device = deviceOf(ua, c.OS, screen)
	return c
}

// deviceOf follows Umami's getDevice: the UA's device type (mobile / tablet,
// else desktop), and a desktop whose screen width is ≤ 1920 is a laptop.
// iPadOS Safari sends a Mac UA and so counts as desktop / laptop there too.
func deviceOf(ua, os, screen string) string {
	switch {
	case strings.Contains(ua, "iPad"), strings.Contains(ua, "Tablet"), strings.Contains(ua, "Kindle"),
		strings.Contains(ua, "Silk/"), strings.Contains(ua, "PlayBook"),
		os == OSAndroid && !strings.Contains(ua, "Mobile"):
		return DeviceTablet
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPod"), strings.Contains(ua, "Mobile"),
		strings.Contains(ua, "Windows Phone"), strings.Contains(ua, "BlackBerry"), strings.Contains(ua, "Opera Mini"),
		os == OSAndroid:
		return DeviceMobile
	}
	if w, ok := screenWidth(screen); ok && w <= 1920 {
		return DeviceLaptop
	}
	return DeviceDesktop
}

func screenWidth(screen string) (int, bool) {
	w, _, ok := strings.Cut(screen, "x")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(w)
	return n, err == nil && n > 0
}

// botNeedles are lower-case substrings of crawler, monitor, preview and
// script User-Agents. A request whose UA contains one is answered as a
// success and dropped (counted as web_bot / bot).
var botNeedles = []string{
	"bot", "crawl", "spider", "slurp", "headless", "lighthouse", "pagespeed", "gtmetrix",
	"pingdom", "uptime", "monitor", "statuscake", "site24x7", "preview", "facebookexternalhit",
	"facebookcatalog", "embedly", "whatsapp", "skypeuripreview", "mediapartners-google",
	"adsbot", "feedfetcher", "google-inspectiontool", "semrush", "ahrefs", "mj12", "yandex",
	"baidu", "bytespider", "petalbot", "phantomjs", "selenium", "puppeteer", "playwright",
	"curl/", "wget/", "python-requests", "python-urllib", "aiohttp", "go-http-client", "java/",
	"okhttp", "libwww", "scrapy", "axios/", "node-fetch", "undici", "postman", "insomnia", "httpclient",
}

// botExceptions are real devices whose model name contains a bot needle.
var botExceptions = []string{"cubot"}

// IsBot reports whether ua looks automated. An empty UA counts as a bot too
// (the caller counts it under its own reason).
func IsBot(ua string) bool {
	l := strings.ToLower(strings.TrimSpace(ua))
	if l == "" {
		return true
	}
	for _, ex := range botExceptions {
		l = strings.ReplaceAll(l, ex, "")
	}
	for _, n := range botNeedles {
		if strings.Contains(l, n) {
			return true
		}
	}
	return false
}
