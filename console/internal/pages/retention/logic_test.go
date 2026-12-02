package retention

import (
	"strings"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestDefaultStartEvent(t *testing.T) {
	if got := DefaultStartEvent([]string{"clip_export", "app_open", "capture_start"}); got != "app_open" {
		t.Errorf("got %q, want app_open", got)
	}
	if got := DefaultStartEvent([]string{"$exception", "capture_start"}); got != "capture_start" {
		t.Errorf("got %q, want capture_start", got)
	}
	if got := DefaultStartEvent(nil); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestBuildRetentionInsight(t *testing.T) {
	r := api.RetentionResponse{
		Interval: api.IntervalDay,
		Cohorts:  []api.RetentionCohort{{Users: 100, Retained: []int64{100, 52}}},
		Breakdowns: []api.RetentionGroup{
			{Breakdown: "ios", Cohorts: []api.RetentionCohort{{Users: 60, Retained: []int64{60, 36}}}},
			{Breakdown: "android", Cohorts: []api.RetentionCohort{{Users: 40, Retained: []int64{40, 16}}}},
		},
	}
	got := BuildRetentionInsight(r, "天", func(s string) string {
		if s == "ios" {
			return "iOS"
		}
		return "Android"
	})
	if !strings.Contains(got, "iOS 第 1 天留存 60.0%") || !strings.Contains(got, "高于 Android（40.0%）+20.0 个百分点") || !strings.Contains(got, "总体第 1 天 52.0%") {
		t.Fatalf("unexpected insight: %q", got)
	}
}
