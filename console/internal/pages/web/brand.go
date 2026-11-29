package web

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/xcc3641/hachi/pkg/api"
)

// Grouping of the ranking values the server returns as stored: google.com,
// google.fr and google.com.tr are one row Google, "Google Ads" and "google"
// one UTM source, "Chrome Mobile" and "Chrome 120" one browser. Done here,
// when the rows are shown: the raw values stay as they were written, so a
// new rule applies to all history at once. Tested in brand_test.go.

// Brand is what a group of values is shown as. Icon is a mark id of
// kit.BrandIcon ("" = the ranking's generic mark).
type Brand struct {
	Key, Name, Icon string
}

var (
	bGoogle      = Brand{"google", "Google", "google"}
	bBing        = Brand{"bing", "Bing", "search"}
	bYahoo       = Brand{"yahoo", "Yahoo", "search"}
	bDuckDuckGo  = Brand{"duckduckgo", "DuckDuckGo", "duckduckgo"}
	bBaidu       = Brand{"baidu", "百度", "baidu"}
	bYandex      = Brand{"yandex", "Yandex", "search"}
	bNaver       = Brand{"naver", "Naver", "naver"}
	bEcosia      = Brand{"ecosia", "Ecosia", "ecosia"}
	bBrave       = Brand{"brave", "Brave", "brave"}
	bSogou       = Brand{"sogou", "搜狗", "search"}
	bChatGPT     = Brand{"chatgpt", "ChatGPT", "chatgpt"}
	bGemini      = Brand{"gemini", "Gemini", "gemini"}
	bPerplexity  = Brand{"perplexity", "Perplexity", "perplexity"}
	bClaude      = Brand{"claude", "Claude", "claude"}
	bCopilot     = Brand{"copilot", "Copilot", "copilot"}
	bDeepSeek    = Brand{"deepseek", "DeepSeek", "deepseek"}
	bGitHub      = Brand{"github", "GitHub", "github"}
	bNotion      = Brand{"notion", "Notion", "notion"}
	bX           = Brand{"x", "X", "x"}
	bReddit      = Brand{"reddit", "Reddit", "reddit"}
	bFacebook    = Brand{"facebook", "Facebook", "facebook"}
	bInstagram   = Brand{"instagram", "Instagram", "instagram"}
	bYouTube     = Brand{"youtube", "YouTube", "youtube"}
	bLinkedIn    = Brand{"linkedin", "LinkedIn", "linkedin"}
	bThreads     = Brand{"threads", "Threads", "threads"}
	bBluesky     = Brand{"bluesky", "Bluesky", "bluesky"}
	bHackerNews  = Brand{"hackernews", "Hacker News", "hackernews"}
	bProductHunt = Brand{"producthunt", "Product Hunt", "producthunt"}
	bTelegram    = Brand{"telegram", "Telegram", "telegram"}
	bDiscord     = Brand{"discord", "Discord", "discord"}
	bTikTok      = Brand{"tiktok", "TikTok", "tiktok"}
	bPinterest   = Brand{"pinterest", "Pinterest", "pinterest"}
	bMedium      = Brand{"medium", "Medium", "medium"}
	bV2EX        = Brand{"v2ex", "V2EX", "v2ex"}
	bZhihu       = Brand{"zhihu", "知乎", "zhihu"}
	bBilibili    = Brand{"bilibili", "哔哩哔哩", "bilibili"}
	bXiaohongshu = Brand{"xiaohongshu", "小红书", "xiaohongshu"}
	bWeChat      = Brand{"wechat", "微信", "wechat"}
)

// hostRule: a host is the brand when it is one of hosts or a subdomain of
// one; a multi-TLD rule (tld) matches the name under any country domain
// (google.fr, google.co.jp, google.com.tr). First rule wins: the
// subdomains that are their own brand (gemini.google.com) come first.
type hostRule struct {
	hosts []string
	tld   string
	brand Brand
}

