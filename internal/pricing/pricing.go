// Package pricing turns reported usage into priced meter dimensions using a
// plugin's manifest and, for models, the catalog.
package pricing

import (
	"math"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

// Usage is what an adapter reports: dimension -> quantity. Models report
// input_tokens, output_tokens and cache_read_tokens; image adapters may report
// pixels to choose a tier.
type Usage map[string]float64

// Price computes meter dimensions for one call.
func Price(m *manifest.Manifest, cat *catalog.Catalog, model string, u Usage) []meter.Dim {
	dims, _ := PriceWithTier(m, cat, model, u)
	return dims
}

// PriceWithTier computes meter dimensions for one call and reports the applied
// context tier threshold (in tokens), or 0 when base rates apply.
func PriceWithTier(m *manifest.Manifest, cat *catalog.Catalog, model string, u Usage) ([]meter.Dim, int) {
	if m.Kind == manifest.KindModel {
		return priceModelWithTier(m, cat, model, u)
	}
	var out []meter.Dim
	used := map[string]bool{}
	for _, md := range m.Meter {
		if md.Dim == "tokens" && md.Price.From == "catalog" {
			modelID := model
			if modelID == "" {
				modelID = m.Upstream.Model
			}
			providerID := ""
			if m.Catalog != nil {
				providerID = m.Catalog.Provider
			}
			rates := CatalogReferenceRates(cat, providerID, modelID)
			tokenUsage := Usage{}
			for _, tk := range []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", Write5m, Write1h, InvalidCacheWrite, InvalidCacheRead} {
				if v, ok := u[tk]; ok {
					tokenUsage[tk] = v
					used[tk] = true
				}
			}
			used["tokens"] = true
			if len(tokenUsage) > 0 {
				_, tokenDims, _ := ComputeMicrodollars(rates, tokenUsage)
				out = append(out, tokenDims...)
			} else if q, ok := u["tokens"]; ok {
				out = append(out, meter.Dim{Dim: "tokens", Quantity: q, PriceStatus: "unknown"})
			}
			continue
		}
		q, ok := u[md.Dim]
		if !ok {
			if n, isNum := md.Quantity.(int); isNum {
				q, ok = float64(n), true // e.g. quantity: 1 for a flat per-call dimension
			}
		}
		if !ok {
			continue
		}
		used[md.Dim] = true
		if md.Price.From == "catalog" || md.Price.Currency == "" {
			out = append(out, meter.Dim{Dim: md.Dim, Quantity: q, PriceStatus: "unknown"})
			continue
		}
		unit := md.Price.PerUnit
		if len(md.Price.Tiers) > 0 {
			unit = tierPrice(md.Price.Tiers, u["pixels"])
		}
		out = append(out, meter.Dim{Dim: md.Dim, Quantity: q, UnitPrice: unit, Currency: md.Price.Currency, Cost: q * unit, PriceStatus: "known"})
	}
	// Report unquoted usage dimensions explicitly as PriceStatus: "unknown" (INV-03: unknown is never $0).
	var rest []string
	for k := range u {
		if !used[k] && k != "pixels" {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		out = append(out, meter.Dim{Dim: k, Quantity: u[k], PriceStatus: "unknown"})
	}
	return out, 0
}

func tierPrice(tiers []manifest.Tier, pixels float64) float64 {
	for _, t := range tiers {
		if pixels <= t.MaxPixels {
			return t.PerUnit
		}
	}
	return tiers[len(tiers)-1].PerUnit
}

func manifestUsesCatalog(m *manifest.Manifest) bool {
	if m == nil {
		return false
	}
	for _, md := range m.Meter {
		if md.Price.From == "catalog" {
			return true
		}
	}
	return false
}

// ModelRates supplies both the portal's price list and ledger pricing.
// A missing dimension is unpriced; an explicit zero is a known free rate.
func ModelRates(m *manifest.Manifest, cat *catalog.Catalog, model string) (map[string]float64, string, int) {
	rates := map[string]float64{}
	currency := "USD"
	fromCatalog := false
	for _, md := range m.Meter {
		p := md.Price
		if p.From == "catalog" {
			fromCatalog = true
			continue
		}
		if p.Currency != "" && p.Currency != currency {
			// The returned price list has one currency. Never relabel older rates.
			clear(rates)
			currency = p.Currency
		}
		if p.InputPerMTok != nil {
			rates["input_tokens"] = *p.InputPerMTok
		}
		if p.OutputPerMTok != nil {
			rates["output_tokens"] = *p.OutputPerMTok
		}
		if p.CacheReadPerMTok != nil {
			rates["cache_read_tokens"] = *p.CacheReadPerMTok
		}
		if p.CacheWritePerMTok != nil {
			rates["cache_write_tokens"] = *p.CacheWritePerMTok
		}
	}
	if cat != nil {
		if cm, ok := cat.Lookup(m.Provider(), model); ok {
			if fromCatalog {
				clear(rates)
				currency = "USD"
				for dim, unit := range map[string]*float64{
					"input_tokens":       cm.Input,
					"output_tokens":      cm.Output,
					"cache_read_tokens":  cm.Cache,
					"cache_write_tokens": cm.CacheWrite,
				} {
					if unit != nil {
						rates[dim] = *unit
					}
				}
			}
			return rates, currency, cm.Context
		}
	}
	return rates, currency, 0
}

func totalPromptContextTokens(u Usage) (*big.Int, bool) {
	rawIn, hasIn := u["input_tokens"]
	if !hasIn {
		return nil, false
	}
	inTok, ok := validTokenQuantity(rawIn)
	if !ok {
		return nil, false
	}
	total := big.NewInt(inTok)
	for _, key := range []string{"cache_read_tokens", "cache_write_tokens"} {
		raw, reported := u[key]
		if !reported {
			continue
		}
		tok, ok := validTokenQuantity(raw)
		if !ok {
			return nil, false
		}
		total.Add(total, big.NewInt(tok))
	}
	return total, true
}

// ModelBoundRates returns the per-dimension upper-bound rates for a static model
// reservation, taking the maximum across base rates and any catalog context tier
// reachable when prompt input exceeds tier.AboveTokens.
func ModelBoundRates(m *manifest.Manifest, cat *catalog.Catalog, model string, input int64) map[string]float64 {
	rates, _, _ := ModelRates(m, cat, model)
	if !manifestUsesCatalog(m) || cat == nil {
		return rates
	}
	cm, ok := cat.Lookup(m.Provider(), model)
	if !ok {
		return rates
	}
	if long := CatalogReferenceRates(cat, m.Provider(), model).ForWriteHold(); long.CacheWrite1hBps > 0 || long.CacheWrite1hMicrodollarsPer1M != nil {
		include := func(p *int64) {
			if p != nil {
				rates["cache_write_tokens"] = max(rates["cache_write_tokens"], float64(*p)/1e6)
			}
		}
		include(long.CacheWriteMicrodollarsPer1M)
		for _, t := range long.Tiers {
			if input > t.AboveTokens {
				include(t.CacheWriteMicrodollarsPer1M)
			}
		}
	}
	for _, tier := range cm.Tiers {
		if tier.AboveTokens > 0 && input > tier.AboveTokens {
			for dim, unit := range map[string]*float64{
				"input_tokens":       tier.Input,
				"output_tokens":      tier.Output,
				"cache_read_tokens":  tier.Cache,
				"cache_write_tokens": tier.CacheWrite,
			} {
				if unit == nil {
					continue
				}
				if prev, exists := rates[dim]; !exists || *unit > prev {
					rates[dim] = *unit
				}
			}
		}
	}
	return rates
}

func priceModelWithTier(m *manifest.Manifest, cat *catalog.Catalog, model string, u Usage) ([]meter.Dim, int) {
	_, invalidRead := u[InvalidCacheRead]
	if invalidRead || u.hasWriteDetails() || u["cache_write_tokens"] > 0 && manifestUsesCatalog(m) && m.Provider() == "anthropic" {
		_, dims, _, tier := ComputeMicrodollarsWithTier(ResolveManifestModelRates(m, cat, model), u)
		return dims, tier
	}
	rates, currency, _ := ModelRates(m, cat, model)
	appliedTier := 0
	if manifestUsesCatalog(m) && cat != nil {
		if cm, ok := cat.Lookup(m.Provider(), model); ok && len(cm.Tiers) > 0 {
			if totalCtx, valid := totalPromptContextTokens(u); valid {
				var matched *catalog.CostTier
				for i := range cm.Tiers {
					tier := &cm.Tiers[i]
					if tier.AboveTokens > 0 && totalCtx.Cmp(big.NewInt(tier.AboveTokens)) > 0 {
						matched = tier
					}
				}
				if matched != nil {
					clear(rates)
					currency = "USD"
					for dim, unit := range map[string]*float64{
						"input_tokens":       matched.Input,
						"output_tokens":      matched.Output,
						"cache_read_tokens":  matched.Cache,
						"cache_write_tokens": matched.CacheWrite,
					} {
						if unit != nil {
							rates[dim] = *unit
						}
					}
					appliedTier = int(matched.AboveTokens)
				}
			}
		}
	}
	var dims []meter.Dim
	for _, name := range []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens"} {
		q, reported := u[name]
		if !reported {
			continue
		}
		d := meter.Dim{Dim: name, Quantity: q, PriceStatus: "unknown"}
		if rate, known := rates[name]; known {
			d.PriceStatus, d.Currency = "known", currency
			d.UnitPrice, d.Cost = rate/1e6, q*rate/1e6
		}
		dims = append(dims, d)
	}
	return dims, appliedTier
}

