package retention

import (
	"fmt"
	"math"
	"strings"

	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// DefaultStartEvent picks the smartest default start event from a project's
// popular event list (ordered by 30d frequency): prefers "app_open" when
// present, otherwise the first non-internal ($-prefixed) event.
func DefaultStartEvent(names []string) string {
	for _, n := range names {
		if strings.EqualFold(n, "app_open") {
			return n
		}
	}
	for _, n := range names {
		if n != "" && !strings.HasPrefix(n, "$") {
			return n
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

// weightedRate returns the weighted average retention rate at period k across
// cohorts, or NaN when no cohort has reached period k yet.
func weightedRate(cohorts []api.RetentionCohort, k int) float64 {
	var num, den int64
	for _, co := range cohorts {
		if co.Users > 0 && k < len(co.Retained) {
			num += co.Retained[k]
			den += co.Users
		}
	}
	if den == 0 {
		return math.NaN()
	}
	return float64(num) / float64(den)
}

// BuildRetentionInsight returns a concise one-line Chinese conclusion comparing
// platform Day-1/Week-1 retention (when breakdown is active) and summarizing
// overall Day-1 / Day-7 retention.
func BuildRetentionInsight(r api.RetentionResponse, unit string, labelOf func(string) string) string {
	if len(r.Cohorts) == 0 {
		return ""
	}
	d1 := weightedRate(r.Cohorts, 1)
	d7 := weightedRate(r.Cohorts, 7)

	var parts []string
	if len(r.Breakdowns) >= 2 {
		type platD1 struct {
			label string
			rate  float64
		}
		var ps []platD1
		for _, g := range r.Breakdowns {
			rate := weightedRate(g.Cohorts, 1)
			if !math.IsNaN(rate) {
				lbl := g.Breakdown
				if labelOf != nil {
					lbl = labelOf(g.Breakdown)
				}
				ps = append(ps, platD1{label: lbl, rate: rate})
			}
		}
		if len(ps) >= 2 {
			best, second := ps[0], ps[1]
			if second.rate > best.rate {
				best, second = second, best
			}
			diff := (best.rate - second.rate) * 100
			if diff >= 0.5 {
				parts = append(parts, fmt.Sprintf("%s 第 1 %s留存 %s，高于 %s（%s）+%.1f 个百分点",
					best.label, unit, widgets.Percent.Full(best.rate), second.label, widgets.Percent.Full(second.rate), diff))
			} else {
				parts = append(parts, fmt.Sprintf("%s 与 %s 第 1 %s留存接近（%s vs %s）",
					best.label, second.label, unit, widgets.Percent.Full(best.rate), widgets.Percent.Full(second.rate)))
			}
		}
	}

	if !math.IsNaN(d1) {
		overall := fmt.Sprintf("总体第 1 %s %s", unit, widgets.Percent.Full(d1))
		if !math.IsNaN(d7) {
			overall += fmt.Sprintf(" · 第 7 %s %s", unit, widgets.Percent.Full(d7))
		}
		parts = append(parts, overall)
	}
	return strings.Join(parts, " · ")
}
