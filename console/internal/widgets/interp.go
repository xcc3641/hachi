package widgets

import (
	"math"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"
)

// seriesMorph interpolates normalized chart series (fractions in [0, 1], with
// NaN marking gaps) from their previous on-screen geometry to new target
// values. It supports bucket count changes via linear resampling, mid-flight
// interruption from the currently displayed curve, initial growth from the
// baseline, and instant snapping under ReduceMotion or DisableAnimations.
type seriesMorph struct {
	tracks map[string]*seriesTrack
}

type seriesTrack struct {
	from   []float32
	to     []float32
	cur    []float32
	start  time.Time
	dur    time.Duration
	active bool
}

// update advances existing tracks to now, retargets any series whose target
// changed (resampling from the currently shown values if bucket count changed),
// and starts newly appearing series gently from baseline 0. It returns whether
// any track is still moving and needs another animation frame.
func (m *seriesMorph) update(now time.Time, targets map[string][]float32, dur time.Duration, instant bool) bool {
	if m.tracks == nil {
		m.tracks = make(map[string]*seriesTrack, len(targets))
	}
	for name := range m.tracks {
		if _, ok := targets[name]; !ok {
			delete(m.tracks, name)
		}
	}
	animating := false
	for name, to := range targets {
		tr := m.tracks[name]
		if instant || dur <= 0 {
			if tr == nil {
				tr = &seriesTrack{}
				m.tracks[name] = tr
			}
			tr.from = copyFloats(tr.from, to)
			tr.to = copyFloats(tr.to, to)
			tr.cur = copyFloats(tr.cur, to)
			tr.active = false
			continue
		}
		if tr == nil {
			base := baselineLike(to)
			tr = &seriesTrack{
				from:   base,
				to:     slices.Clone(to),
				cur:    slices.Clone(base),
				start:  now,
				dur:    dur,
				active: hasNonZero(to),
			}
			if !tr.active {
				tr.cur = copyFloats(tr.cur, to)
			}
			m.tracks[name] = tr
			if tr.active {
				animating = true
			}
			continue
		}
		tr.sample(now)
		if !seriesEqual(tr.to, to) {
			tr.from = resampleSeries(tr.cur, len(to))
			tr.to = copyFloats(tr.to, to)
			tr.start = now
			tr.dur = dur
			tr.active = !seriesEqual(tr.from, tr.to)
			tr.sample(now)
		}
		if tr.active {
			animating = true
		}
	}
	return animating
}

// values returns the current interpolated slice for name.
func (m *seriesMorph) values(name string) []float32 {
	if tr := m.tracks[name]; tr != nil {
		return tr.cur
	}
	return nil
}

func (tr *seriesTrack) sample(now time.Time) {
	if !tr.active || tr.dur <= 0 {
		tr.cur = copyFloats(tr.cur, tr.to)
		tr.active = false
		return
	}
	elapsed := now.Sub(tr.start)
	if elapsed >= tr.dur {
		tr.cur = copyFloats(tr.cur, tr.to)
		tr.active = false
		return
	}
	var e float32
	if elapsed > 0 {
		p := float32(elapsed) / float32(tr.dur)
		e = ui.EaseOut(min(max(p, 0), 1))
	}
	tr.cur = slices.Grow(tr.cur[:0], len(tr.to))[:len(tr.to)]
	for i, b := range tr.to {
		var a float32
		if i < len(tr.from) {
			a = tr.from[i]
		}
		tr.cur[i] = lerpPoint(a, b, e)
	}
}

// resampleSeries maps src onto n evenly spaced positions in [0, 1] via linear
// interpolation so curves and bar charts can morph smoothly across time-range
// switches (e.g. 7 daily buckets <-> 24 hourly or 30 daily buckets).
func resampleSeries(src []float32, n int) []float32 {
	if n <= 0 {
		return nil
	}
	if len(src) == 0 {
		return make([]float32, n)
	}
	if len(src) == n {
		return slices.Clone(src)
	}
	out := make([]float32, n)
	if len(src) == 1 {
		for i := range out {
			out[i] = src[0]
		}
		return out
	}
	if n == 1 {
		out[0] = src[len(src)/2]
		return out
	}
	scale := float64(len(src)-1) / float64(n-1)
	for i := range n {
		u := float64(i) * scale
		lo := int(math.Floor(u))
		hi := min(lo+1, len(src)-1)
		frac := float32(u - float64(lo))
		a, b := src[lo], src[hi]
		aNaN, bNaN := math.IsNaN(float64(a)), math.IsNaN(float64(b))
		switch {
		case aNaN && bNaN:
			out[i] = float32(math.NaN())
		case aNaN:
			out[i] = b
		case bNaN:
			out[i] = a
		default:
			out[i] = a + (b-a)*frac
		}
	}
	return out
}

// lerpPoint interpolates from a to b at eased progress t, preserving NaN gaps
// in the target and growing smoothly from baseline 0 when a point leaves a gap.
func lerpPoint(a, b, t float32) float32 {
	if math.IsNaN(float64(b)) {
		return float32(math.NaN())
	}
	if math.IsNaN(float64(a)) {
		a = 0
	}
	return a + (b-a)*t
}

func baselineLike(to []float32) []float32 {
	out := make([]float32, len(to))
	for i, v := range to {
		if math.IsNaN(float64(v)) {
			out[i] = float32(math.NaN())
		}
	}
	return out
}

func hasNonZero(vs []float32) bool {
	for _, v := range vs {
		if !math.IsNaN(float64(v)) && v != 0 {
			return true
		}
	}
	return false
}

func seriesEqual(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		an, bn := math.IsNaN(float64(a[i])), math.IsNaN(float64(b[i]))
		if an || bn {
			if an != bn {
				return false
			}
			continue
		}
		if math.Abs(float64(a[i]-b[i])) > 1e-5 {
			return false
		}
	}
	return true
}

func copyFloats(dst, src []float32) []float32 {
	dst = slices.Grow(dst[:0], len(src))[:len(src)]
	copy(dst, src)
	return dst
}