// Quantities flattens dims for quota accounting, adding "calls": 1 and "tokens".
func Quantities(dims []meter.Dim) map[string]float64 {
	q := map[string]float64{"calls": 1}
	for _, d := range dims {
		if !d.Counted() {
			continue
		}
		q[d.Dim] += d.Quantity
		if d.Dim == "input_tokens" || d.Dim == "output_tokens" {
			q["tokens"] += d.Quantity
		}
	}
	return q
}

// PriceSource distinguishes explicit rate cards, catalog list rates, and unpriced models.
type PriceSource string

const (
	SourceRateCard  PriceSource = "rate_card"  // set by an administrator
	SourceProvider  PriceSource = "provider"   // stated by the provider's own model list
	SourceCatalog   PriceSource = "catalog"    // the public catalog
	SourceBaseModel PriceSource = "base_model" // the price of another model, accepted by an administrator
	SourceOfficial  PriceSource = "official"   // the maker's price, chosen by an administrator; "official:<list>"
	SourceUnknown   PriceSource = "unknown"
)

// List returns the price list of a linked price: "official:<list>", or
// "catalog:<list>" when the list is not that of the maker.
func (s PriceSource) List() (string, bool) {
	_, list, linked := strings.Cut(string(s), ":")
	return list, linked
}

