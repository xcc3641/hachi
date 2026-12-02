package releases

import (
	"reflect"
	"testing"

	"github.com/xcc3641/hachi/console/internal/pages/issues"
	"github.com/xcc3641/hachi/pkg/api"
)

func rate(v float64) *float64 { return &v }

func TestCrashFree(t *testing.T) {
	rows := []api.CrashFreeRow{
		{AppVersion: "1.5.1", Build: "27", CrashFreeRate: rate(0.99)},
		{AppVersion: "1.5.0", Build: "24", Release: "com.a@1.5.0+24", CrashFreeRate: rate(0.98)},
		{AppVersion: "1.0", CrashFreeRate: rate(0.5)},
	}
	for _, c := range []struct {
		r    api.Release
		want *float64
	}{
		{api.Release{Version: "com.a@1.5.1+27", VersionName: "1.5.1", Build: "27", CrashFreeRate: rate(0.97)}, rate(0.97)}, // the server's
		{api.Release{Version: "com.a@1.5.1+27", VersionName: "1.5.1", Build: "27"}, rate(0.99)},                            // version + build
		{api.Release{Version: "com.a@1.5.0+24"}, rate(0.98)},                                                               // the release string
		{api.Release{Version: "com.a@1.0", VersionName: "1.0"}, rate(0.5)},                                                 // no build: version only
		{api.Release{Version: "com.a@1.5.1+28", VersionName: "1.5.1", Build: "28"}, nil},
		{api.Release{Version: "x"}, nil},
	} {
		got := CrashFree(c.r, rows)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("CrashFree(%s) = %v, want %v", c.r.Version, got, c.want)
		}
	}
	if NeedsCrashFree([]api.Release{{CrashFreeRate: rate(1)}}) || !NeedsCrashFree([]api.Release{{CrashFreeRate: rate(1)}, {}}) {
		t.Error("NeedsCrashFree")
	}
}

func TestSymbols(t *testing.T) {
	for _, c := range []struct {
		r    api.Release
		want string
		tone issues.Tone
	}{
		{api.Release{Symbols: api.SymbolsComplete}, "齐", issues.ToneSuccess},
		{api.Release{Symbols: api.SymbolsMissing, MissingDebugIDs: []string{"a"}}, "缺 1 个", issues.ToneDanger},
		{api.Release{Symbols: api.SymbolsPartial, MissingDebugIDs: []string{"a", "b"}}, "缺 2 个", issues.ToneDanger},
		{api.Release{Symbols: api.SymbolsUnknown}, "—", issues.ToneMuted},
	} {
		got, tone := Symbols(c.r)
		if got != c.want || tone != c.tone {
			t.Errorf("Symbols(%s) = %q %v", c.r.Symbols, got, tone)
		}
	}
	r := api.Release{MissingDebugIDs: []string{"E4DD463E-1F87", "aaaa"}}
	files := []api.DebugFile{{DebugID: "e4dd463e-1f87", Kind: api.KindDartSymbolMap}, {DebugID: "e4dd463e-1f87", Kind: api.KindDSYM}, {DebugID: "zzz", Kind: api.KindProguard}}
	got := MissingOf(r, files)
	want := []Missing{{"E4DD463E-1F87", []api.DebugFileKind{api.KindDartSymbolMap, api.KindDSYM}}, {"aaaa", nil}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MissingOf = %+v", got)
	}
	if got[1].KindsText() != "任何类型都没上传" || got[0].KindsText() != "已有 dart_symbol_map、dsym，仍缺崩溃要的那种" {
		t.Errorf("KindsText %q / %q", got[0].KindsText(), got[1].KindsText())
	}
}

func TestRankingAndLabel(t *testing.T) {
	var rs []api.Release
	for i := range 12 {
		rs = append(rs, api.Release{Version: "com.acme.tide@2." + string(rune('a'+i)), EventCount: int64(i)})
	}
	d := Ranking(rs)
	if len(d.Items) != RankTop || d.Items[0].Value != 11 || d.Items[RankTop-1].Value != 2 {
		t.Errorf("Ranking: %d items, first %v", len(d.Items), d.Items[0])
	}
	if d.Items[0].Label != "tide 2.l" {
		t.Errorf("label %q", d.Items[0].Label)
	}
	if got := Label(api.Release{Version: "com.acme.tide@1.5.1+27", Package: "com.acme.tide", VersionName: "1.5.1", Build: "27"}); got != "tide 1.5.1+27" {
		t.Errorf("Label = %q", got)
	}
	if got := Label(api.Release{Version: "1.2.3"}); got != "1.2.3" {
		t.Errorf("bare Label = %q", got)
	}
}

func TestReleaseInsightAndReprocess(t *testing.T) {
	rate := 0.995
	rs := []api.Release{
		{Version: "com.acme.app@2.7.2+42", Symbols: api.SymbolsMissing, MissingDebugIDs: []string{"abc"}, CrashFreeRate: &rate},
	}
	summary, miss := ReleaseInsight(rs, nil)
	if !miss || summary == "" {
		t.Fatalf("ReleaseInsight = (%q, %v)", summary, miss)
	}
	if got := ReprocessCommand("clipapp"); got != "hachi admin reprocess --project clipapp" {
		t.Errorf("ReprocessCommand = %q", got)
	}
}
