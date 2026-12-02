package trends

import (
	"fmt"
	"math"
	"time"

	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// BuildTrendsInsight summarizes the active trends response in one crisp line:
// range total, leading breakdown (when split), and peak bucket.
func BuildTrendsInsight(r *api.TrendsResponse, tz *time.Location, measure api.Measure) string {
	if r == nil || len(r.Series) == 0 || len(r.BucketsMs) == 0 {
		return ""
	}
	var sumTotal float64
	leadIdx := 0
	for i, s := range r.Series {
		if !math.IsNaN(s.Total) {
			sumTotal += s.Total
		}
		if s.Total > r.Series[leadIdx].Total {
			leadIdx = i
		}
	}
	peakIdx := -1
	peakVal := -1.0
	for bi := range r.BucketsMs {
		var bucketSum float64
		for _, s := range r.Series {
			if bi < len(s.Values) && !math.IsNaN(s.Values[bi]) {
				bucketSum += s.Values[bi]
			}
		}
		if bucketSum > peakVal {
			peakVal = bucketSum
			peakIdx = bi
		}
	}
	kind := widgets.Count
	if measure == api.MeasurePerUser {
		kind = widgets.Decimal
	}
	var base string
	if len(r.Series) == 1 {
		base = fmt.Sprintf("范围总计 %s", kind.Full(r.Series[0].Total))
	} else {
		lead := r.Series[leadIdx]
		leadName := lead.Breakdown
		if leadName == "" {
			leadName = lead.Event
		}
		if leadName == "" {
			leadName = "第一序列"
		}
		base = fmt.Sprintf("共 %d 条序列 · 最高「%s」（%s）", len(r.Series), leadName, kind.Full(lead.Total))
	}
	if peakIdx >= 0 && peakVal > 0 {
		if tz == nil {
			tz = time.UTC
		}
		fmtStr := "01/02"
		if r.Interval == api.IntervalHour {
			fmtStr = "01/02 15:00"
		}
		peakTime := time.UnixMilli(r.BucketsMs[peakIdx]).In(tz).Format(fmtStr)
		base += fmt.Sprintf(" · 峰值在 %s（%s）", peakTime, kind.Full(peakVal))
	}
	return base
}