func (s PriceSource) known() bool { return meter.KnownPriceSource(string(s)) }

// PriceTier specifies per-1M-token integer rates (in millionths of Currency)
// that take effect when a request's total prompt context tokens strictly exceed
// AboveTokens.
type PriceTier struct {
	AboveTokens                 int64  `json:"above_tokens"`
	InputMicrodollarsPer1M      *int64 `json:"input_microdollars_per_1m,omitempty"`
	OutputMicrodollarsPer1M     *int64 `json:"output_microdollars_per_1m,omitempty"`
	CacheReadMicrodollarsPer1M  *int64 `json:"cache_read_microdollars_per_1m,omitempty"`
	CacheWriteMicrodollarsPer1M *int64 `json:"cache_write_microdollars_per_1m,omitempty"`
}

// RateCard specifies deployment-level per-1M-token rates in integer millionths
// of Currency. The field names predate prices in other currencies.
type RateCard struct {
	ContextThresholdTokens      *int64 `json:"context_threshold_tokens,omitempty"`
	Currency                    string `json:"currency,omitempty"`
	InputMicrodollarsPer1M      *int64 `json:"input_microdollars_per_1m,omitempty"`
	OutputMicrodollarsPer1M     *int64 `json:"output_microdollars_per_1m,omitempty"`
	CacheReadMicrodollarsPer1M  *int64 `json:"cache_read_microdollars_per_1m,omitempty"`
	CacheWriteMicrodollarsPer1M *int64 `json:"cache_write_microdollars_per_1m,omitempty"`
	// Cache lifetime rules, kept when a catalog price is saved as an own price.
	ExplicitCacheReadBps               int64       `json:"explicit_cache_read_bps,omitempty"`
	CacheWrite1hBps                    int64       `json:"cache_write_1h_bps,omitempty"`
	ExplicitCacheReadMicrodollarsPer1M *int64      `json:"explicit_cache_read_microdollars_per_1m,omitempty"`
	CacheWrite1hMicrodollarsPer1M      *int64      `json:"cache_write_1h_microdollars_per_1m,omitempty"`
	SearchPerCallMicrodollars          *int64      `json:"search_per_call_microdollars,omitempty"`
	Tiers                              []PriceTier `json:"tiers,omitempty"`
}

