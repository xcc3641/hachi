package overview

import (
	"math"
	"testing"

	"github.com/xcc3641/hachi/console/internal/nav"
	"github.com/xcc3641/hachi/pkg/api"
)

func TestBuildPlatformSplit_AppOnly(t *testing.T) {
	byPlat := &api.TrendsResponse{
		Interval:  api.IntervalDay,
		BucketsMs: []int64{1000, 2000},
		Series: []api.TrendSeries{
			{Breakdown: "android", Values: []float64{300, 320}, Total: 480},
			{Breakdown: "ios", Values: []float64{10, 40}, Total: 120},
			{Breakdown: "$not_set", Values: []float64{1, 1}, Total: 2},
			{Breakdown: "web", Values: []float64{999, 999}, Total: 1500}, // must be ignored under SourceApp
		},
	}
	overall := &api.TrendsResponse{
		Interval:  api.IntervalDay,
		BucketsMs: []int64{1000, 2000},
		Series:    []api.TrendSeries{{Values: []float64{311, 361}, Total: 600}},
	}

	got := BuildPlatformSplit(byPlat, overall, api.SourceApp)
	if got.AppTotal != 600 {
		t.Fatalf("AppTotal = %v, want 600", got.AppTotal)
	}
	if got.AppOverlap != 2 {
		t.Fatalf("AppOverlap = %v, want 2", got.AppOverlap)
	}
	if got.HasWeb || got.WebTotal != 0 {
		t.Fatalf("Web should be excluded under SourceApp: HasWeb=%v WebTotal=%v", got.HasWeb, got.WebTotal)
	}
	if len(got.App) != 3 {
		t.Fatalf("len(App) = %d, want 3", len(got.App))
	}
	// Sorted descending by Users, special ("（未设置）") last.
	if got.App[0].Label != "Android" || got.App[0].Users != 480 || math.Abs(got.App[0].Share-0.8) > 1e-9 {
		t.Errorf("row[0] = %+v", got.App[0])
	}
	if got.App[1].Label != "iOS" || got.App[1].Users != 120 || math.Abs(got.App[1].Share-0.2) > 1e-9 {
		t.Errorf("row[1] = %+v", got.App[1])
	}
	if got.App[2].Label != "（未设置）" || !got.App[2].IsSpecial || got.App[2].Users != 2 {
		t.Errorf("row[2] = %+v", got.App[2])
	}
}

func TestBuildPlatformSplit_AllSeparatesAppAndWeb(t *testing.T) {
	byPlat := &api.TrendsResponse{
		Interval: api.IntervalDay,
		Series: []api.TrendSeries{
			{Breakdown: "web", Total: 3000},
			{Breakdown: "ios", Total: 600},
			{Breakdown: "android", Total: 400},
		},
	}
	overall := &api.TrendsResponse{
		Interval: api.IntervalDay,
		Series: []api.TrendSeries{
			{Breakdown: "app", Total: 1000},
			{Breakdown: "web", Total: 3000},
		},
	}

	got := BuildPlatformSplit(byPlat, overall, nav.SourceAll)
	if got.AppTotal != 1000 || got.WebTotal != 3000 || !got.HasWeb {
		t.Fatalf("totals mismatch: %+v", got)
	}
	if len(got.App) != 2 {
		t.Fatalf("len(App) = %d, want 2 (Web must not be in App)", len(got.App))
	}
	// Shares must be relative to AppTotal (1000), NOT App+Web (4000).
	if got.App[0].Label != "iOS" || math.Abs(got.App[0].Share-0.6) > 1e-9 {
		t.Errorf("iOS share = %+v, want 0.6", got.App[0])
	}
	if got.App[1].Label != "Android" || math.Abs(got.App[1].Share-0.4) > 1e-9 {
		t.Errorf("Android share = %+v, want 0.4", got.App[1])
	}
}

