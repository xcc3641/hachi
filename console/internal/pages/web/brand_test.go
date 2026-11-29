package web

import (
	"strings"
	"testing"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/pkg/api"
)

func TestHostBrand(t *testing.T) {
	cases := map[string]string{
		"google.com": "google", "www.google.com": "google", "google.fr": "google", "google.com.tr": "google",
		"google.co.jp": "google", "news.google.com": "google", "GOOGLE.DE": "google", "google.com:443": "google",
		"com.google.android.googlequicksearchbox": "google",
		"gemini.google.com":                       "gemini", "bard.google.com": "gemini",
		"bing.com": "bing", "cn.bing.com": "bing", "www.bing.com": "bing",
		"search.yahoo.co.jp": "yahoo", "yahoo.co.jp": "yahoo", "search.yahoo.com": "yahoo", "fr.search.yahoo.com": "yahoo",
		"search.brave.com": "brave", "duckduckgo.com": "duckduckgo", "baidu.com": "baidu", "m.baidu.com": "baidu",
		"yandex.ru": "yandex", "yandex.com.tr": "yandex", "search.naver.com": "naver", "ecosia.org": "ecosia",
		"chatgpt.com": "chatgpt", "chat.openai.com": "chatgpt", "perplexity.ai": "perplexity", "www.perplexity.ai": "perplexity",
		"claude.ai": "claude", "copilot.microsoft.com": "copilot", "chat.deepseek.com": "deepseek",
		"github.com": "github", "app.notion.com": "notion", "notion.so": "notion", "acme.notion.site": "notion",
		"x.com": "x", "t.co": "x", "twitter.com": "x", "reddit.com": "reddit", "old.reddit.com": "reddit", "out.reddit.com": "reddit",
		"l.facebook.com": "facebook", "lm.facebook.com": "facebook", "m.facebook.com": "facebook", "l.instagram.com": "instagram",
		"youtube.com": "youtube", "m.youtube.com": "youtube", "youtu.be": "youtube", "linkedin.com": "linkedin", "lnkd.in": "linkedin",
		"threads.net": "threads", "l.threads.com": "threads", "bsky.app": "bluesky", "news.ycombinator.com": "hackernews",
		"producthunt.com": "producthunt", "t.me": "telegram", "v2ex.com": "v2ex", "zhihu.com": "zhihu",
		"pinterest.co.uk": "pinterest", "xhslink.com": "xiaohongshu",
	}
	for host, want := range cases {
		b, ok := HostBrand(host)
		if !ok || b.Key != want {
			t.Errorf("HostBrand(%q) = %q %v, want %q", host, b.Key, ok, want)
		}
	}
	// Look-alikes and unknown sites are not brands.
	for _, host := range []string{"", "googleblog.example.com", "notgoogle.com", "mygoogle.fr", "google.example.com",
		"bing.com.example.net", "xt.co", "example.com", "hachi.example.com", "goo.gl.example.org"} {
		if b, ok := HostBrand(host); ok {
			t.Errorf("HostBrand(%q) = %q, want none", host, b.Key)
		}
	}
}

func TestSourceBrand(t *testing.T) {
	cases := map[string]string{
		"google": "google", "Google": "google", " GOOGLE ": "google", "google.com": "google", "Google Ads": "google",
		"google_ads": "google", "google-ads": "google", "adwords": "google", "google.co.jp": "google",
		"bing": "bing", "Microsoft Ads": "bing", "chatgpt.com": "chatgpt", "ChatGPT": "chatgpt", "openai": "chatgpt",
		"facebook": "facebook", "fb": "facebook", "l.facebook.com": "facebook", "meta": "facebook", "IG": "instagram",
		"twitter": "x", "X": "x", "t.co": "x", "linkedin": "linkedin", "HN": "hackernews", "xhs": "xiaohongshu",
		// Meta's own values: Threads shares as Instagram's "text post" app.
		"ig_text_post_permalink": "threads", "ig text post": "threads", "IG_Text_Post": "threads", "igtextpost": "threads",
		"ig-text-post-permalink": "threads", "threads_share": "threads", "threads.net": "threads", "l.threads.com": "threads",
		"ig": "instagram", "ig_web_copy_link": "instagram", "ig_web_button_share_sheet": "instagram", "IG Story": "instagram",
		"instagram_bio": "instagram", "IGShopping": "instagram", "l.instagram.com": "instagram",
		"fb_ad": "facebook", "facebook_feed": "facebook", "Facebook Ads": "facebook", "lm.facebook.com": "facebook",
		"m.facebook.com": "facebook", "messenger": "facebook",
	}
	for v, want := range cases {
		b, ok := SourceBrand(v)
		if !ok || b.Key != want {
			t.Errorf("SourceBrand(%q) = %q %v, want %q", v, b.Key, ok, want)
		}
	}
	for _, v := range []string{"", "newsletter", "partner_site", "email", "example.com", "igloo", "fbx_promo", "textpost"} {
		if b, ok := SourceBrand(v); ok {
			t.Errorf("SourceBrand(%q) = %q, want none", v, b.Key)
		}
	}
}

