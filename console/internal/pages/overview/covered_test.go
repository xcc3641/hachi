package overview

import (
	"math"
	"testing"

	"github.com/xcc3641/hachi/pkg/api"
)

func TestCrashFreeSpark(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if got := crashFreeSpark(nil); got != nil {
		t.Errorf("nil → %v", got)
	}
	if got := crashFreeSpark([]*float64{nil, nil}); got != nil {
		t.Errorf("all nil → %v", got)
	}
	got := crashFreeSpark([]*float64{f(0.99), nil, f(1.0)})
	if len(got) != 3 || got[0] != 0.99 || !math.IsNaN(got[1]) || got[2] != 1.0 {
		t.Errorf("mixed → %v", got)
	}
}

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
