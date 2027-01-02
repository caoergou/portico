package pricing

import (
	"math"
	"math/big"
	"slices"

	"github.com/caoergou/tollarch/internal/catalog"
)

// This file is everything that only an account with official pricing runs. The
// arithmetic of every other account is in billing_policy.go and does not use it.

// OfficialTerms says how an account charges the official price of a maker: times the
// cost factor of the account, in Currency. A price that the maker publishes in
// Currency needs no more. One in USD is converted at a fixed rate, the one of the
// contract. It is not the exchange rate that spending limits use.
type OfficialTerms struct {
	Currency   string `json:"currency"`
	RateMicros int64  `json:"rate_micros"` // units of Currency for one USD, times 1e6
}

// OfficialCharge says how an account came from the price of a maker to its own.
type OfficialCharge struct {
	OfficialTerms
	// From is the currency of the maker's price. The rate counts only when it is
	// not the one of the account.
	From string `json:"from"`
	// Converted marks a price in USD that the catalog worked out itself, because the
	// maker publishes in another currency. It applies only after a decision.
	Converted bool `json:"converted,omitempty"`
}

// Stated is the price before the terms of the account, for example that of the maker.
func (r ResolvedRates) Stated() ResolvedRates {
	if r.stated == nil {
		return ResolvedRates{Source: SourceUnknown}
	}
	return *r.stated
}

// MaxOfficialRateMicros is a million units of a currency for one USD.
const MaxOfficialRateMicros int64 = 1_000_000_000_000

// Valid reports whether the terms state a currency and a rate. One USD is one USD.
func (t OfficialTerms) Valid() bool {
	return ValidCurrency(t.Currency) && t.RateMicros > 0 && t.RateMicros <= MaxOfficialRateMicros &&
		(t.Currency != "USD" || t.RateMicros == 1_000_000)
}

// Match returns the official price of the model, or of the model whose price an
// administrator accepted for it, when there is no doubt which entry is meant.
func (r Request) Match() *OfficialLink {
	if r.Policy.Official == nil {
		return nil
	}
	for _, name := range []string{r.Model, r.BaseModel} {
		if p, ok := r.Catalog.OfficialMatch(name, r.Policy.Official.Currency); ok {
			return &OfficialLink{List: p.List.ID, Model: p.Model}
		}
	}
	return nil
}

// published returns the maker's price from which the terms of the account start.
func (r Request) published(card catalog.ModelInfoCard) ResolvedRates {
	quote, converted := catalog.PublishedQuote(card, r.Policy.Official.Currency)
	rates := quoteRates(quote, card)
	rates.Charged = &OfficialCharge{OfficialTerms: *r.Policy.Official, From: quote.Currency, Converted: converted}
	return rates
}

// charge applies the terms to a price: the multiplier, and to a maker's price in another
// currency the rate as well. Without a stated multiplier or rate the price is unknown:
// neither is ever taken for 1 or for zero.
func (p AccountBillingPolicy) charge(rates ResolvedRates) ResolvedRates {
	if rates.Source == SourceUnknown || !p.Official.Valid() || p.CostFactorBPS == nil || *p.CostFactorBPS <= 0 || *p.CostFactorBPS > MaxCostFactorBPS {
		return ResolvedRates{Source: SourceUnknown}
	}
	by := share{*p.CostFactorBPS, 10_000}
	stated := rates
	stated.Charged = nil
	if rates.Charged != nil {
		if rates.Charged.From != p.Official.Currency {
			by.num, by.den = by.num*p.Official.RateMicros, by.den*1_000_000
		}
		rates.FactoredSource, rates.Currency = rates.Source, p.Official.Currency
	} else if *p.CostFactorBPS != DefaultCostFactorBPS {
		rates.FactoredSource, rates.Source = rates.Source, SourceRateCard // see adjust
	}
	rates.stated, rates.by = &stated, by
	for _, amount := range []**int64{&rates.InputMicrodollarsPer1M, &rates.OutputMicrodollarsPer1M, &rates.CacheReadMicrodollarsPer1M,
		&rates.CacheWriteMicrodollarsPer1M, &rates.ExplicitCacheReadMicrodollarsPer1M, &rates.CacheWrite1hMicrodollarsPer1M} {
		*amount = chargedAmount(*amount, by)
	}
	if rates.InputMicrodollarsPer1M == nil || rates.OutputMicrodollarsPer1M == nil {
		return ResolvedRates{Source: SourceUnknown}
	}
	rates.Tiers = slices.Clone(rates.Tiers)
	for i := range rates.Tiers {
		t := &rates.Tiers[i]
		for _, amount := range []**int64{&t.InputMicrodollarsPer1M, &t.OutputMicrodollarsPer1M, &t.CacheReadMicrodollarsPer1M, &t.CacheWriteMicrodollarsPer1M} {
			*amount = chargedAmount(*amount, by)
		}
	}
	return rates
}

