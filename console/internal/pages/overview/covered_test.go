package overview

import (
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestCovered(t *testing.T) {
	s := func(v ...float64) api.TrendSeries { return api.TrendSeries{Values: v} }
	cases := []struct {
		name string
		in   []api.TrendSeries
		want bool
	}{
		{"none", nil, false},
		{"all zero", []api.TrendSeries{s(0, 0, 0)}, false},
		{"starts part way", []api.TrendSeries{s(0, 0, 44)}, false},
		{"from the first bucket", []api.TrendSeries{s(3, 0, 5)}, true},
		{"one series covers", []api.TrendSeries{s(0, 9), s(2, 1)}, true},
	}
	for _, tc := range cases {
		if got := covered(tc.in...); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