var hostRules = []hostRule{
	// AI assistants, before the search engine of the same company.
	{hosts: []string{"gemini.google.com", "bard.google.com"}, brand: bGemini},
	{hosts: []string{"chatgpt.com", "chat.openai.com", "openai.com"}, brand: bChatGPT},
	{hosts: []string{"perplexity.ai"}, brand: bPerplexity},
	{hosts: []string{"claude.ai"}, brand: bClaude},
	{hosts: []string{"copilot.microsoft.com", "copilot.cloud.microsoft"}, brand: bCopilot},
	{hosts: []string{"chat.deepseek.com", "deepseek.com"}, brand: bDeepSeek},
	// Search.
	{hosts: []string{"search.brave.com"}, brand: bBrave},
	{hosts: []string{"bing.com"}, brand: bBing},
	{hosts: []string{"duckduckgo.com"}, brand: bDuckDuckGo},
	{hosts: []string{"baidu.com"}, brand: bBaidu},
	{hosts: []string{"naver.com"}, brand: bNaver},
	{hosts: []string{"ecosia.org"}, brand: bEcosia},
	{hosts: []string{"sogou.com"}, brand: bSogou},
	{hosts: []string{"ya.ru"}, brand: bYandex},
	{tld: "yandex", brand: bYandex},
	{tld: "yahoo", brand: bYahoo},
	{hosts: []string{"youtube.com", "youtu.be"}, brand: bYouTube}, // before Google: youtube.com is not under google.*
	{tld: "google", brand: bGoogle},
	{hosts: []string{"googlequicksearchbox", "com.google.android.googlequicksearchbox", "com.google.android.gm"}, brand: bGoogle},
	// Sites and social.
	{hosts: []string{"github.com", "github.io"}, brand: bGitHub},
	{hosts: []string{"notion.so", "notion.site", "notion.com"}, brand: bNotion},
	{hosts: []string{"x.com", "twitter.com", "t.co"}, brand: bX},
	{hosts: []string{"reddit.com", "redd.it"}, brand: bReddit},
	{hosts: []string{"facebook.com", "fb.com", "fb.me", "messenger.com"}, brand: bFacebook},
	{hosts: []string{"instagram.com"}, brand: bInstagram},
	{hosts: []string{"linkedin.com", "lnkd.in"}, brand: bLinkedIn},
	{hosts: []string{"threads.net", "threads.com"}, brand: bThreads},
	{hosts: []string{"bsky.app"}, brand: bBluesky},
	{hosts: []string{"news.ycombinator.com"}, brand: bHackerNews},
	{hosts: []string{"producthunt.com"}, brand: bProductHunt},
	{hosts: []string{"t.me", "telegram.org", "telegram.me"}, brand: bTelegram},
	{hosts: []string{"discord.com", "discord.gg", "discordapp.com"}, brand: bDiscord},
	{hosts: []string{"tiktok.com", "douyin.com"}, brand: bTikTok},
	{tld: "pinterest", brand: bPinterest},
	{hosts: []string{"medium.com"}, brand: bMedium},
	{hosts: []string{"v2ex.com"}, brand: bV2EX},
	{hosts: []string{"zhihu.com"}, brand: bZhihu},
	{hosts: []string{"bilibili.com", "b23.tv"}, brand: bBilibili},
	{hosts: []string{"xiaohongshu.com", "xhslink.com"}, brand: bXiaohongshu},
	{hosts: []string{"weixin.qq.com", "mp.weixin.qq.com"}, brand: bWeChat},
}

// CleanHost is a referrer domain as compared: lower case, no "www." /
// "m." / "l." / "lm." / "out." in front (link wrappers and mobile sites),
// no port, no trailing dot.
func CleanHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimSuffix(h, ".")
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i:], "]") {
		h = h[:i]
	}
	for _, p := range []string{"www.", "m.", "l.", "lm.", "out."} {
		if rest, ok := strings.CutPrefix(h, p); ok && strings.Contains(rest, ".") {
			h = rest
			break
		}
	}
	return h
}

// HostBrand is the brand of a referrer host, false for one not listed.
func HostBrand(host string) (Brand, bool) {
	h := CleanHost(host)
	if h == "" {
		return Brand{}, false
	}
	for _, r := range hostRules {
		if r.tld != "" && underTLD(h, r.tld) {
			return r.brand, true
		}
		for _, x := range r.hosts {
			if h == x || strings.HasSuffix(h, "."+x) {
				return r.brand, true
			}
		}
	}
	return Brand{}, false
}

// underTLD says whether h is name.<suffix> or a subdomain of it, where the
// suffix is a top-level domain (com, fr) or a country's second level
// (co.jp, com.tr, ne.jp).
func underTLD(h, name string) bool {
	parts := strings.Split(h, ".")
	for i := len(parts) - 2; i >= 0 && i >= len(parts)-3; i-- {
		if parts[i] != name {
			continue
		}
		rest := parts[i+1:]
		switch len(rest) {
		case 1:
			return isTLD(rest[0])
		case 2:
			return secondLevel[rest[0]] && len(rest[1]) == 2 && isAlpha(rest[1])
		}
	}
	return false
}

