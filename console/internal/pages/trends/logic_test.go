package trends

import (
	"strings"
	"testing"
	"time"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestBuildTrendsInsight(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Tokyo")
	day1 := time.Date(2026, 12, 1, 0, 0, 0, 0, loc).UnixMilli()
	day2 := time.Date(2026, 12, 2, 0, 0, 0, 0, loc).UnixMilli()
	r := &api.TrendsResponse{
		Interval:  api.IntervalDay,
		BucketsMs: []int64{day1, day2},
		Series: []api.TrendSeries{
			{Event: "app_open", Values: []float64{1200, 1500}, Total: 2700},
		},
	}
	got := BuildTrendsInsight(r, loc, api.MeasureUniqueUsers)
	if !strings.Contains(got, "范围总计 2,700") || !strings.Contains(got, "峰值在 12/02（1,500）") {
		t.Fatalf("unexpected trends insight: %q", got)
	}
}
