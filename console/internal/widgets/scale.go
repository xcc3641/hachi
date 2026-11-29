package widgets

import "math"

// YScale is a value axis from 0: Top is the value at the top of the plot
// and Ticks the round values on it, Step apart.
type YScale struct {
	Top   float64
	Step  float64
	Ticks []float64
}

// NiceTicks makes an axis from 0 that covers hi in about n steps of 1, 2
// or 5 × 10ⁿ (the one nearest hi/n, as d3 picks it), rounded up to a
// whole step. integer keeps steps whole (counts). hi ≤ 0 or NaN (no data,
// all 0, or negative values, which charts do not draw below 0) is an
// axis of 0..1.
func NiceTicks(hi float64, n int, integer bool) YScale {
	if n < 1 {
		n = 4
	}
	if !(hi > 0) || math.IsInf(hi, 0) {
		hi = 1
	}
	step := niceStep(hi / float64(n))
	if integer && step < 1 {
		step = 1
	}
	k := math.Ceil(hi/step - 1e-9)
	top := round12(k * step)
	ticks := make([]float64, 0, int(k)+1)
	for i := 0.0; i <= k; i++ {
		ticks = append(ticks, round12(i*step))
	}
	return YScale{Top: top, Step: step, Ticks: ticks}
}

// At is where v sits on the axis, 0 at the bottom and 1 at the top.
// Values below 0 sit at 0.
func (y YScale) At(v float64) float32 {
	if math.IsNaN(v) {
		return float32(math.NaN())
	}
	if v < 0 || y.Top <= 0 {
		return 0
	}
	return float32(v / y.Top)
}

func niceStep(raw float64) float64 {
	e := math.Floor(math.Log10(raw))
	p := math.Pow(10, e)
	f := raw / p
	// d3's thresholds: the step nearest raw, geometrically.
	switch {
	case f >= math.Sqrt(50):
		f = 10
	case f >= math.Sqrt(10):
		f = 5
	case f >= math.Sqrt(2):
		f = 2
	default:
		f = 1
	}
	return round12(f * p)
}

// round12 drops float noise (0.30000000000000004).
func round12(v float64) float64 {
	if v == 0 {
		return 0
	}
	s := math.Pow(10, 12-math.Ceil(math.Log10(math.Abs(v))))
	return math.Round(v*s) / s
}

// PointX is where point i of n sits along x, as a fraction: the ends of
// the plot for the first and last; a single point in the middle.
func PointX(i, n int) float32 {
	if n <= 1 {
		return 0.5
	}
	return float32(i) / float32(n-1)
}

// HitIndex is the point nearest the fraction fx along x, for n points at
// PointX; -1 when there are none. It is what the charts' selection picks
// under the pointer.
func HitIndex(fx float32, n int) int {
	if n <= 0 {
		return -1
	}
	if n == 1 {
		return 0
	}
	i := int(math.Round(float64(fx) * float64(n-1)))
	return max(0, min(n-1, i))
}

// Bands lays n bars out along x: band i covers [Lo(i), Lo(i)+Width] as
// fractions, as d3's band scale with inner and outer padding.
type Bands struct {
	N            int
	Inner, Outer float32
}

func (b Bands) step() (step, start float32) {
	if b.N <= 0 {
		return 0, 0
	}
	step = 1 / (float32(b.N) - b.Inner + 2*b.Outer)
	return step, step * b.Outer
}

// Lo is where band i starts.
func (b Bands) Lo(i int) float32 {
	step, start := b.step()
	return start + float32(i)*step
}

// Width is the width of a band.
func (b Bands) Width() float32 {
	step, _ := b.step()
	return step * (1 - b.Inner)
}

// Mid is the middle of band i.
func (b Bands) Mid(i int) float32 { return b.Lo(i) + b.Width()/2 }

// Index is the band whose step (band plus its share of the padding)
// holds fx, clamped to the ends; -1 with no bands.
func (b Bands) Index(fx float32) int {
	if b.N <= 0 {
		return -1
	}
	step, start := b.step()
	i := int(math.Floor(float64((fx - start + step*b.Inner/2) / step)))
	return max(0, min(b.N-1, i))
}

// BandsFor picks the padding of n bands across widthPx: thin gaps when
// they are many, and no wider than 36 DIPs per bar (groups bars side by
// side in a band) when they are few.
func BandsFor(n int, widthPx float32, groups int) Bands {
	inner := float32(0.36)
	switch {
	case n > 150:
		inner = 0.08
	case n > 60:
		inner = 0.16
	case n > 20:
		inner = 0.26
	}
	outer := inner / 2
	maxBar := float32(36 * max(1, groups))
	if n > 0 && widthPx > 0 {
		// widthPx * step*(1-inner) ≤ maxBar, solved for outer.
		need := widthPx*(1-inner)/maxBar - float32(n) + inner
		if o := need / 2; o > outer {
			outer = o
		}
	}
	return Bands{N: n, Inner: inner, Outer: outer}
}

// labelWidth estimates the width of s at size px: CJK runes are square,
// the rest about 0.6 em (the console's tick labels are digits, /, : and
// 年月).
func labelWidth(s string, size float32) float32 {
	w := float32(0)
	for _, r := range s {
		if r >= 0x2E80 {
			w += size
		} else if r == ' ' {
			w += size * 0.3
		} else {
			w += size * 0.6
		}
	}
	return w
}

// thinEvery is the k such that every k-th of labels spaced slot DIPs
// apart has room: the widest plus a gap.
func thinEvery(labels []string, slot, size float32) int {
	if slot <= 0 {
		return 1
	}
	widest := float32(0)
	for _, l := range labels {
		widest = max(widest, labelWidth(l, size))
	}
	return max(1, int(math.Ceil(float64((widest+tickGap)/slot))))
}

// tickGap is the room between two tick labels.
const tickGap = 14

// TipPos places a tooltip tw×th DIPs for the pointer at (px, py) in a
// plot w×h: to the right of the pointer if it fits, else to its left,
// and centered on py, all kept inside the plot where it is big enough.
// It returns the tooltip's top-left corner.
func TipPos(px, py, w, h, tw, th float32) (x, y float32) {
	const gap = 12
	x = px + gap
	if x+tw > w {
		x = px - gap - tw
	}
	x = max(0, min(x, w-tw))
	y = py - th/2
	y = max(0, min(y, h-th))
	return x, y
}
