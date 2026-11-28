package widgets

import (
	"math"
	"strconv"
	"strings"
)

// Kind is what a chart's values are, which picks how they are written:
// compact on axes, in full in tooltips.
type Kind int

const (
	// Count is events or users: 1.2k / 3.4M on axes, 12,345 in tooltips;
	// axis steps are whole numbers.
	Count Kind = iota
	// Percent is a ratio in 0..1: 99.2%.
	Percent
	// Decimal is a mean, as events per user: 1.23.
	Decimal
)

// Axis writes v as an axis label, with as many decimals as the step
// between the ticks needs (so 1.25k is not written 1.3k).
func (k Kind) Axis(v, step float64) string {
	if v == 0 {
		return "0"
	}
	switch k {
	case Percent:
		return FormatPercent(v, decimalsFor(step*100))
	case Decimal:
		return trimZeros(strconv.FormatFloat(v, 'f', decimalsFor(step), 64))
	default:
		return compact(v, step)
	}
}

// Full writes v in a tooltip or a cell.
func (k Kind) Full(v float64) string {
	if math.IsNaN(v) {
		return "—"
	}
	switch k {
	case Percent:
		if math.Abs(v) < 0.01 && v != 0 {
			return FormatPercent(v, 2) // 0.25%, not 0.3%
		}
		return FormatPercent(v, 1)
	case Decimal:
		return FormatDecimal(v)
	default:
		return FormatInt(v)
	}
}

// integer tells whether axis steps must be whole numbers.
func (k Kind) integer() bool { return k == Count }

// FormatCount writes a count compactly: 999, 1.2k, 12.3k, 123k, 3.4M,
// 1.2B. A value that rounds up to the next unit takes it (999,950 is 1M).
func FormatCount(v float64) string { return compact(v, 0) }

// compact is FormatCount with the decimals an axis step needs (step 0:
// one decimal at most).
func compact(v, step float64) string {
	if math.IsNaN(v) {
		return "—"
	}
	a := math.Abs(v)
	units := []struct {
		div float64
		sfx string
	}{{1e9, "B"}, {1e6, "M"}, {1e3, "k"}}
	for i, u := range units {
		if a < u.div*0.99995 {
			continue
		}
		dec := 1
		if step > 0 {
			dec = min(2, decimalsFor(step/u.div))
		} else if a >= u.div*99.95 {
			dec = 0
		}
		s := trimZeros(strconv.FormatFloat(v/u.div, 'f', dec, 64))
		// 999.96k rounds to "1000k": write it in the unit above.
		if i > 0 && strings.TrimPrefix(s, "-") == "1000" {
			sign := ""
			if v < 0 {
				sign = "-"
			}
			return sign + "1" + units[i-1].sfx
		}
		return s + u.sfx
	}
	if step > 0 && step < 1 {
		return trimZeros(strconv.FormatFloat(v, 'f', decimalsFor(step), 64))
	}
	if step == 0 && a != math.Trunc(a) && a < 10 {
		return trimZeros(strconv.FormatFloat(v, 'f', 1, 64))
	}
	return strconv.FormatFloat(math.Round(v), 'f', 0, 64)
}

// FormatInt writes 12,345.
func FormatInt(v float64) string {
	if math.IsNaN(v) {
		return "—"
	}
	n := int64(math.Round(v))
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	out := make([]byte, 0, len(s)+len(s)/3)
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// FormatPercent writes a ratio as a percentage with dec decimals:
// FormatPercent(0.992, 1) is "99.2%". Trailing zeros stay, so a column
// of them lines up.
func FormatPercent(v float64, dec int) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "—"
	}
	return strconv.FormatFloat(v*100, 'f', dec, 64) + "%"
}

// FormatDecimal writes a mean with two decimals at most: 1.23, 12.5, 3.
func FormatDecimal(v float64) string {
	if math.IsNaN(v) {
		return "—"
	}
	dec := 2
	if math.Abs(v) >= 100 {
		return FormatInt(v)
	}
	return trimZeros(strconv.FormatFloat(v, 'f', dec, 64))
}

// decimalsFor is how many decimals tell steps of this size apart.
func decimalsFor(step float64) int {
	if step <= 0 || math.IsNaN(step) || step >= 1 {
		return 0
	}
	d := int(math.Ceil(-math.Log10(step) - 1e-9))
	// 0.25 needs two: check that d decimals write the step exactly.
	for d < 6 {
		p := math.Pow(10, float64(d))
		if math.Abs(step*p-math.Round(step*p)) < 1e-6 {
			break
		}
		d++
	}
	return d
}

func trimZeros(s string) string {
	if !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

func ftoa(v float64, dec int) string { return strconv.FormatFloat(v, 'f', dec, 64) }
