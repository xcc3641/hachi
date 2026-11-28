package web

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// The pure half of the page: numbers in words, the ranking rows as
// filters, the filter chips, CSV. Tested in logic_test.go.

// FormatDuration writes a visit's length: 0s, 45s, 1m 23s, 2h 05m.
func FormatDuration(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	s := ms / 1000
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %02dm", s/3600, s%3600/60)
}

// IntervalFor is the series' bucket for a range: by the hour up to two
// days, else by the day (the only two the web query takes).
func IntervalFor(span time.Duration) api.Interval {
	if span <= 48*time.Hour {
		return api.IntervalHour
	}
	return api.IntervalDay
}

// Stat is one headline card in words.
type Stat struct {
	Title, Value string
	Delta        string // "▲ 12.0%", "▼ 3.1 个百分点"; empty when there is nothing to compare with
	Sign         int    // 1 up, -1 down, 0 flat
	LowerBetter  bool   // a rise is bad (bounce rate)
}

// Good says whether the change is good news (for its color).
func (s Stat) Good() bool {
	if s.LowerBetter {
		return s.Sign < 0
	}
	return s.Sign > 0
}

// Stats are the five headline cards: pageviews, visitors, visits, bounce
// rate, average visit, each against the period before. A previous period
// of 0 shows no change (no division by zero); the bounce rate and the
// average visit of a previous period without visits are not compared.
func Stats(cur, prev api.WebSummary) []Stat {
	count := func(title string, c, p int64) Stat {
		d, s := widgets.DeltaText(float64(c), float64(p), widgets.Count)
		return Stat{Title: title, Value: widgets.StatValue(float64(c), widgets.Count), Delta: d, Sign: s}
	}
	noVisits := prev.Visits == 0
	bounce := Stat{Title: "跳出率", Value: widgets.Percent.Full(cur.BounceRate), LowerBetter: true}
	if cur.Visits == 0 {
		bounce.Value = "—"
	}
	if !noVisits && cur.Visits > 0 {
		bounce.Delta, bounce.Sign = widgets.DeltaText(cur.BounceRate, prev.BounceRate, widgets.Percent)
	}
	visit := Stat{Title: "平均访问时长", Value: FormatDuration(cur.AvgVisitMs)}
	if !noVisits {
		visit.Delta, visit.Sign = widgets.DeltaText(float64(cur.AvgVisitMs), float64(prev.AvgVisitMs), widgets.Count)
	}
	return []Stat{
		count("浏览量", cur.Pageviews, prev.Pageviews),
		count("访客", cur.Visitors, prev.Visitors),
		count("访问次数", cur.Visits, prev.Visits),
		bounce,
		visit,
	}
}

// Floats is a series as chart values.
func Floats(v []int64) []float64 {
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = float64(x)
	}
	return out
}

// SplitCharts says whether pageviews and visitors are too far apart to
// share an axis (the visitors' line would lie flat on the bottom): their
// peaks differ more than tenfold.
func SplitCharts(pageviews, visitors []int64) bool {
	var a, b int64
	for _, x := range pageviews {
		a = max(a, x)
	}
	for _, x := range visitors {
		b = max(b, x)
	}
	if a == 0 || b == 0 {
		return false
	}
	return a > 10*b || b > 10*a
}

// countryNames are the common countries in Chinese; others show their
// code.
var countryNames = map[string]string{
	"JP": "日本", "CN": "中国", "TW": "台湾", "HK": "香港", "MO": "澳门", "KR": "韩国",
	"US": "美国", "CA": "加拿大", "MX": "墨西哥", "BR": "巴西", "AR": "阿根廷",
	"GB": "英国", "DE": "德国", "FR": "法国", "IT": "意大利", "ES": "西班牙", "PT": "葡萄牙",
	"NL": "荷兰", "BE": "比利时", "CH": "瑞士", "AT": "奥地利", "SE": "瑞典", "NO": "挪威",
	"DK": "丹麦", "FI": "芬兰", "PL": "波兰", "IE": "爱尔兰", "RU": "俄罗斯", "UA": "乌克兰",
	"TR": "土耳其", "IN": "印度", "ID": "印度尼西亚", "TH": "泰国", "VN": "越南",
	"MY": "马来西亚", "SG": "新加坡", "PH": "菲律宾", "AU": "澳大利亚", "NZ": "新西兰",
	"AE": "阿联酋", "SA": "沙特阿拉伯", "IL": "以色列", "EG": "埃及", "ZA": "南非",
}

