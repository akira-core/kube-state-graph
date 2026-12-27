// Package sigfig holds the rounding every response body applies to its figures,
// so two bodies cannot round one value differently.
package sigfig

import "strconv"

// Round6 rounds v to 6 significant digits via decimal formatting.
// Do NOT use math.Pow/math.Log10-based decimal-place rounding — it double-rounds,
// is off-by-one at exact powers of ten, and is not bit-identical across platforms.
func Round6(v float64) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'g', 6, 64), 64)
	return r
}