func TestBuildPlatformSplit_WebOnlyProjectUnderAll(t *testing.T) {
	// Mimics a project whose App has not launched yet: only Web has traffic.
	byPlat := &api.TrendsResponse{
		Series: []api.TrendSeries{{Breakdown: "web", Total: 420}},
	}
	overall := &api.TrendsResponse{
		Series: []api.TrendSeries{{Breakdown: "web", Total: 420}},
	}
	got := BuildPlatformSplit(byPlat, overall, nav.SourceAll)
	if got.AppTotal != 0 || len(got.App) != 0 {
		t.Fatalf("expected empty App, got %+v", got)
	}
	if !got.HasWeb || got.WebTotal != 420 {
		t.Fatalf("expected Web=420, got %+v", got)
	}
}

func TestBuildPlatformSplit_MergesCanonicalVariantsAndSortsSpecialsLast(t *testing.T) {
	byPlat := &api.TrendsResponse{
		Series: []api.TrendSeries{
			{Breakdown: "$other", Total: 500},
			{Breakdown: "$not_set", Total: 600},
			{Breakdown: "ios", Total: 50},
			{Breakdown: "iOS", Total: 30},
			{Breakdown: "android", Total: 80},
			{Breakdown: "macos", Total: 0}, // zero dropped
		},
	}
	got := BuildPlatformSplit(byPlat, nil, api.SourceApp)
	if len(got.App) != 4 {
		t.Fatalf("len(App) = %d, want 4: %+v", len(got.App), got.App)
	}
	// Android (80) and iOS (80) tie -> alphabetical ("Android" before "iOS");
	// then "（未设置）" (600), then "其他" (500), regardless of their higher totals.
	wantLabels := []string{"Android", "iOS", "（未设置）", "其他"}
	for i, w := range wantLabels {
		if got.App[i].Label != w {
			t.Errorf("App[%d].Label = %q, want %q (all: %+v)", i, got.App[i].Label, w, got.App)
		}
	}
	if got.App[1].Users != 80 {
		t.Errorf("merged iOS users = %v, want 80", got.App[1].Users)
	}
}

func TestNormalizePlatformTrends(t *testing.T) {
	in := &api.TrendsResponse{
		Interval:  api.IntervalDay,
		BucketsMs: []int64{1000, 2000, 3000},
		Series: []api.TrendSeries{
			{Breakdown: "web", Values: []float64{100, 200, 300}, Total: 500},
			{Breakdown: "ios", Values: []float64{5, 10, 20}, Total: 30},
			{Breakdown: "iOS", Values: []float64{1, 2, 3}, Total: 5},
			{Breakdown: "android", Values: []float64{40, 50, 60}, Total: 100},
			{Breakdown: "$other", Values: []float64{2, 2, 2}, Total: 4},
			{Breakdown: "linux", Values: []float64{0, 0, 0}, Total: 0},
		},
	}

	appOnly := NormalizePlatformTrends(in, true)
	if len(appOnly.Series) != 3 {
		t.Fatalf("appOnly len = %d, want 3: %+v", len(appOnly.Series), appOnly.Series)
	}
	if appOnly.Series[0].Breakdown != "Android" || appOnly.Series[0].Total != 100 {
		t.Errorf("series[0] = %+v", appOnly.Series[0])
	}
	if appOnly.Series[1].Breakdown != "iOS" || appOnly.Series[1].Total != 35 || appOnly.Series[1].Values[2] != 23 {
		t.Errorf("series[1] = %+v", appOnly.Series[1])
	}
	if appOnly.Series[2].Breakdown != "其他" || appOnly.Series[2].Total != 4 {
		t.Errorf("series[2] = %+v", appOnly.Series[2])
	}

	withWeb := NormalizePlatformTrends(in, false)
	if len(withWeb.Series) != 4 || withWeb.Series[0].Breakdown != "Web" {
		t.Fatalf("withWeb = %+v", withWeb.Series)
	}
}

func TestFormatShare(t *testing.T) {
	cases := []struct {
		in   float64
		want string
	}{
		{0, "0.0%"},
		{-0.1, "0.0%"},
		{math.NaN(), "0.0%"},
		{0.0004, "<0.1%"},
		{0.001, "0.1%"},
		{0.3456, "34.6%"},
		{0.6544, "65.4%"},
		{1.0, "100%"},
		{1.05, "100%"},
	}
	for _, tc := range cases {
		if got := FormatShare(tc.in); got != tc.want {
			t.Errorf("FormatShare(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
