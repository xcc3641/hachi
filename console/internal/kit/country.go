package kit

import (
	"strings"

	"github.com/xcc3641/hachi/pkg/api"
)

// UnknownFlag is shown when a country code is missing, unknown, or not
// a real country/region (e.g. "", "unknown", "XX", "T1").
const UnknownFlag = "🌐"

// countryNames maps ISO 3166-1 alpha-2 codes to Chinese display names,
// matching the console's UI language.
var countryNames = map[string]string{
	"AE": "阿联酋", "AR": "阿根廷", "AT": "奥地利", "AU": "澳大利亚",
	"BD": "孟加拉国", "BE": "比利时", "BG": "保加利亚", "BH": "巴林", "BR": "巴西",
	"CA": "加拿大", "CH": "瑞士", "CL": "智利", "CN": "中国", "CO": "哥伦比亚", "CZ": "捷克",
	"DE": "德国", "DK": "丹麦",
	"EE": "爱沙尼亚", "EG": "埃及", "ES": "西班牙",
	"FI": "芬兰", "FR": "法国",
	"GB": "英国", "GR": "希腊",
	"HK": "香港", "HR": "克罗地亚", "HU": "匈牙利",
	"ID": "印度尼西亚", "IE": "爱尔兰", "IL": "以色列", "IN": "印度", "IS": "冰岛", "IT": "意大利",
	"JO": "约旦", "JP": "日本",
	"KE": "肯尼亚", "KH": "柬埔寨", "KR": "韩国", "KW": "科威特", "KZ": "哈萨克斯坦",
	"LA": "老挝", "LK": "斯里兰卡", "LT": "立陶宛", "LU": "卢森堡", "LV": "拉脱维亚",
	"MA": "摩洛哥", "MM": "缅甸", "MO": "澳门", "MX": "墨西哥", "MY": "马来西亚",
	"NG": "尼日利亚", "NL": "荷兰", "NO": "挪威", "NP": "尼泊尔", "NZ": "新西兰",
	"OM": "阿曼",
	"PE": "秘鲁", "PH": "菲律宾", "PK": "巴基斯坦", "PL": "波兰", "PT": "葡萄牙",
	"QA": "卡塔尔",
	"RO": "罗马尼亚", "RS": "塞尔维亚", "RU": "俄罗斯",
	"SA": "沙特阿拉伯", "SE": "瑞典", "SG": "新加坡", "SI": "斯洛文尼亚", "SK": "斯洛伐克",
	"TH": "泰国", "TR": "土耳其", "TW": "台湾",
	"UA": "乌克兰", "US": "美国",
	"VN": "越南",
	"ZA": "南非",
}

// isUnknownCode reports codes that mean "no country" rather than a
// real ISO 3166-1 alpha-2 country/region: empty, Cloudflare's XX / T1,
// MaxMind/ISO placeholders, and user-assigned ranges (keeping XK Kosovo).
func isUnknownCode(upper string) bool {
	switch upper {
	case "", "UNKNOWN", "XX", "ZZ", "T1", "A1", "A2", "O1", "AA",
		"(NOT SET)", "（未设置）":
		return true
	}
	if len(upper) != 2 {
		return true
	}
	a, b := upper[0], upper[1]
	if a < 'A' || a > 'Z' || b < 'A' || b > 'Z' {
		return true
	}
	// ISO 3166-1 user-assigned ranges: QM-QZ, XA-XZ (except XK Kosovo).
	if a == 'Q' && b >= 'M' && b <= 'Z' {
		return true
	}
	if a == 'X' && b != 'K' {
		return true
	}
	return false
}

// CountryFlag turns a two-letter ISO 3166-1 alpha-2 country code into
// its Unicode regional-indicator flag emoji (e.g. "JP" -> "🇯🇵").
// Missing, unknown, or non-country codes return UnknownFlag ("🌐").
func CountryFlag(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	if isUnknownCode(c) {
		return UnknownFlag
	}
	const base = rune(0x1F1E6)
	return string([]rune{base + rune(c[0]-'A'), base + rune(c[1]-'A')})
}

// CountryName is a country code in Chinese: 日本 for JP, 未知 for missing
// or unknown codes, Tor 网络 for Cloudflare's T1, else the upper-cased
// code itself.
func CountryName(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	switch c {
	case "", "UNKNOWN", "XX", "ZZ", "(NOT SET)", "（未设置）":
		return "未知"
	case "T1":
		return "Tor 网络"
	}
	if n, ok := countryNames[c]; ok {
		return n
	}
	return c
}

// CountryLabel formats a country code with its flag emoji in front of
// its localized name: "🇯🇵 日本", "🇫🇯 FJ", "🌐 未知".
func CountryLabel(code string) string {
	return CountryFlag(code) + " " + CountryName(code)
}

// CountryBreakdownLabel formats a Trends / Funnel breakdown value when
// breaking down by the country column: "$other" / "其他" stays "其他",
// while country codes and unset values get their flag prefix.
func CountryBreakdownLabel(raw string) string {
	switch strings.TrimSpace(raw) {
	case "$other", "其他":
		return "其他"
	case "", api.BreakdownNotSet, "（未设置）":
		return CountryLabel("")
	default:
		return CountryLabel(raw)
	}
}
