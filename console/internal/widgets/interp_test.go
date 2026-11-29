package widgets

import (
	"math"
	"testing"
	"time"
)

func TestResampleSeries(t *testing.T) {
	// Expanding 2 points to 5 interpolates linearly.
	got := resampleSeries([]float32{0, 1}, 5)
	want := []float32{0, 0.25, 0.5, 0.75, 1}
	if !seriesEqual(got, want) {
		t.Fatalf("expand: got %v, want %v", got, want)
	}

	// Shrinking 5 points to 3 preserves endpoints and midpoint.
	got = resampleSeries([]float32{0, 0.25, 0.5, 0.75, 1}, 3)
	want = []float32{0, 0.5, 1}
	if !seriesEqual(got, want) {
		t.Fatalf("shrink: got %v, want %v", got, want)
	}

	// Empty source returns zeros; single source repeats.
	if got := resampleSeries(nil, 3); !seriesEqual(got, []float32{0, 0, 0}) {
		t.Fatalf("empty: got %v", got)
	}
	if got := resampleSeries([]float32{0.6}, 3); !seriesEqual(got, []float32{0.6, 0.6, 0.6}) {
		t.Fatalf("single: got %v", got)
	}

	// NaN adjacent to a real value falls back to the real value; NaN..NaN stays NaN.
	nan := float32(math.NaN())
	got = resampleSeries([]float32{nan, nan, 1}, 3)
	if !math.IsNaN(float64(got[0])) || !math.IsNaN(float64(got[1])) || got[2] != 1 {
		t.Fatalf("nan resample: got %v", got)
	}
}

func TestSeriesMorphInitialGrowthAndSettle(t *testing.T) {
	var m seriesMorph
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	dur := 300 * time.Millisecond
	target := map[string][]float32{"a": {0.2, float32(math.NaN()), 1.0}}

	// First frame starts at baseline 0 while preserving NaN gaps.
	if !m.update(t0, target, dur, false) {
		t.Fatal("expected initial growth to animate")
	}
	v0 := m.values("a")
	if v0[0] != 0 || !math.IsNaN(float64(v0[1])) || v0[2] != 0 {
		t.Fatalf("t=0: got %v", v0)
	}

	// Halfway through EaseOut should be past 50% (cubic ease-out at 0.5 is 0.875).
	if !m.update(t0.Add(150*time.Millisecond), target, dur, false) {
		t.Fatal("expected mid-flight to keep animating")
	}
	vm := m.values("a")
	if vm[2] <= 0.5 || vm[2] >= 1.0 || !math.IsNaN(float64(vm[1])) {
		t.Fatalf("t=150ms: got %v", vm)
	}

	// At dur it settles to the exact target and stops asking for frames.
	if m.update(t0.Add(dur), target, dur, false) {
		t.Fatal("expected settled at dur")
	}
	if !seriesEqual(m.values("a"), target["a"]) {
		t.Fatalf("settled: got %v, want %v", m.values("a"), target["a"])
	}
}

func TestSeriesMorphInterruptAndBucketChange(t *testing.T) {
	var m seriesMorph
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	dur := 300 * time.Millisecond

	// Settle on 2-bucket curve.
	m.update(t0, map[string][]float32{"s": {0.4, 0.8}}, dur, true)
	if !seriesEqual(m.values("s"), []float32{0.4, 0.8}) {
		t.Fatalf("instant snap failed: %v", m.values("s"))
	}

	// Retarget to 3 buckets: starts from resampled {0.4, 0.6, 0.8}.
	t1 := t0.Add(10 * time.Millisecond)
	if !m.update(t1, map[string][]float32{"s": {0.1, 0.2, 0.3}}, dur, false) {
		t.Fatal("expected morph animation on retarget")
	}
	start := m.values("s")
	if !seriesEqual(start, []float32{0.4, 0.6, 0.8}) {
		t.Fatalf("retarget start should be resampled prev: got %v", start)
	}

	// Mid-flight at 100ms, interrupt with a new target: must begin from current displayed values.
	t2 := t1.Add(100 * time.Millisecond)
	m.update(t2, map[string][]float32{"s": {0.1, 0.2, 0.3}}, dur, false)
	mid := append([]float32(nil), m.values("s")...)

	if !m.update(t2, map[string][]float32{"s": {0.9, 0.9, 0.9}}, dur, false) {
		t.Fatal("expected interrupted morph to continue animating")
	}
	if !seriesEqual(m.values("s"), mid) {
		t.Fatalf("interrupt jumped: got %v, want %v", m.values("s"), mid)
	}

	// Instant mode snaps immediately (ReduceMotion / DisableAnimations).
	if m.update(t2.Add(16*time.Millisecond), map[string][]float32{"s": {0.9, 0.9, 0.9}}, dur, true) {
		t.Fatal("instant mode must not request frames")
	}
	if !seriesEqual(m.values("s"), []float32{0.9, 0.9, 0.9}) {
		t.Fatalf("instant snap: got %v", m.values("s"))
	}

	// Repeated same-timestamp frames with copied caller buffers must not reset targets to 0.
	var m2 seriesMorph
	buf := []float32{0.3, 0.7, 0.5}
	for range 3 {
		copy(buf, []float32{0.3, 0.7, 0.5})
		m2.update(t0, map[string][]float32{"k": buf}, dur, false)
		copy(buf, m2.values("k"))
	}
	copy(buf, []float32{0.3, 0.7, 0.5})
	if m2.update(t0.Add(dur), map[string][]float32{"k": buf}, dur, false) {
		t.Fatal("expected settled after dur")
	}
	if !seriesEqual(m2.values("k"), []float32{0.3, 0.7, 0.5}) {
		t.Fatalf("same-timestamp frames corrupted target: got %v", m2.values("k"))
	}
}