var secondLevel = map[string]bool{"co": true, "com": true, "ne": true, "or": true, "net": true, "org": true, "ac": true, "gob": true, "gov": true}

func isTLD(s string) bool {
	switch s {
	case "com", "net", "org", "info", "biz":
		return true
	}
	return len(s) == 2 && isAlpha(s)
}

func isAlpha(s string) bool {
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return s != ""
}

// sourceAliases are utm_source values (lower case, without spaces, "_",
// "-" and ".") that name a brand.
var sourceAliases = map[string]Brand{
	"google": bGoogle, "googleads": bGoogle, "googlead": bGoogle, "adwords": bGoogle, "gads": bGoogle,
	"googlecpc": bGoogle, "googlesearch": bGoogle, "googleorganic": bGoogle,
	"bing": bBing, "bingads": bBing, "microsoftads": bBing,
	"yahoo": bYahoo, "duckduckgo": bDuckDuckGo, "ddg": bDuckDuckGo, "baidu": bBaidu, "yandex": bYandex,
	"naver": bNaver, "ecosia": bEcosia, "brave": bBrave, "sogou": bSogou,
	"chatgpt": bChatGPT, "openai": bChatGPT, "chatgptcom": bChatGPT,
	"gemini": bGemini, "bard": bGemini, "perplexity": bPerplexity, "claude": bClaude, "claudeai": bClaude,
	"copilot": bCopilot, "deepseek": bDeepSeek,
	"github": bGitHub, "notion": bNotion,
	"x": bX, "twitter": bX, "tco": bX,
	"reddit":   bReddit,
	"facebook": bFacebook, "fb": bFacebook, "facebookads": bFacebook, "meta": bFacebook, "metaads": bFacebook,
	"instagram": bInstagram, "ig": bInstagram, "igshopping": bInstagram, "messenger": bFacebook,
	"igtextpost": bThreads, "igtextpostpermalink": bThreads,
	"youtube": bYouTube, "yt": bYouTube,
	"linkedin": bLinkedIn, "threads": bThreads, "bluesky": bBluesky, "bsky": bBluesky,
	"hackernews": bHackerNews, "hn": bHackerNews, "ycombinator": bHackerNews,
	"producthunt": bProductHunt, "telegram": bTelegram, "discord": bDiscord, "tiktok": bTikTok,
	"douyin": bTikTok, "pinterest": bPinterest, "medium": bMedium, "v2ex": bV2EX, "zhihu": bZhihu,
	"bilibili": bBilibili, "xiaohongshu": bXiaohongshu, "xhs": bXiaohongshu, "rednote": bXiaohongshu,
	"wechat": bWeChat, "weixin": bWeChat,
}

// SourceBrand is the brand a utm_source names: a domain as a referrer
// (google.com, l.facebook.com), else a known name in any case and spacing
// (Google, google_ads, "Google Ads").
func SourceBrand(v string) (Brand, bool) {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" {
		return Brand{}, false
	}
	if strings.Contains(s, ".") && !strings.ContainsAny(s, " _") {
		if b, ok := HostBrand(s); ok {
			return b, true
		}
	}
	if b, ok := sourceAliases[strings.NewReplacer(" ", "", "_", "", "-", "", ".", "").Replace(s)]; ok {
		return b, true
	}
	return metaSource(strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" _-.", r) }))
}

// metaSource reads the utm_source values Meta's apps add by themselves,
// one token per word: Threads shares as ig_text_post_permalink (Threads
// is Instagram's "text post" app), Instagram as ig_web_copy_link,
// ig_web_button_share_sheet, ig_story…, Facebook ads as fb_ad, facebook_feed…
func metaSource(w []string) (Brand, bool) {
	if len(w) < 2 {
		return Brand{}, false
	}
	switch w[0] {
	case "ig", "instagram":
		if len(w) >= 3 && w[1] == "text" && w[2] == "post" {
			return bThreads, true
		}
		return bInstagram, true
	case "fb", "facebook":
		return bFacebook, true
	case "threads":
		return bThreads, true
	}
	return Brand{}, false
}

// --- browsers, systems, devices ---

