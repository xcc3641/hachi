package widgets

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/xcc3641/hachi/pkg/api"
)

// Axis is the x of a line or bar chart: time buckets (Ms, Interval, TZ),
// or, when Ms is empty, categories (Labels).
type Axis struct {
	Ms       []int64 // bucket starts, UTC ms, cut in TZ
	Interval api.Interval
	TZ       *time.Location // nil is UTC
	Labels   []string
}

// Len is the number of buckets.
func (a Axis) Len() int {
	if len(a.Ms) > 0 {
		return len(a.Ms)
	}
	return len(a.Labels)
}

// Title names bucket i in full, as a tooltip's title.
func (a Axis) Title(i int) string {
	if len(a.Ms) > 0 {
		return BucketTitle(a.Ms[i], a.Interval, a.TZ)
	}
	return a.Labels[i]
}

// ticks labels the axis for buckets slot DIPs apart.
func (a Axis) ticks(slot float32) []XTick {
	if len(a.Ms) > 0 {
		return TimeTicks(a.Ms, a.Interval, a.TZ, slot)
	}
	k := thinEvery(a.Labels, slot, tickFont)
	var out []XTick
	for i := 0; i < len(a.Labels); i += k {
		out = append(out, XTick{i, a.Labels[i]})
	}
	return out
}

// Series is one named row of values aligned with the axis; NaN is a
// missing value (the line breaks there). Total is the whole range's
// value, as the server gives it (unique users are not the sum).
// Color, when non-zero, pins the series to a semantic color (e.g. a
// platform color) instead of its positional palette color.
type Series struct {
	Name   string
	Values []float64
	Total  float64
	Color  ui.Color
}

// at is the value of bucket i, NaN past the end.
func (s Series) at(i int) float64 {
	if i < len(s.Values) {
		return s.Values[i]
	}
	return math.NaN()
}

// LineData is what a line chart shows: up to MaxSeries series on one y
// axis from 0. Series of different orders of magnitude go in separate
// charts, not on a second axis.
type LineData struct {
	Title  string
	Icon   *ui.SVG
	X      Axis
	Series []Series
	// Compare is the previous period, drawn dashed in its series' color:
	// Compare[k] goes with Series[k], bucket by bucket (WithCompare).
	Compare     []Series
	CompareName string // "上一周期" when empty
	Kind        Kind
	Area        bool    // fill under the lines
	Height      float32 // of the plot; 0 is 220
}

// WithCompare returns d with prev's series as its comparison, matched by
// name (else by position) and cut or padded to d's buckets.
func (d LineData) WithCompare(prev LineData) LineData {
	n := d.X.Len()
	byName := map[string]Series{}
	for _, s := range prev.Series {
		byName[s.Name] = s
	}
	d.Compare = make([]Series, len(d.Series))
	for k, s := range d.Series {
		p, ok := byName[s.Name]
		if !ok && k < len(prev.Series) && len(prev.Series) == len(d.Series) {
			p, ok = prev.Series[k], true
		}
		vals := make([]float64, n)
		for i := range vals {
			vals[i] = math.NaN()
			if ok {
				vals[i] = p.at(i)
			}
		}
		d.Compare[k] = Series{Name: s.Name, Values: vals, Total: p.Total}
	}
	return d
}

// Bars is d as a bar chart.
func (d LineData) Bars(stacked bool) BarData {
	return BarData{Title: d.Title, Icon: d.Icon, X: d.X, Series: d.Series, Stacked: stacked, Kind: d.Kind, Height: d.Height}
}

// BarData is what a bar chart shows: a band per bucket, and one series
// or several side by side as a stack (Stacked).
type BarData struct {
	Title   string
	Icon    *ui.SVG
	X       Axis
	Series  []Series
	Stacked bool
	Kind    Kind
	Height  float32 // of the plot; 0 is 220
}

// RankData is a horizontal bar per item, longest first, as a top N.
type RankData struct {
	Title string
	Icon  *ui.SVG
	Items []RankItem
	Kind  Kind
}