// CountryName is a country code in words: 日本 for JP, the code itself
// for one not listed, 未知 for none.
func CountryName(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	if c == "" {
		return "未知"
	}
	if n, ok := countryNames[c]; ok {
		return n
	}
	return c
}

var deviceNames = map[string]string{"desktop": "桌面", "laptop": "笔记本", "tablet": "平板", "mobile": "手机"}

// Label is a ranking value as a row shows it.
func Label(kind api.WebRanking, value string) string {
	switch {
	case kind == api.WebReferrers && value == "":
		return "直接访问"
	case kind == api.WebCountries:
		if value == "" {
			return "未知"
		}
		if n := CountryName(value); n != strings.ToUpper(value) {
			return strings.ToUpper(value) + " " + n
		}
		return strings.ToUpper(value)
	case value == "":
		return "未知"
	case kind == api.WebDevices:
		if n, ok := deviceNames[value]; ok {
			return n
		}
	}
	return value
}

// Title is a ranking's name.
func Title(kind api.WebRanking) string {
	switch kind {
	case api.WebPages:
		return "页面"
	case api.WebReferrers:
		return "来源"
	case api.WebUTMSource:
		return "UTM 来源"
	case api.WebUTMMedium:
		return "UTM 媒介"
	case api.WebUTMCampaign:
		return "UTM 活动"
	case api.WebCountries:
		return "国家"
	case api.WebBrowsers:
		return "浏览器"
	case api.WebOS:
		return "系统"
	case api.WebDevices:
		return "设备"
	case api.WebEvents:
		return "自定义事件"
	}
	return string(kind)
}

// propOf is the property a ranking groups by (wire.md §12.3).
func propOf(kind api.WebRanking) api.PropRef {
	switch kind {
	case api.WebPages:
		return api.PropRef{Kind: api.PropEvent, Name: "path"}
	case api.WebReferrers:
		return api.PropRef{Kind: api.PropEvent, Name: "referrer_domain"}
	case api.WebUTMSource, api.WebUTMMedium, api.WebUTMCampaign:
		return api.PropRef{Kind: api.PropEvent, Name: string(kind)}
	case api.WebCountries:
		return api.PropRef{Kind: api.PropColumn, Name: api.ColumnCountry}
	case api.WebBrowsers:
		return api.PropRef{Kind: api.PropEvent, Name: "browser"}
	case api.WebOS:
		return api.PropRef{Kind: api.PropEvent, Name: "os"}
	case api.WebDevices:
		return api.PropRef{Kind: api.PropEvent, Name: "device"}
	case api.WebEvents:
		return api.PropRef{Kind: api.PropColumn, Name: api.ColumnName}
	}
	return api.PropRef{}
}

// Chip is one filter from a clicked ranking row.
type Chip struct {
	Kind  api.WebRanking
	Value string
}

// Text is the chip's words: 页面 = /pricing.
func (c Chip) Text() string { return Title(c.Kind) + " = " + Label(c.Kind, c.Value) }

// Condition is the chip on the common filter model. An empty value is
// the row of 直接访问 / 未知: referrer_domain is always written (""), as
// columns are, so it is = ""; any other event property is not set.
func (c Chip) Condition() api.Condition {
	p := propOf(c.Kind)
	if c.Value == "" && p.Kind == api.PropEvent && c.Kind != api.WebReferrers {
		return api.Condition{Prop: p, Op: api.OpIsNotSet}
	}
	return api.Condition{Prop: p, Op: api.OpEq, Value: api.JSONValue(c.Value)}
}

// Chips are the page's filters, ANDed.
type Chips []Chip

// Add puts a chip in, replacing the one on the same property (two values
// of one property ANDed would match nothing); the UTM rankings each have
// their own property.
func (cs Chips) Add(c Chip) Chips {
	out := make(Chips, 0, len(cs)+1)
	p := propOf(c.Kind)
	replaced := false
	for _, x := range cs {
		if propOf(x.Kind) == p {
			if !replaced {
				out = append(out, c)
				replaced = true
			}
			continue
		}
		out = append(out, x)
	}
	if !replaced {
		out = append(out, c)
	}
	return out
}