// ResolvedRates holds integer rates per 1M tokens, in millionths of Currency,
// along with explicit provenance.
type ResolvedRates struct {
	// Preserve the default write prices when the request selects one hour
	// for the hold. A Messages receipt can report both lifetimes.
	defaultWrites *ResolvedRates
	// Direct Anthropic can report mixed durations even when the request
	// marker used to price the hold was outside messages (e.g. a tool).
	splitWrites bool

	ContextThresholdTokens      int64       `json:"context_threshold_tokens,omitempty"`
	Source                      PriceSource `json:"source"`
	Currency                    string      `json:"currency,omitempty"`
	InputMicrodollarsPer1M      *int64      `json:"input_microdollars_per_1m,omitempty"`
	OutputMicrodollarsPer1M     *int64      `json:"output_microdollars_per_1m,omitempty"`
	CacheReadMicrodollarsPer1M  *int64      `json:"cache_read_microdollars_per_1m,omitempty"`
	CacheWriteMicrodollarsPer1M *int64      `json:"cache_write_microdollars_per_1m,omitempty"`
	Tiers                       []PriceTier `json:"tiers,omitempty"`
	// Catalog rules; see WithExplicitCache.
	ExplicitCacheReadBps int64 `json:"explicit_cache_read_bps,omitempty"`
	CacheWrite1hBps      int64 `json:"cache_write_1h_bps,omitempty"`
	// Exact prices for the same two cases. They take precedence and follow the
	// input price of a context tier.
	ExplicitCacheReadMicrodollarsPer1M *int64 `json:"explicit_cache_read_microdollars_per_1m,omitempty"`
	CacheWrite1hMicrodollarsPer1M      *int64 `json:"cache_write_1h_microdollars_per_1m,omitempty"`
	// ReadAt is when the provider's list stated the price, or the date of the
	// public catalog that has it.
	ReadAt *time.Time `json:"read_at,omitempty"`
	// BaseModel is the model whose price applies, for base_model and official.
	BaseModel string `json:"base_model,omitempty"`
	// FactoredSource is where the price came from before the account's cost
	// factor, which makes Source rate_card, except for an official price. It is
	// empty without a factor.
	FactoredSource PriceSource `json:"-"`
	// Charged is set when the amounts are an official price at the terms of the
	// account.
	Charged *OfficialCharge `json:"-"`
	// stated is the price before the terms of an account that charges official prices,
	// and by is what it was multiplied by. Every price of such an account has them.
	stated *ResolvedRates
	by     share
	// OffPeak is the discount outside peak hours that the rates do not contain yet; see At.
	OffPeak *catalog.OffPeakSchedule `json:"-"`
}

