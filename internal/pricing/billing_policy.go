package pricing

import (
	"math"
	"math/big"
	"strings"

	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/manifest"
)

// BillingMode defines how a supplier account settles model usage.
type BillingMode string

const (
	BillingPayGo             BillingMode = "paygo"
	BillingSubscriptionQuota BillingMode = "subscription_quota" // e.g., Coding Plan flat-rate quota
	BillingFreePool          BillingMode = "free_pool"          // e.g., self-hosted vLLM/Ollama GPU pool

	DefaultCostFactorBPS int64 = 10_000
	MaxCostFactorBPS     int64 = 1_000_000 // up to 100x
)

// ValidBillingMode reports whether mode is empty (defaults to paygo) or one of
// the three supported settlement modes.
func ValidBillingMode(mode string) bool {
	switch BillingMode(strings.TrimSpace(mode)) {
	case "", BillingPayGo, BillingSubscriptionQuota, BillingFreePool:
		return true
	default:
		return false
	}
}

// AccountBillingPolicy captures optional account-level negotiated discount factors,
// flat-rate Coding Plan / self-hosted modes, and preferred catalog currency (e.g. CNY vs USD).
type AccountBillingPolicy struct {
	Mode              BillingMode `json:"billing_mode,omitempty"`
	CostFactorBPS     *int64      `json:"cost_factor_bps,omitempty"`
	PreferredCurrency string      `json:"preferred_currency,omitempty"`
	// Official is set when the account charges the official prices of the makers.
	Official *OfficialTerms `json:"official_pricing,omitempty"`
}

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

	stated *ResolvedRates // the maker's price
	by     ratio          // what it is multiplied by
}

// Stated is the price of the maker, before the terms of the account.
func (c OfficialCharge) Stated() ResolvedRates {
	if c.stated == nil {
		return ResolvedRates{Source: SourceUnknown}
	}
	return *c.stated
}

// MaxOfficialRateMicros is a million units of a currency for one USD.
const MaxOfficialRateMicros int64 = 1_000_000_000_000

// Valid reports whether the terms state a currency and a rate. One USD is one USD.
func (t OfficialTerms) Valid() bool {
	return ValidCurrency(t.Currency) && t.RateMicros > 0 && t.RateMicros <= MaxOfficialRateMicros &&
		(t.Currency != "USD" || t.RateMicros == 1_000_000)
}

// charge returns what a maker's price in the currency from is multiplied by. ok is
// false without a stated multiplier or rate: neither is ever taken for 1 or for zero.
func (p AccountBillingPolicy) charge(from string) (by ratio, ok bool) {
	if p.Official == nil || !p.Official.Valid() || p.CostFactorBPS == nil || *p.CostFactorBPS <= 0 || *p.CostFactorBPS > MaxCostFactorBPS {
		return ratio{}, false
	}
	by = ratio{num: *p.CostFactorBPS, den: 10_000, neverFree: true}
	if from != p.Official.Currency {
		by.num, by.den = by.num*p.Official.RateMicros, by.den*1_000_000
	}
	return by, true
}

// EffectiveFactorBPS returns the active basis-point multiplier (10000 = 1.00x).
func (p AccountBillingPolicy) EffectiveFactorBPS() int64 {
	switch p.Mode {
	case BillingSubscriptionQuota, BillingFreePool:
		return 0
	}
	if p.CostFactorBPS == nil {
		return DefaultCostFactorBPS
	}
	if *p.CostFactorBPS < 0 {
		return 0
	}
	if *p.CostFactorBPS > MaxCostFactorBPS {
		return MaxCostFactorBPS
	}
	return *p.CostFactorBPS
}

// ratio is a factor of a price. den is positive.
type ratio struct {
	num, den int64
	// neverFree keeps a positive price from becoming zero because it is small. Only the
	// terms for official prices have it, and always as the last step: the result is no
	// base for another share.
	neverFree bool
}

func bps(n int64) ratio { return ratio{num: max(n, 0), den: 10_000} }

// scaleMicros returns the rate times all factors. It is the only place that rounds a
// unit price: once, half up and saturating.
func scaleMicros(rate *int64, by ...ratio) *int64 {
	if rate == nil {
		return nil
	}
	num, den, neverFree := big.NewInt(max(*rate, 0)), big.NewInt(1), false
	for _, f := range by {
		num.Mul(num, big.NewInt(f.num))
		den.Mul(den, big.NewInt(f.den))
		neverFree = neverFree || f.neverFree
	}
	neverFree = neverFree && num.Sign() > 0
	num.Add(num, new(big.Int).Rsh(den, 1))
	num.Quo(num, den)
	out := int64(math.MaxInt64)
	if num.IsInt64() {
		out = num.Int64()
	}
	if out == 0 && neverFree {
		out = 1
	}
	return &out
}

// ResolveManifestModelRates converts a declarative KindModel manifest (Supplier Pack)
// into integer ResolvedRates so both managed Deployments and manifest-defined models
// execute through the identical ComputeMicrodollarsWithTier integer pipeline (B6, INV-04).
func ResolveManifestModelRates(m *manifest.Manifest, cat *catalog.Catalog, modelID string) ResolvedRates {
	if m == nil {
		return ResolvedRates{Source: SourceUnknown}
	}
	if manifestUsesCatalog(m) {
		return CatalogReferenceRates(cat, m.Provider(), modelID)
	}
	var (
		inPtr, outPtr, crPtr, cwPtr *int64
		currency                    = "USD"
	)
	for _, md := range m.Meter {
		p := md.Price
		if p.Currency != "" && p.Currency != currency {
			inPtr, outPtr, crPtr, cwPtr = nil, nil, nil, nil
			currency = strings.ToUpper(strings.TrimSpace(p.Currency))
		}
		if p.InputPerMTok != nil {
			inPtr = catalog.USDToMicrodollars(p.InputPerMTok)
		}
		if p.OutputPerMTok != nil {
			outPtr = catalog.USDToMicrodollars(p.OutputPerMTok)
		}
		if p.CacheReadPerMTok != nil {
			crPtr = catalog.USDToMicrodollars(p.CacheReadPerMTok)
		}
		if p.CacheWritePerMTok != nil {
			cwPtr = catalog.USDToMicrodollars(p.CacheWritePerMTok)
		}
	}
	if !ValidCurrency(currency) || inPtr == nil || outPtr == nil {
		return ResolvedRates{Source: SourceUnknown}
	}
	return ResolvedRates{
		Source:                      SourceRateCard,
		Currency:                    currency,
		InputMicrodollarsPer1M:      inPtr,
		OutputMicrodollarsPer1M:     outPtr,
		CacheReadMicrodollarsPer1M:  crPtr,
		CacheWriteMicrodollarsPer1M: cwPtr,
	}
}