// Remove takes chip i out.
func (cs Chips) Remove(i int) Chips {
	if i < 0 || i >= len(cs) {
		return cs
	}
	out := make(Chips, 0, len(cs)-1)
	out = append(out, cs[:i]...)
	return append(out, cs[i+1:]...)
}

// Has says whether the row is the filter already.
func (cs Chips) Has(c Chip) bool {
	for _, x := range cs {
		if x == c {
			return true
		}
	}
	return false
}

// Where is the chips as the filter's conditions.
func (cs Chips) Where() []api.Condition {
	var out []api.Condition
	for _, c := range cs {
		out = append(out, c.Condition())
	}
	return out
}

// Key changes with what the chips query.
func (cs Chips) Key() string {
	b, _ := json.Marshal(cs.Where())
	return string(b)
}

// Request is the page's one query: every ranking up to more (the 显示更多
// rows), so expanding a block asks nothing.
func Request(project string, fromMs, toMs int64, tz string, iv api.Interval, chips Chips, more int) api.WebRequest {
	req := api.WebRequest{
		Filter:   api.Filter{Project: project, FromMs: fromMs, ToMs: toMs, TZ: tz, Where: chips.Where()},
		Interval: iv,
	}
	for _, k := range api.WebRankings {
		req.Top = append(req.Top, api.WebTop{Kind: k, Limit: more})
	}
	return req
}

// Ranking is the rows of one kind in r; nil when r has none.
func Ranking(r *api.WebResponse, kind api.WebRanking) []api.WebRow {
	if r == nil {
		return nil
	}
	for _, x := range r.Rankings {
		if x.Kind == kind {
			return x.Rows
		}
	}
	return nil
}

// NoCountry says whether a countries ranking has visits but no country
// on any of them: the requests did not come through Cloudflare.
func NoCountry(rows []api.WebRow) bool {
	if len(rows) == 0 {
		return false
	}
	for _, r := range rows {
		if r.Value != "" {
			return false
		}
	}
	return true
}

// Measure is what a row's bar and first number show: events for the
// events ranking, pageviews for pages, else visitors (each ranking's own
// order).
func Measure(kind api.WebRanking, r api.WebRow) int64 {
	switch kind {
	case api.WebEvents:
		return r.Events
	case api.WebPages:
		return r.Pageviews
	}
	return r.Visitors
}

// Share is each row's bar length in 0..1 against the longest.
func Share(kind api.WebRanking, rows []api.WebRow) []float64 {
	var hi int64
	for _, r := range rows {
		hi = max(hi, Measure(kind, r))
	}
	out := make([]float64, len(rows))
	for i, r := range rows {
		if hi > 0 {
			out[i] = float64(Measure(kind, r)) / float64(hi)
		}
	}
	return out
}

// Columns are a ranking's number columns: 浏览量 and 访客, or 次数 and 访客
// for custom events.
func Columns(kind api.WebRanking) (string, string) {
	if kind == api.WebEvents {
		return "次数", "访客"
	}
	return "浏览量", "访客"
}

// First is a row's first number (pageviews, or the events' count).
func First(kind api.WebRanking, r api.WebRow) int64 {
	if kind == api.WebEvents {
		return r.Events
	}
	return r.Pageviews
}

// CSV writes a ranking as 值,浏览量,访客 (次数 for custom events), values
// as the rows show them.
func CSV(kind api.WebRanking, rows []api.WebRow) string {
	a, b := Columns(kind)
	var sb strings.Builder
	sb.WriteString(csvField(Title(kind)) + "," + a + "," + b + "\n")
	for _, r := range rows {
		fmt.Fprintf(&sb, "%s,%d,%d\n", csvField(Label(kind, r.Value)), First(kind, r), r.Visitors)
	}
	return sb.String()
}

func csvField(s string) string {
	if strings.ContainsAny(s, ",\"\n\r") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// Empty says whether r counted nothing at all.
func Empty(r *api.WebResponse) bool {
	return r == nil || (r.Summary.Pageviews == 0 && r.Summary.Events == 0 && r.Summary.Visits == 0)
}
