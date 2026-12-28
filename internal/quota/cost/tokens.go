package cost

import "math"

// TokenCounts collects nullable ledger columns for a single request.
// Its zero value means no token quantities were reported.
type TokenCounts struct {
	input, output, cacheRead, cacheWrite tokenCount
}

type tokenCount struct {
	n              int64
	seen, overflow bool
}

// Add ignores invalid observations without discarding other known quantities.
// Beyond 2^53-1 a float64 can no longer distinguish consecutive integers.
func (t *TokenCounts) Add(dimension string, quantity float64) {
	var c *tokenCount
	switch dimension {
	case "input_tokens":
		c = &t.input
	case "output_tokens":
		c = &t.output
	case "cache_read_tokens":
		c = &t.cacheRead
	case "cache_write_tokens":
		c = &t.cacheWrite
	default:
		return
	}
	if !(quantity >= 0 && quantity < 1<<53 && math.Trunc(quantity) == quantity) {
		return
	}
	n := int64(quantity)
	if c.n > math.MaxInt64-n {
		c.overflow = true
		return
	}
	c.n += n
	c.seen = true
}

func (c tokenCount) value() *int64 {
	if !c.seen || c.overflow {
		return nil
	}
	return &c.n
}

// Values returns input, output, cache read and cache write counts in ledger order.
func (t TokenCounts) Values() (input, output, cacheRead, cacheWrite *int64) {
	return t.input.value(), t.output.value(), t.cacheRead.value(), t.cacheWrite.value()
}