var (
	bChrome  = Brand{"chrome", "Chrome", "chrome"}
	bSafari  = Brand{"safari", "Safari", "safari"}
	bFirefox = Brand{"firefox", "Firefox", "firefox"}
	bEdge    = Brand{"edge", "Edge", "browser"}
	bOpera   = Brand{"opera", "Opera", "opera"}
	bSamsung = Brand{"samsung", "Samsung Internet", "browser"}
	bOther   = Brand{"other", "其他", ""}

	bIOS      = Brand{"ios", "iOS", "apple"}
	bMacOS    = Brand{"macos", "macOS", "apple"}
	bWindows  = Brand{"windows", "Windows", "windows"}
	bAndroid  = Brand{"android", "Android", "android"}
	bLinux    = Brand{"linux", "Linux", "linux"}
	bChromeOS = Brand{"chromeos", "ChromeOS", "chrome"}
)

// browserAliases: a browser name (lower case, version cut off) → brand.
var browserAliases = map[string]Brand{
	"chrome": bChrome, "chrome mobile": bChrome, "chrome ios": bChrome, "chrome mobile ios": bChrome, "crios": bChrome,
	"chrome webview": bChrome, "chromium-webview": bChrome, "chromium": bChrome, "chrome headless": bChrome,
	"safari": bSafari, "mobile safari": bSafari, "safari mobile": bSafari, "ios": bSafari, "ios-webview": bSafari,
	"webkit": bSafari, "mobile safari ui/wkwebview": bSafari,
	"firefox": bFirefox, "firefox mobile": bFirefox, "firefox ios": bFirefox, "fxios": bFirefox, "mozilla firefox": bFirefox,
	"edge": bEdge, "microsoft edge": bEdge, "edge-chromium": bEdge, "edge-ios": bEdge, "edge mobile": bEdge, "edgios": bEdge, "edga": bEdge,
	"opera": bOpera, "opera mini": bOpera, "opera mobile": bOpera, "opera touch": bOpera, "opr": bOpera, "opera gx": bOpera,
	"samsung internet": bSamsung, "samsung": bSamsung, "samsungbrowser": bSamsung, "samsung browser": bSamsung,
	"brave": bBrave, "wechat": bWeChat, "micromessenger": bWeChat, "weixin": bWeChat,
	"other": bOther,
}

// osAliases: a system name (lower case, version cut off) → brand.
var osAliases = map[string]Brand{
	"ios": bIOS, "iphone os": bIOS, "ipados": bIOS, "ipad os": bIOS,
	"macos": bMacOS, "mac os": bMacOS, "mac os x": bMacOS, "os x": bMacOS, "mac": bMacOS, "macintosh": bMacOS,
	"windows": bWindows, "windows nt": bWindows, "windows phone": bWindows, "windows mobile": bWindows,
	"android": bAndroid, "android os": bAndroid,
	"linux": bLinux, "ubuntu": bLinux, "debian": bLinux, "fedora": bLinux, "gnu/linux": bLinux,
	"chromeos": bChromeOS, "chrome os": bChromeOS, "cros": bChromeOS, "chromium os": bChromeOS,
	"other": bOther,
}

// versionTail is a trailing version: "Chrome 120", "Chrome/120.0.1",
// "Windows 10", "Windows 11", "Mac OS X 10_15_7", "Windows XP".
var versionTail = regexp.MustCompile(`(?i)[\s/_-]+(v?\d[\d._]*|xp|vista|me|nt)([\s/_-]+(v?\d[\d._]*|xp|vista|me|nt))*$`)

func cutVersion(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	return versionTail.ReplaceAllString(s, "")
}

// BrowserBrand is the brand of a browser name, false for one not listed.
func BrowserBrand(v string) (Brand, bool) {
	b, ok := browserAliases[cutVersion(v)]
	return b, ok
}

// OSBrand is the brand of a system name, false for one not listed.
func OSBrand(v string) (Brand, bool) {
	s := cutVersion(v)
	if b, ok := osAliases[s]; ok {
		return b, true
	}
	if strings.HasPrefix(s, "windows") { // Windows Server 2019, Windows 10 Pro
		return bWindows, true
	}
	return Brand{}, false
}

// deviceIcons: a device class → its mark.
var deviceIcons = map[string]string{"desktop": "desktop", "laptop": "laptop", "tablet": "tablet", "mobile": "mobile"}

// --- the grouped rows ---

// Row is one shown ranking row: the raw rows of one brand (or one value
// up to case and spacing) added up. Values are the raw values, for the
// filter; Parts the raw rows, for the breakdown, both most visitors first.
type Row struct {
	api.WebRow        // the sums; Value is the group key
	Label      string // as shown
	Icon       string // kit.BrandIcon id; "" = the ranking's generic mark
	Values     []string
	Parts      []api.WebRow
}