// chargedExplicitCache is WithExplicitCache for a price at the terms of the account. It
// starts from the stated price, so that each amount is rounded once.
func (r ResolvedRates) chargedExplicitCache(marked, oneHour bool) ResolvedRates {
	from, by := r.Stated(), r.by
	base := from.InputMicrodollarsPer1M
	quote := func(input, exact *int64, bps int64) *int64 {
		switch {
		case exact != nil && base != nil && input != nil && *base > 0 && *input != *base:
			return chargedAmount(exact, share{*input, *base}, by)
		case exact != nil:
			return chargedAmount(exact, by)
		}
		return chargedAmount(input, share{bps, 10_000}, by)
	}
	// At may already have discounted the standard cache price before the
	// provider reports an hourly write. Apply the same discount once.
	special := func(input, exact *int64, bps int64) *int64 {
		amount := quote(input, exact, bps)
		if from.OffPeak != nil && r.OffPeak == nil {
			return scaleMicroRateBPS(amount, from.OffPeak.InputBps)
		}
		return amount
	}
	// A stated price that is unknown stays unknown: the ordinary cache price is another one.
	reprice := func(input *int64, read, write **int64) {
		if exact := from.ExplicitCacheReadMicrodollarsPer1M; marked && (exact != nil || from.ExplicitCacheReadBps > 0) {
			*read = special(input, exact, from.ExplicitCacheReadBps)
		}
		if exact := from.CacheWrite1hMicrodollarsPer1M; oneHour && (exact != nil || from.CacheWrite1hBps > 0) {
			*write = special(input, exact, from.CacheWrite1hBps)
		}
	}
	reprice(base, &r.CacheReadMicrodollarsPer1M, &r.CacheWriteMicrodollarsPer1M)
	r.Tiers = slices.Clone(r.Tiers)
	for i := range r.Tiers {
		reprice(from.Tiers[i].InputMicrodollarsPer1M, &r.Tiers[i].CacheReadMicrodollarsPer1M, &r.Tiers[i].CacheWriteMicrodollarsPer1M)
	}
	return r
}

// share is a factor of a price. den is positive.
type share struct{ num, den int64 }

// chargedAmount returns the maker's amount times all factors, rounded once, half up and
// saturating. A positive one never becomes zero because it is small. One that nobody
// knows, missing or below zero, stays unknown (INV-03).
func chargedAmount(stated *int64, by ...share) *int64 {
	if stated == nil || *stated < 0 {
		return nil
	}
	num, den := big.NewInt(*stated), big.NewInt(1)
	for _, f := range by {
		num.Mul(num, big.NewInt(f.num))
		den.Mul(den, big.NewInt(f.den))
	}
	positive := num.Sign() > 0
	num.Add(num, new(big.Int).Rsh(den, 1))
	num.Quo(num, den)
	out := int64(math.MaxInt64)
	if num.IsInt64() {
		out = num.Int64()
	}
	if out == 0 && positive {
		out = 1
	}
	return &out
}
