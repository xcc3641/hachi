package funnel

import (
	"reflect"
	"strings"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestRecommendedSteps(t *testing.T) {
	got := RecommendedSteps([]string{"$exception", "capture_start", "app_open", "clip_export", "purchase"})
	want := []string{"app_open", "capture_start", "clip_export"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if RecommendedSteps([]string{"only_one"}) != nil {
		t.Error("expected nil for <2 events")
	}
}

func TestBuildFunnelInsight(t *testing.T) {
	steps := []api.FunnelStepResult{
		{Event: "app_open", Users: 1000},
		{Event: "capture_start", Users: 700},
		{Event: "clip_export", Users: 210},
	}
	got := BuildFunnelInsight(steps)
	if !strings.Contains(got, "总转化 21.0%") || !strings.Contains(got, "最大流失在「capture_start → clip_export」（流失 70.0%）") {
		t.Fatalf("unexpected funnel insight: %q", got)
	}
}
