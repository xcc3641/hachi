package funnel

import (
	"fmt"
	"strings"

	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// RecommendedSteps picks 2–3 core non-internal events for a one-click starter
// funnel (starting with app_open when available).
func RecommendedSteps(names []string) []string {
	var clean []string
	hasOpen := false
	for _, n := range names {
		if n == "" || strings.HasPrefix(n, "$") {
			continue
		}
		if strings.EqualFold(n, "app_open") {
			hasOpen = true
			continue
		}
		clean = append(clean, n)
	}
	var out []string
	if hasOpen {
		out = append(out, "app_open")
	}
	for _, n := range clean {
		if len(out) >= 3 {
			break
		}
		out = append(out, n)
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// BuildFunnelInsight summarizes the overall conversion rate and pinpoints the
// single transition with the highest drop-off rate.
func BuildFunnelInsight(steps []api.FunnelStepResult) string {
	if len(steps) < 2 || steps[0].Users <= 0 {
		return ""
	}
	first := steps[0]
	last := steps[len(steps)-1]
	overall := float64(last.Users) / float64(first.Users)

	worstIdx := -1
	worstDrop := -1.0
	for i := 1; i < len(steps); i++ {
		prev := steps[i-1].Users
		if prev <= 0 {
			continue
		}
		drop := 1 - float64(steps[i].Users)/float64(prev)
		if drop > worstDrop {
			worstDrop = drop
			worstIdx = i
		}
	}

	summary := fmt.Sprintf("总转化 %s（%s → %s 人）",
		widgets.Percent.Full(overall),
		widgets.FormatInt(float64(first.Users)),
		widgets.FormatInt(float64(last.Users)))
	if worstIdx > 0 && worstDrop > 0 {
		summary += fmt.Sprintf(" · 最大流失在「%s → %s」（流失 %s）",
			steps[worstIdx-1].Event, steps[worstIdx].Event, widgets.Percent.Full(worstDrop))
	}
	return summary
}
