package nav

import (
	"slices"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestSources(t *testing.T) {
	both := []api.Source{api.SourceApp, api.SourceWeb}
	web := []api.Source{api.SourceWeb}
	app := []api.Source{api.SourceApp}
	ptr := func(s api.Source) *api.Source { return &s }
	cases := []struct {
		name    string
		ps      Sources
		project []api.Source
		chosen  *api.Source
		choices []api.Source
		pick    api.Source
	}{
		{"analytics, both", SourcesAnalytics, both, nil, []api.Source{SourceAll, api.SourceApp, api.SourceWeb}, api.SourceApp},
		{"analytics, chose 全部", SourcesAnalytics, both, ptr(SourceAll), []api.Source{SourceAll, api.SourceApp, api.SourceWeb}, SourceAll},
		{"analytics, web only", SourcesAnalytics, web, nil, web, api.SourceWeb},
		{"analytics, chose web, app only", SourcesAnalytics, app, ptr(api.SourceWeb), app, api.SourceApp},
		{"split, both", SourcesSplit, both, ptr(SourceAll), both, api.SourceApp},
		{"web page", SourcesWeb, both, nil, web, api.SourceWeb},
		{"crash, web only", SourcesCrash, web, nil, nil, api.SourceApp},
		{"no sources", Sources{}, both, nil, nil, SourceAll},
	}
	for _, tc := range cases {
		if got := tc.ps.Choices(tc.project); !slices.Equal(got, tc.choices) {
			t.Errorf("%s: choices %v, want %v", tc.name, got, tc.choices)
		}
		if got := tc.ps.Pick(tc.chosen, tc.project); got != tc.pick {
			t.Errorf("%s: pick %q, want %q", tc.name, got, tc.pick)
		}
	}
}
