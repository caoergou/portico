package pricing

import (
	"math/big"
	"slices"

	"github.com/caoergou/tollarch/internal/meter"
)

// These entries annotate cache_write_tokens. They are never additional
// dimensions in the ledger, in a prompt size or in a translated response.
const (
	Write5m           = "cache_write_5m_tokens"
	Write1h           = "cache_write_1h_tokens"
	InvalidCacheWrite = "invalid_cache_write"
	// A damaged optional read makes the receipt incomplete until corrected.
	InvalidCacheRead = "invalid_cache_read"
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

// A negative quote becomes nil under a contract. It still identifies a
// separate lifetime and must not fall back to the five-minute rate.
func (r ResolvedRates) hasHourlyWrite() bool {
	return r.CacheWrite1hBps > 0 || r.CacheWrite1hMicrodollarsPer1M != nil ||
		r.stated != nil && r.stated.CacheWrite1hMicrodollarsPer1M != nil
}

// writePrices gives the same two choices to settlement and reservation.
// A route with only an explicit one-hour price and no standard write
// quote still needs the request marker to opt in to that special price.
func (r ResolvedRates) writePrices() (standard, hour ResolvedRates) {
	if r.defaultWrites != nil {
		return *r.defaultWrites, r
	}
	if r.hasHourlyWrite() && (r.splitWrites || r.CacheWriteMicrodollarsPer1M != nil) {
		return r, r.WithExplicitCache(false, true)
	}
	return r, r
}

// priceCacheWrites returns one dimension so that the same total is used in
// the ledger, limits, exports and client statistics. A missing or conflicting
// breakdown cannot turn into a single, arbitrarily chosen price.
func priceCacheWrites(r ResolvedRates, u Usage, total, above int64, currency string, known bool, sum *big.Int) meter.Dim {
	d := meter.Dim{Dim: "cache_write_tokens", Quantity: float64(total), PriceStatus: "unknown"}
	short, hasShort := u[Write5m]
	long, hasLong := u[Write1h]
	five, ok5 := validTokenQuantity(short)
	hour, ok1 := validTokenQuantity(long)
	if _, bad := u[InvalidCacheWrite]; bad || !ok5 || !ok1 || five+hour > total || (hasShort && hasLong && five+hour != total) {
		return d
	}
	base, projected := r.writePrices()
	standardRate, hourRate := base.writeAt(above), projected.writeAt(above)
	if five+hour == total {
		d.CacheWrite = &meter.CacheWriteBreakdown{FiveMinuteTokens: five, OneHourTokens: hour}
	}
	if !known || !validMicrodollarPtr(standardRate) || !validMicrodollarPtr(hourRate) {
		return d
	}
	if d.CacheWrite != nil {
		d.CacheWrite.RateCurrency = currency
		d.CacheWrite.FiveMinuteRate = copyInt64Ptr(standardRate)
		d.CacheWrite.OneHourRate = copyInt64Ptr(hourRate)
	} else {
		// An incomplete receipt still suffices at a single price. Never
		// invent quantities for the missing part of the audit record.
		if standardRate == nil || hourRate == nil || *standardRate != *hourRate {
			return d
		}
		five, hour = total, 0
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
	if !add(five, standardRate) || !add(hour, hourRate) {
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

// ForWriteHold reserves the higher write rate at every reachable tier.
// The exact split is available only after the provider replies.
func (r ResolvedRates) ForWriteHold() ResolvedRates {
	base, hour := r.writePrices()
	if hour.defaultWrites == nil {
		return r
	}
	higher := func(a, b *int64) *int64 {
		if b == nil || a != nil && *a > *b {
			return a
		}
		return b
	}
	r.CacheWriteMicrodollarsPer1M = higher(base.writeAt(0), hour.writeAt(0))
	r.Tiers = slices.Clone(r.Tiers)
	for i, t := range r.Tiers {
		r.Tiers[i].CacheWriteMicrodollarsPer1M = higher(base.writeAt(t.AboveTokens), hour.writeAt(t.AboveTokens))
	}
	return r
}