// groupOf is the group key, label and mark of one raw value.
func groupOf(kind api.WebRanking, v string) (key, label, icon string) {
	if v == "" {
		icon := ""
		switch kind {
		case api.WebReferrers:
			icon = "direct"
		case api.WebDevices, api.WebOS, api.WebBrowsers:
			icon = "unknown"
		}
		return "", Label(kind, v), icon
	}
	var b Brand
	var ok bool
	switch kind {
	case api.WebReferrers:
		if b, ok = HostBrand(v); !ok {
			h := CleanHost(v)
			if h == "" {
				h = v
			}
			return h, h, ""
		}
	case api.WebUTMSource:
		b, ok = SourceBrand(v)
	case api.WebBrowsers:
		b, ok = BrowserBrand(v)
	case api.WebOS:
		b, ok = OSBrand(v)
	case api.WebDevices:
		k := strings.ToLower(strings.TrimSpace(v))
		if k == "" {
			k = v
		}
		icon := deviceIcons[k]
		if icon == "" {
			icon = "unknown"
		}
		return k, Label(kind, k), icon
	case api.WebUTMMedium, api.WebUTMCampaign:
	default:
		return v, Label(kind, v), "" // pages, countries, events: as they are
	}
	if ok {
		return "brand:" + b.Key, b.Name, b.Icon
	}
	// Not a brand: one row per value up to case and spacing, shown as the
	// first spelling (the one with the most visitors).
	t := strings.Join(strings.Fields(v), " ")
	if kind == api.WebBrowsers || kind == api.WebOS {
		t = versionTail.ReplaceAllString(t, "")
	}
	if t == "" {
		t = v
	}
	return strings.ToLower(t), t, ""
}

// Grouped is a ranking's raw rows as shown: merged by brand (referrers,
// UTM sources, browsers, systems) or by case and spacing (the other UTM
// rankings, devices), and ordered again by the sums. Visitors are added
// up, so a visitor who came by google.com and google.fr counts twice in
// Google: the server only dedups within one raw value.
func Grouped(kind api.WebRanking, rows []api.WebRow) []Row {
	out := make([]Row, 0, len(rows))
	at := map[string]int{}
	for _, r := range rows {
		key, label, icon := groupOf(kind, r.Value)
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			out = append(out, Row{WebRow: api.WebRow{Value: key}, Label: label, Icon: icon})
		}
		g := &out[i]
		g.Pageviews += r.Pageviews
		g.Visitors += r.Visitors
		g.Events += r.Events
		g.Values = append(g.Values, r.Value)
		g.Parts = append(g.Parts, r)
	}
	slices.SortStableFunc(out, func(a, b Row) int {
		if c := cmp.Compare(Measure(kind, b.WebRow), Measure(kind, a.WebRow)); c != 0 {
			return c
		}
		if c := cmp.Compare(First(kind, b.WebRow), First(kind, a.WebRow)); c != 0 {
			return c
		}
		return 0 // the server's order
	})
	return out
}

// Merged says whether the row adds up more than one raw value.
func (r Row) Merged() bool { return len(r.Parts) > 1 }

// Chip is the filter of the row: its one value, or all of them.
func (r Row) Chip(kind api.WebRanking) Chip {
	if !r.Merged() {
		v := r.WebRow.Value
		if len(r.Values) == 1 {
			v = r.Values[0]
		}
		return Chip{Kind: kind, Value: v}
	}
	return Chip{Kind: kind, Value: strings.Join(r.Values, chipSep), Name: r.Label}
}

// Breakdown is the merged row's raw values with their numbers, one per
// line ("google.com  107 · 80"); "" for a row of one value.
func (r Row) Breakdown(kind api.WebRanking) string {
	if !r.Merged() {
		return ""
	}
	a, b := Columns(kind)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s：%s · %s", r.Label, a, b)
	for _, p := range r.Parts {
		fmt.Fprintf(&sb, "\n%s  %d · %d", Label(kind, p.Value), First(kind, p), p.Visitors)
	}
	sb.WriteString("\n访客为各项相加")
	return sb.String()
}

// RowTip is the row's tooltip: the breakdown of a merged row, then the
// click hint.
func RowTip(kind api.WebRanking, r Row) string {
	if b := r.Breakdown(kind); b != "" {
		return b + "\n点击按它过滤"
	}
	return r.Label + "：点击按它过滤"
}
