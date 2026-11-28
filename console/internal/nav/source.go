package nav

import (
	"slices"

	"github.com/xcc3641/hachi/pkg/api"
)

// SourceAll is the 全部 choice of the source switcher: every source, people
// still counted per source (D33).
const SourceAll api.Source = ""

// SourceOrder is the switcher's order.
var SourceOrder = []api.Source{SourceAll, api.SourceApp, api.SourceWeb}

// SourceLabel is a source in the switcher.
func SourceLabel(s api.Source) string {
	switch s {
	case api.SourceApp:
		return "App"
	case api.SourceWeb:
		return "Web"
	}
	return "全部"
}

// Sources is which sources a page offers and which it starts on. The zero
// value is a page without sources (settings).
type Sources struct {
	Default api.Source   // SourceAll = 全部
	Offer   []api.Source // may hold SourceAll; order does not matter
}

// Choices is what the switcher shows for a project with these sources:
// the offered ones the project has, plus 全部 when it has more than one.
func (ps Sources) Choices(project []api.Source) []api.Source {
	var out []api.Source
	for _, s := range SourceOrder {
		if !slices.Contains(ps.Offer, s) {
			continue
		}
		if s == SourceAll && len(project) < 2 || s != SourceAll && !slices.Contains(project, s) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// Pick is the source a page shows: the chosen one while the project offers
// it, else the page's default, else the first choice; with no choice at all
// the default.
func (ps Sources) Pick(chosen *api.Source, project []api.Source) api.Source {
	cs := ps.Choices(project)
	switch {
	case chosen != nil && slices.Contains(cs, *chosen):
		return *chosen
	case len(cs) == 0 || slices.Contains(cs, ps.Default):
		return ps.Default
	}
	return cs[0]
}

// Common page source sets.
var (
	// SourcesAnalytics: App by default, Web or 全部 (per-source numbers).
	SourcesAnalytics = Sources{Default: api.SourceApp, Offer: []api.Source{SourceAll, api.SourceApp, api.SourceWeb}}
	// SourcesSplit: one source at a time (retention: cohorts do not split).
	SourcesSplit = Sources{Default: api.SourceApp, Offer: []api.Source{api.SourceApp, api.SourceWeb}}
	// SourcesCrash: crashes come from the App.
	SourcesCrash = Sources{Default: api.SourceApp, Offer: []api.Source{api.SourceApp}}
	// SourcesWeb: the 网站 page.
	SourcesWeb = Sources{Default: api.SourceWeb, Offer: []api.Source{api.SourceWeb}}
)

// VariantLabel is an App variant in the switcher: its label, else its key.
func VariantLabel(v api.Variant) string {
	if v.Label != "" {
		return v.Label
	}
	return v.Key
}