// WithExplicitCache returns the rates of a request whose prompt carries
// cache_control breakpoints (marked). Some providers read such a cache at another price than one they
// matched on their own, and never mix the two in one request. oneHour is true
// when a breakpoint asks for a one-hour lifetime. Reported durations take
// precedence. Direct Anthropic also reserves enough for tool breakpoints.
func (r ResolvedRates) WithExplicitCache(marked, oneHour bool) ResolvedRates {
	// Preserve the charged five-minute rates before either projection. A
	// provider can report both lifetimes even when the request asked for one.
	if oneHour && r.defaultWrites == nil && r.hasHourlyWrite() {
		baseRates := r
		r.defaultWrites = &baseRates
	}
	if r.stated != nil {
		return r.chargedExplicitCache(marked, oneHour)
	}
	base := r.InputMicrodollarsPer1M
	special := func(input, exact *int64, bps int64) *int64 {
		switch {
		case exact != nil && base != nil && input != nil && *base > 0 && *input != *base:
			return scaleMicros(exact, *input, *base)
		case exact != nil:
			return copyInt64Ptr(exact)
		case bps > 0:
			return scaleMicroRateBPS(input, bps)
		}
		return nil
	}
	reprice := func(input *int64, read, write **int64) {
		if p := special(input, r.ExplicitCacheReadMicrodollarsPer1M, r.ExplicitCacheReadBps); marked && p != nil {
			*read = p
		}
		if p := special(input, r.CacheWrite1hMicrodollarsPer1M, r.CacheWrite1hBps); oneHour && p != nil {
			*write = p
		}
	}
	reprice(r.InputMicrodollarsPer1M, &r.CacheReadMicrodollarsPer1M, &r.CacheWriteMicrodollarsPer1M)
	r.Tiers = slices.Clone(r.Tiers)
	for i := range r.Tiers {
		t := &r.Tiers[i]
		reprice(t.InputMicrodollarsPer1M, &t.CacheReadMicrodollarsPer1M, &t.CacheWriteMicrodollarsPer1M)
	}
	return r
}

func copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func validMicrodollarPtr(p *int64) bool {
	return p == nil || *p >= 0
}

func validPriceTier(t PriceTier) bool {
	return t.AboveTokens > 0 && t.AboveTokens <= maxExactTokenQuantity &&
		t.InputMicrodollarsPer1M != nil && *t.InputMicrodollarsPer1M >= 0 &&
		t.OutputMicrodollarsPer1M != nil && *t.OutputMicrodollarsPer1M >= 0 &&
		validMicrodollarPtr(t.CacheReadMicrodollarsPer1M) &&
		validMicrodollarPtr(t.CacheWriteMicrodollarsPer1M)
}

func cloneAndSortPriceTiers(in []PriceTier) ([]PriceTier, bool) {
	if len(in) == 0 {
		return nil, true
	}
	seen := make(map[int64]bool, len(in))
	out := make([]PriceTier, 0, len(in))
	for _, t := range in {
		if !validPriceTier(t) || seen[t.AboveTokens] {
			return nil, false
		}
		seen[t.AboveTokens] = true
		out = append(out, PriceTier{
			AboveTokens:                 t.AboveTokens,
			InputMicrodollarsPer1M:      copyInt64Ptr(t.InputMicrodollarsPer1M),
			OutputMicrodollarsPer1M:     copyInt64Ptr(t.OutputMicrodollarsPer1M),
			CacheReadMicrodollarsPer1M:  copyInt64Ptr(t.CacheReadMicrodollarsPer1M),
			CacheWriteMicrodollarsPer1M: copyInt64Ptr(t.CacheWriteMicrodollarsPer1M),
		})
	}
	slices.SortFunc(out, func(a, b PriceTier) int {
		if a.AboveTokens < b.AboveTokens {
			return -1
		}
		if a.AboveTokens > b.AboveTokens {
			return 1
		}
		return 0
	})
	return out, true
}

// ValidCurrency reports whether code is a three-letter uppercase currency code.
func ValidCurrency(code string) bool {
	return len(code) == 3 && strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
}

