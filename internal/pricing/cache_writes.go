package pricing

import (
	"math/big"

	"github.com/caoergou/portico/internal/meter"
)

// These entries annotate cache_write_tokens. They are never additional
// dimensions in the ledger, in a prompt size or in a translated response.
const (
	Write5m           = "cache_write_5m_tokens"
	Write1h           = "cache_write_1h_tokens"
	InvalidCacheWrite = "invalid_cache_write"
)

func (u Usage) hasWriteDetails() bool {
	_, five := u[Write5m]
	_, hour := u[Write1h]
	_, invalid := u[InvalidCacheWrite]
	return five || hour || invalid
}

// The caller has already selected the tier using the aggregate write count.
func (r ResolvedRates) writeAt(above int64) *int64 {
	if above == 0 {
		return r.CacheWriteMicrodollarsPer1M
	}
	for _, t := range r.Tiers {
		if t.AboveTokens == above {
			return t.CacheWriteMicrodollarsPer1M
		}
	}
	return nil
}

// priceCacheWrites returns one dimension so that the same total is used in
// the ledger, limits, exports and client statistics. A missing or conflicting
// breakdown cannot turn into a single, arbitrarily chosen price.
func priceCacheWrites(r ResolvedRates, u Usage, total, above int64, known bool, sum *big.Int) meter.Dim {
	d := meter.Dim{Dim: "cache_write_tokens", Quantity: float64(total), PriceStatus: "unknown"}
	short, hasShort := u[Write5m]
	long, hasLong := u[Write1h]
	five, ok5 := validTokenQuantity(short)
	hour, ok1 := validTokenQuantity(long)
	if _, bad := u[InvalidCacheWrite]; bad || !ok5 || !ok1 || five+hour != total || (!hasShort && !hasLong) {
		return d
	}
	// A lone component is sufficient only if it accounts for the full total.
	detail := &meter.CacheWriteBreakdown{FiveMinuteTokens: five, OneHourTokens: hour}
	d.CacheWrite = detail
	if !known {
		return d
	}
	base, projected := r, r
	if r.defaultWrites != nil {
		base = *r.defaultWrites
	} else {
		projected = r.WithExplicitCache(false, true)
	}
	detail.FiveMinuteRate = copyInt64Ptr(base.writeAt(above))
	detail.OneHourRate = copyInt64Ptr(projected.writeAt(above))
	if !validMicrodollarPtr(detail.FiveMinuteRate) || !validMicrodollarPtr(detail.OneHourRate) {
		d.CacheWrite = nil
		return d
	}
	amount := new(big.Int)
	add := func(count int64, rate *int64) bool {
		if count == 0 {
			return true
		}
		if rate == nil {
			return false
		}
		amount.Add(amount, new(big.Int).Mul(big.NewInt(count), big.NewInt(*rate)))
		return true
	}
	if !add(five, detail.FiveMinuteRate) || !add(hour, detail.OneHourRate) {
		return d
	}
	sum.Add(sum, amount)
	// Only the display uses a blended unit price. Settlement rounds once,
	// after all dimensions have contributed their exact picodollars.
	d.PriceStatus = "known"
	d.Cost, _ = new(big.Rat).SetFrac(amount, big.NewInt(1e12)).Float64()
	if total > 0 {
		d.UnitPrice = d.Cost / float64(total)
	}
	return d
}

// ForWriteHold reserves direct Anthropic writes at the higher one-hour
// rate. The exact split is available only after the provider replies.
func (r ResolvedRates) ForWriteHold() ResolvedRates {
	if r.splitWrites && r.defaultWrites == nil {
		return r.WithExplicitCache(false, true)
	}
	return r
}
