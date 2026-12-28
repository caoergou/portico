package cost

import (
	"math"
	"testing"
)

func TestTokenCountsKeepKnownDimensions(t *testing.T) {
	for _, bad := range []float64{-1, 12.5, 1 << 53, math.MaxFloat64, math.NaN(), math.Inf(1), math.Inf(-1)} {
		var totals TokenCounts
		totals.Add("other", 123)
		totals.Add("input_tokens", bad)
		totals.Add("output_tokens", 3)
		totals.Add("output_tokens", bad)
		totals.Add("output_tokens", 4)
		totals.Add("cache_read_tokens", 0)
		totals.Add("cache_write_tokens", 1<<53-1)
		in, out, read, write := totals.Values()
		if in != nil || out == nil || *out != 7 || read == nil || *read != 0 || write == nil || *write != 1<<53-1 {
			t.Errorf("invalid quantity %g changed the known counts or became a known input", bad)
		}
	}
}

func TestTokenCountsOverflowStaysUnknown(t *testing.T) {
	var totals TokenCounts
	for range 1024 {
		totals.Add("input_tokens", 1<<53-1)
	}
	totals.Add("input_tokens", 1023)
	totals.Add("output_tokens", 9)
	before, _, _, _ := totals.Values()
	if before == nil || *before != math.MaxInt64 {
		t.Fatal("exact int64 sum lost")
	}
	totals.Add("input_tokens", 1)
	totals.Add("input_tokens", 3)
	after, out, read, write := totals.Values()
	if after != nil || out == nil || *out != 9 || read != nil || write != nil {
		t.Fatal("overflow must not wrap, restart, or affect independent fields")
	}
}
