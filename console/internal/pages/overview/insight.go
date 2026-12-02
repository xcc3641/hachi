package overview

import (
	"fmt"
	"math"
	"strings"

	"github.com/xcc3641/hachi/console/internal/widgets"
	"github.com/xcc3641/hachi/pkg/api"
)

// InsightSeverity classifies the overview's one-line diagnostic banner.
type InsightSeverity int

const (
	InsightOK InsightSeverity = iota
	InsightWarn
	InsightDanger
)

// InsightTarget tells the overview banner's CTA where to navigate.
type InsightTarget int

const (
	TargetNone InsightTarget = iota
	TargetIssues
	TargetRegressed
	TargetReleases
)

// OverviewInsight is the one-line conclusion shown at the top of 概览.
type OverviewInsight struct {
	Severity    InsightSeverity
	Summary     string
	ActionLabel string
	Target      InsightTarget
}

// BuildOverviewInsight synthesizes the current range's active users, crash-free
// rate, new issues, and regressions into one plain Chinese sentence with a
// direct action link when attention is needed.
func BuildOverviewInsight(rangeLabel string, src api.Source, appUsers, webUsers float64, newIssues, regressed int, crashFreeRate float64, worstVersion string) OverviewInsight {
	var parts []string
	switch {
	case src == api.SourceWeb:
		if webUsers > 0 {
			parts = append(parts, fmt.Sprintf("%s 官网活跃 %s 人", rangeLabel, widgets.FormatInt(webUsers)))
		}
	case src == api.SourceApp:
		if appUsers > 0 {
			parts = append(parts, fmt.Sprintf("%s App 活跃 %s 人", rangeLabel, widgets.FormatInt(appUsers)))
		}
	default:
		if appUsers > 0 && webUsers > 0 {
			parts = append(parts, fmt.Sprintf("%s App 活跃 %s 人 · 官网 %s 人", rangeLabel, widgets.FormatInt(appUsers), widgets.FormatInt(webUsers)))
		} else if appUsers > 0 {
			parts = append(parts, fmt.Sprintf("%s App 活跃 %s 人", rangeLabel, widgets.FormatInt(appUsers)))
		} else if webUsers > 0 {
			parts = append(parts, fmt.Sprintf("%s 官网活跃 %s 人", rangeLabel, widgets.FormatInt(webUsers)))
		}
	}

	if src == api.SourceWeb {
		if len(parts) == 0 {
			return OverviewInsight{}
		}
		return OverviewInsight{Severity: InsightOK, Summary: strings.Join(parts, " · ")}
	}

	sev := InsightOK
	actionLabel := ""
	target := TargetNone

	if regressed > 0 {
		sev = InsightDanger
		parts = append(parts, fmt.Sprintf("有 %d 个 issue 回归", regressed))
		actionLabel = "查看回归 →"
		target = TargetRegressed
	}
	if !math.IsNaN(crashFreeRate) {
		cfText := "无崩溃率 " + widgets.Percent.Full(crashFreeRate)
		if worstVersion != "" && crashFreeRate < 0.995 {
			cfText += "（" + worstVersion + "）"
		}
		parts = append(parts, cfText)
		if crashFreeRate < 0.99 {
			sev = InsightDanger
			if target == TargetNone {
				actionLabel, target = "检查版本 →", TargetReleases
			}
		} else if crashFreeRate < 0.995 && sev < InsightWarn {
			sev = InsightWarn
			if target == TargetNone {
				actionLabel, target = "检查版本 →", TargetReleases
			}
		}
	}
	if newIssues > 0 {
		parts = append(parts, fmt.Sprintf("新增 %d 个 issue", newIssues))
		if sev == InsightOK && newIssues >= 3 {
			sev = InsightWarn
			actionLabel, target = "查看 Issues →", TargetIssues
		}
	} else if regressed == 0 && sev == InsightOK && len(parts) > 0 {
		parts = append(parts, "无新增崩溃或回归")
	}

	if len(parts) == 0 {
		return OverviewInsight{}
	}
	return OverviewInsight{
		Severity:    sev,
		Summary:     strings.Join(parts, " · "),
		ActionLabel: actionLabel,
		Target:      target,
	}
}