func TestBrowserAndOSBrand(t *testing.T) {
	browsers := map[string]string{
		"Chrome": "chrome", "chrome": "chrome", "Chrome Mobile": "chrome", "Chrome 120": "chrome", "Chrome/120.0.6099.71": "chrome",
		"Chrome iOS": "chrome", "crios": "chrome", "chromium-webview": "chrome", "Safari": "safari", "Mobile Safari 17.1": "safari",
		"ios": "safari", "ios-webview": "safari", "Firefox": "firefox", "fxios": "firefox", "Edge": "edge", "edge-chromium": "edge",
		"Microsoft Edge 119": "edge", "Opera": "opera", "Opera Mini": "opera", "Samsung Internet": "samsung", "samsung": "samsung",
		"WeChat": "wechat", "MicroMessenger": "wechat", "Brave": "brave", "Other": "other",
	}
	for v, want := range browsers {
		b, ok := BrowserBrand(v)
		if !ok || b.Key != want {
			t.Errorf("BrowserBrand(%q) = %q %v, want %q", v, b.Key, ok, want)
		}
	}
	systems := map[string]string{
		"iOS": "ios", "ios": "ios", "iOS 17.1": "ios", "iPadOS": "ios", "macOS": "macos", "Mac OS": "macos", "Mac OS X 10_15_7": "macos",
		"Windows": "windows", "Windows 10": "windows", "windows 11": "windows", "Windows XP": "windows", "Windows Server 2019": "windows",
		"Android": "android", "Android 14": "android", "Android OS": "android", "Linux": "linux", "Ubuntu": "linux",
		"ChromeOS": "chromeos", "Chrome OS": "chromeos", "Other": "other",
	}
	for v, want := range systems {
		b, ok := OSBrand(v)
		if !ok || b.Key != want {
			t.Errorf("OSBrand(%q) = %q %v, want %q", v, b.Key, ok, want)
		}
	}
	if _, ok := BrowserBrand("Vivaldi"); ok {
		t.Error("Vivaldi is not listed")
	}
	if _, ok := OSBrand("HarmonyOS"); ok {
		t.Error("HarmonyOS is not listed")
	}
}