const maxExactTokenQuantity = 1<<53 - 1

func validTokenQuantity(q float64) (int64, bool) {
	if math.IsNaN(q) || math.IsInf(q, 0) || q < 0 || q > maxExactTokenQuantity || math.Trunc(q) != q {
		return 0, false
	}
	return int64(q), true
}

// ComputeMicrodollars computes the exact cost of one model attempt from resolved
// per-1M-token rates and reported token usage.
func ComputeMicrodollars(rates ResolvedRates, u Usage) (microdollars *int64, dims []meter.Dim, costPending bool) {
	microdollars, dims, costPending, _ = ComputeMicrodollarsWithTier(rates, u)
	return microdollars, dims, costPending
}

// A subscription or free pool has an explicit zero price for every
// dimension. An uncertain cache read cannot move it into a paid tier.
func (r ResolvedRates) zeroMarginalRates() bool {
	zero := func(p *int64) bool { return p != nil && *p == 0 }
	return len(r.Tiers) == 0 && r.defaultWrites == nil &&
		zero(r.InputMicrodollarsPer1M) && zero(r.OutputMicrodollarsPer1M) &&
		zero(r.CacheReadMicrodollarsPer1M) && zero(r.CacheWriteMicrodollarsPer1M) &&
		(r.CacheWrite1hMicrodollarsPer1M == nil || zero(r.CacheWrite1hMicrodollarsPer1M))
}

