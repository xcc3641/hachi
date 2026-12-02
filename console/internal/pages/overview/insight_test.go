package overview

import (
	"math"
	"strings"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestBuildOverviewInsight(t *testing.T) {
	in := BuildOverviewInsight("近 7 天", api.SourceApp, 5180, 0, 3, 1, 0.996, "2.7.2 (42)")
	if in.Severity != InsightDanger || in.Target != TargetRegressed || !strings.Contains(in.Summary, "1 个 issue 回归") {
		t.Fatalf("regression insight = %+v", in)
	}
	ok := BuildOverviewInsight("近 7 天", api.SourceApp, 5180, 0, 0, 0, 0.999, "")
	if ok.Severity != InsightOK || ok.Target != TargetNone || !strings.Contains(ok.Summary, "无新增崩溃或回归") {
		t.Fatalf("healthy insight = %+v", ok)
	}
	badCF := BuildOverviewInsight("近 7 天", api.SourceApp, 1000, 0, 0, 0, 0.985, "1.9.1 (19)")
	if badCF.Severity != InsightDanger || badCF.Target != TargetReleases || !strings.Contains(badCF.Summary, "1.9.1 (19)") {
		t.Fatalf("bad crash-free insight = %+v", badCF)
	}
	web := BuildOverviewInsight("近 7 天", api.SourceWeb, 0, 2890, 0, 0, math.NaN(), "")
	if web.Severity != InsightOK || !strings.Contains(web.Summary, "官网活跃 2,890 人") {
		t.Fatalf("web insight = %+v", web)
	}
}