// RankItem is one bar of a ranking; Note is shown after its value.
type RankItem struct {
	Label string
	Value float64
	Note  string
}

// FunnelData is ordered steps and how many people reached each.
// Groups are the same steps per breakdown value; v1 draws Steps only.
type FunnelData struct {
	Title  string
	Steps  []FunnelStep
	Groups []FunnelGroup
}

// FunnelStep is one step of a funnel.
type FunnelStep struct {
	Name             string
	Users            int64
	MedianMsFromPrev int64 // 0 on step 1 and when unknown
}

// FunnelGroup is a funnel for one breakdown value.
type FunnelGroup struct {
	Name  string
	Steps []FunnelStep
}

// StepStat is a funnel step's numbers. Ratios are NaN where the step they
// divide by has no one.
type StepStat struct {
	Users     int64
	FromPrev  float64 // users / users of the step before; 1 on step 1
	FromFirst float64 // users / users of step 1
	Dropped   int64   // users of the step before who did not get here
}

// FunnelStats works out every step's conversion and drop.
func FunnelStats(steps []FunnelStep) []StepStat {
	out := make([]StepStat, len(steps))
	if len(steps) == 0 {
		return out
	}
	first := steps[0].Users
	for i, s := range steps {
		st := StepStat{Users: s.Users, FromPrev: 1, FromFirst: ratio(s.Users, first)}
		if i > 0 {
			p := steps[i-1].Users
			st.FromPrev = ratio(s.Users, p)
			st.Dropped = max(0, p-s.Users)
		}
		out[i] = st
	}
	return out
}

func ratio(a, b int64) float64 {
	if b <= 0 {
		return math.NaN()
	}
	return float64(a) / float64(b)
}

// RetentionData is a cohort table: who started in each bucket and how
// many of them came back in each period after.
type RetentionData struct {
	Title    string
	Interval api.Interval // day | week
	Rows     []RetentionRow
	Periods  int       // columns: 0 … Periods-1
	Average  []float64 // per period, weighted by cohort size; NaN for none
}

// RetentionRow is one cohort. Retained is shorter for cohorts whose
// later periods have not come yet.
type RetentionRow struct {
	Label    string
	StartMs  int64
	Users    int64
	Retained []int64
}

// Rate is the share of the cohort back in period k, and whether that
// period has come.
func (r RetentionRow) Rate(k int) (float64, bool) {
	if k >= len(r.Retained) {
		return 0, false
	}
	return ratio(r.Retained[k], r.Users), true
}

// WeightedAverage is each period's retention over the cohorts that have
// reached it, weighted by their size: Σ retained / Σ users. NaN where no
// cohort with users has.
func WeightedAverage(rows []RetentionRow, periods int) []float64 {
	out := make([]float64, periods)
	for k := range out {
		var back, users int64
		for _, r := range rows {
			if k < len(r.Retained) && r.Users > 0 {
				back += r.Retained[k]
				users += r.Users
			}
		}
		out[k] = ratio(back, users)
	}
	return out
}

// CrashFreeData is crash-free users per app version.
type CrashFreeData struct {
	Rows []CrashFreeRow
	// Overall is 1 − Σ crashed / Σ users over the versions (a person on
	// two versions counts twice, so it is close, not exact); NaN when
	// none has users.
	Overall        float64
	Users, Crashed int64
}

// CrashFreeRow is one version.
type CrashFreeRow struct {
	Version string // "1.5.1 (27)"
	Users   int64
	Crashed int64
	Rate    float64 // NaN when unknown (no users)
}

// Ranking is the versions by crashed users, most first, for RankBars.
func (d CrashFreeData) Ranking() RankData {
	items := make([]RankItem, 0, len(d.Rows))
	for _, r := range d.Rows {
		items = append(items, RankItem{
			Label: r.Version,
			Value: float64(r.Crashed),
			Note:  "无崩溃 " + Percent.Full(r.Rate),
		})
	}
	sortRank(items)
	return RankData{Title: "崩溃用户 · 按版本", Items: items, Kind: Count}
}

func sortRank(items []RankItem) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j].Value > items[j-1].Value; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}
