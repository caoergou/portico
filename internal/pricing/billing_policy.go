package pricing

import (
	"math"
	"math/big"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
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

func scaleMicroRateBPS(rate *int64, bps int64) *int64 {
	if rate == nil {
		return nil
	}
	if bps <= 0 {
		return new(int64)
	}
	return scaleMicros(rate, bps, DefaultCostFactorBPS)
}

// scaleMicros returns rate*num/den, rounded half up and saturating.
func scaleMicros(rate *int64, num, den int64) *int64 {
	// A negative price means unknown. Neither a discount nor a context tier
	// may round it into a free rate.
	if *rate <= 0 || num == den {
		return copyInt64Ptr(rate)
	}
	prod := new(big.Int).Mul(big.NewInt(*rate), big.NewInt(num))
	prod.Add(prod, big.NewInt(den/2))
	prod.Quo(prod, big.NewInt(den))
	out := int64(math.MaxInt64)
	if prod.IsInt64() {
		out = prod.Int64()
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
