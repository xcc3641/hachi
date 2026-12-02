package overview

import (
	"cmp"
	"math"
	"slices"

	"github.com/xcc3641/hachi/console/internal/kit"
	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// PlatformRow is one platform's range-unique active users and share within
// its source (App or Web).
type PlatformRow struct {
	Raw       string  // representative raw breakdown key for icon lookup
	Label     string  // canonical display label from kit.PlatformBreakdownLabel
	Users     float64 // distinct active users over the selected range
	Share     float64 // ratio in [0, 1] against its source's total active users
	IsSpecial bool    // true for "（未设置）" and "其他"
}

// PlatformSplit is the active-user distribution separated strictly by source
// (D33): App platforms never mix with Web visitors in totals or shares.
type PlatformSplit struct {
	AppTotal   float64       // distinct App active users over the range
	App        []PlatformRow // App platforms, sorted by Users desc (specials last)
	AppOverlap float64       // max(0, sum(App.Users) - AppTotal) when cross-platform users exist
	WebTotal   float64       // distinct Web visitors over the range
	HasWeb     bool          // whether Web had active users in the range
}

type platformBucket struct {
	raw     string
	label   string
	users   float64
	values  []float64
	special int // 0 normal, 1 unset, 2 other
}

func specialRank(label string) int {
	switch label {
	case "（未设置）":
		return 1
	case "其他":
		return 2
	default:
		return 0
	}
}

// BuildPlatformSplit extracts the range-unique active user distribution from a
// platform-breakdown trends response and an optional overall (unbroken or
// source-broken) trends response. App and Web are always kept separate.
func BuildPlatformSplit(byPlatform, overall *api.TrendsResponse, src api.Source) PlatformSplit {
	var out PlatformSplit

	// Determine exact range-unique totals from overall when available.
	var exactApp, exactWeb float64
	var hasExactApp, hasExactWeb bool
	if overall != nil {
		switch src {
		case api.SourceApp:
			if len(overall.Series) > 0 && overall.Series[0].Total >= 0 {
				exactApp, hasExactApp = overall.Series[0].Total, true
			}
		case api.SourceWeb:
			if len(overall.Series) > 0 && overall.Series[0].Total >= 0 {
				exactWeb, hasExactWeb = overall.Series[0].Total, true
			}
		default: // nav.SourceAll (broken down by source)
			if s := bySource(overall, api.SourceApp); s != nil {
				exactApp, hasExactApp = s.Total, true
			}
			if s := bySource(overall, api.SourceWeb); s != nil {
				exactWeb, hasExactWeb = s.Total, true
			}
		}
	}

	appAcc := map[string]*platformBucket{}
	var webFromPlatform float64
	if byPlatform != nil {
		for _, sr := range byPlatform.Series {
			if sr.Total <= 0 || math.IsNaN(sr.Total) {
				continue
			}
			if api.SourceOfPlatform(sr.Breakdown) == api.SourceWeb {
				if src != api.SourceApp {
					webFromPlatform += sr.Total
				}
				continue
			}
			if src == api.SourceWeb {
				continue
			}
			label := kit.PlatformBreakdownLabel(sr.Breakdown)
			b := appAcc[label]
			if b == nil {
				b = &platformBucket{
					raw:     sr.Breakdown,
					label:   label,
					special: specialRank(label),
				}
				appAcc[label] = b
			}
			b.users += sr.Total
		}
	}

	// Build sorted App rows.
	buckets := make([]*platformBucket, 0, len(appAcc))
	var appSum float64
	for _, b := range appAcc {
		if b.users <= 0 {
			continue
		}
		buckets = append(buckets, b)
		appSum += b.users
	}
	sortPlatformBuckets(buckets)

	if hasExactApp && exactApp > 0 {
		out.AppTotal = exactApp
		if appSum > exactApp {
			out.AppOverlap = appSum - exactApp
		}
	} else {
		out.AppTotal = appSum
	}

	denom := out.AppTotal
	if denom <= 0 {
		denom = appSum
	}
	if len(buckets) > 0 {
		out.App = make([]PlatformRow, len(buckets))
		for i, b := range buckets {
			share := 0.0
			if denom > 0 {
				share = math.Min(1, math.Max(0, b.users/denom))
			}
			out.App[i] = PlatformRow{
				Raw:       b.raw,
				Label:     b.label,
				Users:     b.users,
				Share:     share,
				IsSpecial: b.special > 0,
			}
		}
	}

	// Web total (kept strictly separate from App).
	if src != api.SourceApp {
		switch {
		case hasExactWeb && exactWeb > 0:
			out.WebTotal = exactWeb
			out.HasWeb = true
		case webFromPlatform > 0:
			out.WebTotal = webFromPlatform
			out.HasWeb = true
		}
	}

	return out
}

// NormalizePlatformTrends prepares a platform-breakdown trends response for
// LineChart: normalizes platform labels, merges duplicate canonical labels,
// optionally filters out Web (when onlyApp is true), drops empty series, and
// sorts identically to BuildPlatformSplit so line colors match bar colors.
func NormalizePlatformTrends(r *api.TrendsResponse, onlyApp bool) api.TrendsResponse {
	if r == nil {
		return api.TrendsResponse{}
	}
	n := len(r.BucketsMs)
	acc := map[string]*platformBucket{}
	for _, sr := range r.Series {
		if onlyApp && api.SourceOfPlatform(sr.Breakdown) == api.SourceWeb {
			continue
		}
		hasPositive := sr.Total > 0
		if !hasPositive {
			for _, v := range sr.Values {
				if v > 0 && !math.IsNaN(v) {
					hasPositive = true
					break
				}
			}
		}
		if !hasPositive {
			continue
		}
		label := kit.PlatformBreakdownLabel(sr.Breakdown)
		b := acc[label]
		if b == nil {
			b = &platformBucket{
				raw:     sr.Breakdown,
				label:   label,
				values:  make([]float64, n),
				special: specialRank(label),
			}
			acc[label] = b
		}
		if !math.IsNaN(sr.Total) {
			b.users += sr.Total
		}
		for i := 0; i < n && i < len(sr.Values); i++ {
			if !math.IsNaN(sr.Values[i]) {
				b.values[i] += sr.Values[i]
			}
		}
	}

	buckets := make([]*platformBucket, 0, len(acc))
	for _, b := range acc {
		buckets = append(buckets, b)
	}
	sortPlatformBuckets(buckets)

	series := make([]api.TrendSeries, len(buckets))
	for i, b := range buckets {
		series[i] = api.TrendSeries{
			Breakdown: b.label,
			Values:    b.values,
			Total:     b.users,
		}
	}
	return api.TrendsResponse{
		Interval:  r.Interval,
		BucketsMs: slices.Clone(r.BucketsMs),
		Series:    series,
	}
}

func sortPlatformBuckets(buckets []*platformBucket) {
	slices.SortStableFunc(buckets, func(a, b *platformBucket) int {
		if c := cmp.Compare(a.special, b.special); c != 0 {
			return c
		}
		if c := cmp.Compare(b.users, a.users); c != 0 {
			return c
		}
		return cmp.Compare(a.label, b.label)
	})
}

// FormatShare writes a platform share in [0, 1] as a concise percentage:
// values under 0.1% (but positive) render as "<0.1%", others with 1 decimal.
func FormatShare(share float64) string {
	if math.IsNaN(share) || math.IsInf(share, 0) || share <= 0 {
		return "0.0%"
	}
	if share < 0.001 {
		return "<0.1%"
	}
	if share >= 1 {
		return "100%"
	}
	return widgets.FormatPercent(share, 1)
}