// ComputeMicrodollarsWithTier computes the exact cost of one model attempt from
// resolved per-1M-token rates (selecting the highest matching context price tier
// where total prompt context tokens strictly exceed AboveTokens) and returns the
// applied tier threshold in tokens (0 when base rates apply).
//
// Rounding rule: exact integer picodollars (tokens * microdollars_per_1m) are summed
// across all reported dimensions in arbitrary-precision math/big without intermediate
// rounding (B6), then divided by 1,000,000 using deterministic half-up rounding
// ((sum + 500_000) / 1_000_000), saturating at math.MaxInt64 (B7).
//
// Truthiness (INV-03, INV-14):
//   - Explicit zero RateCard/Catalog rates with valid input_tokens and output_tokens
//     return microdollars = 0, PriceStatus = "known", costPending = false.
//   - SourceUnknown, negative/incomplete base or tier rates, missing or invalid
//     input_tokens or output_tokens, or cache_read_tokens > 0 / cache_write_tokens > 0
//     when the active tier's cache rate pointer is nil return microdollars = nil and
//     costPending = true (never inventing $0).
func ComputeMicrodollarsWithTier(rates ResolvedRates, u Usage) (microdollars *int64, dims []meter.Dim, costPending bool, contextTierApplied int) {
	currency := strings.ToUpper(strings.TrimSpace(rates.Currency))
	if currency == "" {
		currency = "USD"
	}
	sortedTiers, tiersValid := cloneAndSortPriceTiers(rates.Tiers)
	// A damaged read count leaves the full prompt size unknown. Keep valid
	// quantities (including any previous read maximum) for limits, but do
	// not apply a tier or let a dimensions-only caller bill a partial sum.
	_, invalidRead := u[InvalidCacheRead]
	ratesKnown := (!invalidRead || rates.zeroMarginalRates()) && rates.Source.known() &&
		ValidCurrency(currency) &&
		tiersValid &&
		rates.InputMicrodollarsPer1M != nil && *rates.InputMicrodollarsPer1M >= 0 &&
		rates.OutputMicrodollarsPer1M != nil && *rates.OutputMicrodollarsPer1M >= 0 &&
		validMicrodollarPtr(rates.CacheReadMicrodollarsPer1M) &&
		validMicrodollarPtr(rates.CacheWriteMicrodollarsPer1M)

	inRate := rates.InputMicrodollarsPer1M
	outRate := rates.OutputMicrodollarsPer1M
	crRate := rates.CacheReadMicrodollarsPer1M
	cwRate := rates.CacheWriteMicrodollarsPer1M
	var writeTier int64

	if ratesKnown && len(sortedTiers) > 0 {
		if totalCtx, ok := totalPromptContextTokens(u); ok {
			var matched *PriceTier
			for i := range sortedTiers {
				if totalCtx.Cmp(big.NewInt(sortedTiers[i].AboveTokens)) > 0 {
					matched = &sortedTiers[i]
				}
			}
			if matched != nil {
				inRate = matched.InputMicrodollarsPer1M
				outRate = matched.OutputMicrodollarsPer1M
				crRate = matched.CacheReadMicrodollarsPer1M
				cwRate = matched.CacheWriteMicrodollarsPer1M
				writeTier = matched.AboveTokens
				if matched.AboveTokens <= int64(math.MaxInt) {
					contextTierApplied = int(matched.AboveTokens)
				}
			}
		}
	}

	type dimSpec struct {
		name     string
		required bool
		ratePtr  *int64
	}
	specs := []dimSpec{
		{name: "input_tokens", required: true, ratePtr: inRate},
		{name: "output_tokens", required: true, ratePtr: outRate},
		{name: "cache_read_tokens", required: false, ratePtr: crRate},
		{name: "cache_write_tokens", required: u.hasWriteDetails(), ratePtr: cwRate},
	}

	totalPicodollars := new(big.Int)
	term := new(big.Int)
	rateBig := new(big.Int)
	incomplete := !ratesKnown

	for _, spec := range specs {
		rawQ, reported := u[spec.name]
		if !reported {
			if spec.required {
				incomplete = true
			}
			continue
		}
		tok, ok := validTokenQuantity(rawQ)
		if !ok {
			incomplete = true
			continue
		}
		if spec.name == "cache_write_tokens" && (u.hasWriteDetails() || tok > 0 && rates.splitWrites) {
			d := priceCacheWrites(rates, u, tok, writeTier, currency, ratesKnown, totalPicodollars)
			if d.PriceStatus == "known" {
				d.Currency = currency
			} else {
				incomplete = true
			}
			dims = append(dims, d)
			continue
		}
		if !ratesKnown {
			dims = append(dims, meter.Dim{
				Dim:         spec.name,
				Quantity:    float64(tok),
				PriceStatus: "unknown",
			})
			incomplete = true
			continue
		}
		if spec.ratePtr == nil {
			if tok > 0 {
				dims = append(dims, meter.Dim{
					Dim:         spec.name,
					Quantity:    float64(tok),
					PriceStatus: "unknown",
				})
				incomplete = true
			}
			continue
		}
		rate := *spec.ratePtr
		term.SetInt64(tok)
		rateBig.SetInt64(rate)
		term.Mul(term, rateBig)
		totalPicodollars.Add(totalPicodollars, term)
		dims = append(dims, meter.Dim{
			Dim:         spec.name,
			Quantity:    float64(tok),
			UnitPrice:   float64(rate) / 1e12,
			Currency:    currency,
			Cost:        float64(tok) * float64(rate) / 1e12,
			PriceStatus: "known",
		})
	}

	var extraKeys []string
	for k := range u {
		switch k {
		case "input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "pixels", Write5m, Write1h, InvalidCacheWrite, InvalidCacheRead:
			continue
		default:
			extraKeys = append(extraKeys, k)
		}
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		incomplete = true
		if q := u[k]; !math.IsNaN(q) && !math.IsInf(q, 0) && q >= 0 {
			dims = append(dims, meter.Dim{
				Dim:         k,
				Quantity:    q,
				PriceStatus: "unknown",
			})
		}
	}

	if incomplete {
		return nil, dims, true, contextTierApplied
	}

	halfUp := new(big.Int).Add(totalPicodollars, big.NewInt(500_000))
	halfUp.Quo(halfUp, big.NewInt(1_000_000))
	settled := int64(math.MaxInt64)
	if halfUp.IsInt64() {
		settled = halfUp.Int64()
	}
	return &settled, dims, false, contextTierApplied
}