// TestGroupedReferrers is the 来源 ranking of a real week (numbers only):
// three Google domains are one row, the two Bing ones another, the AI
// assistant and the rest stay apart.
func TestGroupedReferrers(t *testing.T) {
	raw := []api.WebRow{
		{Value: "google.com", Pageviews: 107, Visitors: 80},
		{Value: "", Pageviews: 46, Visitors: 36},
		{Value: "gemini.google.com", Pageviews: 5, Visitors: 2},
		{Value: "bing.com", Pageviews: 2, Visitors: 2},
		{Value: "search.brave.com", Pageviews: 3, Visitors: 1},
		{Value: "app.notion.com", Pageviews: 1, Visitors: 1},
		{Value: "cn.bing.com", Pageviews: 1, Visitors: 1},
		{Value: "github.com", Pageviews: 1, Visitors: 1},
		{Value: "google.com.tr", Pageviews: 1, Visitors: 1},
		{Value: "google.fr", Pageviews: 1, Visitors: 1},
		{Value: "search.yahoo.co.jp", Pageviews: 1, Visitors: 1},
	}
	got := Grouped(api.WebReferrers, raw)
	type want struct {
		label   string
		pv, vis int64
		icon    string
		parts   int
	}
	wants := []want{
		{"Google", 109, 82, "google", 3},
		{"直接访问", 46, 36, "direct", 1},
		{"Bing", 3, 3, "search", 2},
		{"Gemini", 5, 2, "gemini", 1},
		{"Brave", 3, 1, "brave", 1},
		{"Notion", 1, 1, "notion", 1},
		{"GitHub", 1, 1, "github", 1},
		{"Yahoo", 1, 1, "search", 1},
	}
	if len(got) != len(wants) {
		t.Fatalf("%d rows: %+v", len(got), got)
	}
	for i, w := range wants {
		g := got[i]
		if g.Label != w.label || g.Pageviews != w.pv || g.Visitors != w.vis || g.Icon != w.icon || len(g.Parts) != w.parts {
			t.Errorf("row %d = %s %d/%d %s ×%d, want %+v", i, g.Label, g.Pageviews, g.Visitors, g.Icon, len(g.Parts), w)
		}
	}
	// The merged row filters by all its domains, the others by their one.
	google := got[0]
	if c := google.Chip(api.WebReferrers); c.Text() != "来源 = Google" ||
		condJSON(t, c.Condition()) != `{"prop":{"kind":"event","name":"referrer_domain"},"op":"in","value":["google.com","google.com.tr","google.fr"]}` {
		t.Errorf("Google chip %q %s", c.Text(), condJSON(t, c.Condition()))
	}
	if c := got[1].Chip(api.WebReferrers); c != (Chip{api.WebReferrers, "", ""}) {
		t.Errorf("direct chip %+v", c)
	}
	if c := got[3].Chip(api.WebReferrers); c != (Chip{api.WebReferrers, "gemini.google.com", ""}) {
		t.Errorf("Gemini chip %+v", c)
	}
	// The breakdown keeps every domain's numbers.
	b := google.Breakdown(api.WebReferrers)
	for _, line := range []string{"google.com  107 · 80", "google.com.tr  1 · 1", "google.fr  1 · 1"} {
		if !strings.Contains(b, line) {
			t.Errorf("breakdown %q lacks %q", b, line)
		}
	}
	if got[3].Breakdown(api.WebReferrers) != "" {
		t.Error("a row of one value has no breakdown")
	}
	if csv := CSV(api.WebReferrers, got); !strings.HasPrefix(csv, "来源,浏览量,访客\nGoogle,109,82\n直接访问,46,36\nBing,3,3\n") {
		t.Errorf("CSV %q", csv)
	}
	// Every mark is built in.
	for _, r := range got {
		if Mark(api.WebReferrers, r) == nil {
			t.Errorf("%s: no mark", r.Label)
		}
	}
	// An unknown site keeps its domain, without www.
	if g := Grouped(api.WebReferrers, []api.WebRow{{Value: "www.Example.com", Visitors: 1}, {Value: "example.com", Visitors: 2}}); len(g) != 1 ||
		g[0].Label != "example.com" || g[0].Visitors != 3 || Mark(api.WebReferrers, g[0]) != kit.IconGlobe {
		t.Errorf("unknown site %+v", g)
	}
}

func TestGroupedUTM(t *testing.T) {
	src := Grouped(api.WebUTMSource, []api.WebRow{
		{Value: "newsletter", Visitors: 9}, {Value: "google", Visitors: 5}, {Value: "Google Ads", Visitors: 4},
		{Value: "google.com", Visitors: 1}, {Value: "Newsletter ", Visitors: 2},
	})
	if len(src) != 2 || src[0].Label != "newsletter" || src[0].Visitors != 11 || src[0].Icon != "" ||
		src[1].Label != "Google" || src[1].Visitors != 10 || len(src[1].Values) != 3 {
		t.Errorf("sources %+v", src)
	}
	meta := Grouped(api.WebUTMSource, []api.WebRow{
		{Value: "ig_text_post_permalink", Visitors: 4}, {Value: "ig text post", Visitors: 1}, {Value: "ig_web_copy_link", Visitors: 2},
	})
	if len(meta) != 2 || meta[0].Label != "Threads" || meta[0].Icon != "threads" || meta[0].Visitors != 5 ||
		meta[1].Label != "Instagram" || meta[1].Visitors != 2 {
		t.Errorf("meta sources %+v", meta)
	}
	// Medium and campaign only fold case and spacing, shown as the most
	// visited spelling; different words stay apart.
	med := Grouped(api.WebUTMMedium, []api.WebRow{
		{Value: "CPC", Visitors: 3}, {Value: "cpc", Visitors: 2}, {Value: "paid search", Visitors: 2}, {Value: "paid  Search", Visitors: 1}, {Value: "ppc", Visitors: 1},
	})
	if len(med) != 3 || med[0].Label != "CPC" || med[0].Visitors != 5 || med[1].Label != "paid search" || med[1].Visitors != 3 || med[2].Label != "ppc" {
		t.Errorf("mediums %+v", med)
	}
	if c := med[0].Chip(api.WebUTMMedium); condJSON(t, c.Condition()) != `{"prop":{"kind":"event","name":"utm_medium"},"op":"in","value":["CPC","cpc"]}` {
		t.Errorf("medium chip %s", condJSON(t, c.Condition()))
	}
	if Mark(api.WebUTMCampaign, med[0]) != nil {
		t.Error("campaigns have no mark")
	}
}

func TestGroupedClients(t *testing.T) {
	br := Grouped(api.WebBrowsers, []api.WebRow{
		{Value: "Chrome", Visitors: 10}, {Value: "Safari", Visitors: 8}, {Value: "Chrome Mobile", Visitors: 3},
		{Value: "Vivaldi 6.5", Visitors: 1}, {Value: "", Visitors: 1}, {Value: "Edge", Visitors: 1},
	})
	labels := func(rs []Row) string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Label)
		}
		return strings.Join(out, ",")
	}
	if got := labels(br); got != "Chrome,Safari,Vivaldi,未知,Edge" || br[0].Visitors != 13 {
		t.Errorf("browsers %s (%d)", got, br[0].Visitors)
	}
	for _, r := range br {
		if Mark(api.WebBrowsers, r) == nil {
			t.Errorf("browser %s: no mark", r.Label)
		}
	}
	if Mark(api.WebBrowsers, br[2]) != kit.BrandIcon("browser") || Mark(api.WebBrowsers, br[4]) != kit.BrandIcon("browser") {
		t.Error("an unknown browser has the generic mark")
	}
	sys := Grouped(api.WebOS, []api.WebRow{{Value: "iOS", Visitors: 4}, {Value: "macOS", Visitors: 3}, {Value: "Windows 10", Visitors: 3}, {Value: "Windows", Visitors: 2}})
	if got := labels(sys); got != "Windows,iOS,macOS" || sys[1].Icon != "apple" || sys[2].Icon != "apple" {
		t.Errorf("systems %s", got)
	}
	dev := Grouped(api.WebDevices, []api.WebRow{{Value: "mobile", Visitors: 4}, {Value: "desktop", Visitors: 3}, {Value: "Mobile", Visitors: 1}, {Value: "", Visitors: 1}, {Value: "tv", Visitors: 1}})
	if got := labels(dev); got != "手机,桌面,未知,tv" || dev[0].Visitors != 5 || dev[0].Icon != "mobile" || dev[2].Icon != "unknown" || dev[3].Icon != "unknown" {
		t.Errorf("devices %s %+v", got, dev)
	}
	// Pages, countries and events pass through untouched.
	pg := Grouped(api.WebPages, []api.WebRow{{Value: "/A", Pageviews: 2}, {Value: "/a", Pageviews: 3}})
	if len(pg) != 2 || pg[0].Value != "/a" || Mark(api.WebPages, pg[0]) != nil {
		t.Errorf("pages %+v", pg)
	}
}

func TestBrandIconsBuiltIn(t *testing.T) {
	for _, list := range [][]Brand{
		{bGoogle, bBing, bYahoo, bDuckDuckGo, bBaidu, bYandex, bNaver, bEcosia, bBrave, bSogou, bChatGPT, bGemini, bPerplexity,
			bClaude, bCopilot, bDeepSeek, bGitHub, bNotion, bX, bReddit, bFacebook, bInstagram, bYouTube, bLinkedIn, bThreads,
			bBluesky, bHackerNews, bProductHunt, bTelegram, bDiscord, bTikTok, bPinterest, bMedium, bV2EX, bZhihu, bBilibili,
			bXiaohongshu, bWeChat},
		{bChrome, bSafari, bFirefox, bEdge, bOpera, bSamsung, bIOS, bMacOS, bWindows, bAndroid, bLinux, bChromeOS},
	} {
		for _, b := range list {
			if kit.BrandIcon(b.Icon) == nil {
				t.Errorf("%s: mark %q not built in", b.Key, b.Icon)
			}
		}
	}
	for _, id := range []string{"direct", "unknown", "browser", "desktop", "laptop", "tablet", "mobile"} {
		if kit.BrandIcon(id) == nil {
			t.Errorf("mark %q not built in", id)
		}
	}
}
