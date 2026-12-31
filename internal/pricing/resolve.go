package pricing

import (
	"cmp"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
)

// ListedPrice is a price that a provider's own model list stated.
type ListedPrice struct {
	catalog.CardCurrencyPrice
	ReadAt time.Time
}

// Request asks for the price of one model at one provider account.
type Request struct {
	Own       *RateCard // the administrator's price
	Catalog   *catalog.Catalog
	CatalogID string // the catalog's price list for the endpoint
	Model     string
	BaseModel string // the model whose price an administrator accepted
	// Official is the price of the maker that an administrator chose.
	Official *OfficialLink
	// Prefix is true for a route saved by a version that took the part of a name
	// before "/" as the price list of an account that has none; see PrefixLink.
	Prefix bool
	// Listed returns what the provider's own model list states for a model.
	Listed func(model string) *ListedPrice
	Policy AccountBillingPolicy
}

// OfficialLink names an entry of a price list. The amounts are not copied, so a
// later change of the catalog applies.
type OfficialLink struct {
	List  string `json:"list"`
	Model string `json:"model"`
}

// Same reports whether two links name the same entry, or are both nil.
func (l *OfficialLink) Same(o *OfficialLink) bool {
	return l == o || l != nil && o != nil && *l == *o
}

// Resolve is the one rule for which price applies: the administrator's own, then
// the official price that the administrator chose, then the official price of an
// account that charges those, then the provider's list, then the public catalog,
// then the accepted other model. The first source that knows
// input and output wins. A price is unknown when none does, and when the chosen
// official price is gone: another price would apply without a choice. A price that
// depends on the hour is the peak price; At gives the price of one moment.
func Resolve(r Request) ResolvedRates {
	if r.Policy.Mode == BillingSubscriptionQuota || r.Policy.Mode == BillingFreePool {
		return planRates(r)
	}
	if r.Own.stated() {
		return ResolveModelRates(r.Own, nil, "", "")
	}
	if r.Official != nil {
		return r.adjust(r.official())
	}
	if r.Policy.Official != nil {
		if r.Official = r.Match(); r.Official != nil {
			return r.adjust(r.official())
		}
	}
	rates := r.reference(r.Model)
	if rates.Source == SourceUnknown {
		if r.BaseModel == "" || r.BaseModel == r.Model {
			return rates
		}
		if rates = r.reference(r.BaseModel); rates.Source == SourceUnknown {
			return rates
		}
		rates.Source, rates.BaseModel, rates.ReadAt = SourceBaseModel, r.BaseModel, nil
	}
	return r.adjust(rates)
}

// planRates are the known zero prices of a subscription or a self-hosted pool.
func planRates(r Request) ResolvedRates {
	cur := strings.ToUpper(strings.TrimSpace(r.Policy.PreferredCurrency))
	if !ValidCurrency(cur) {
		cur = "USD"
		if r.Own != nil && ValidCurrency(strings.ToUpper(strings.TrimSpace(r.Own.Currency))) {
			cur = strings.ToUpper(strings.TrimSpace(r.Own.Currency))
		}
	}
	zero := func() *int64 { return new(int64) }
	return ResolvedRates{
		Source: SourceRateCard, Currency: cur,
		InputMicrodollarsPer1M: zero(), OutputMicrodollarsPer1M: zero(),
		CacheReadMicrodollarsPer1M: zero(), CacheWriteMicrodollarsPer1M: zero(),
	}
}

// official returns the price of the linked entry. A discount outside peak hours
// is left out, also for an account that charges the official prices: a reseller
// need not pass it on, and the cost must not be too low.
func (r Request) official() ResolvedRates {
	var card catalog.ModelInfoCard
	if r.Catalog != nil && r.Official.List != "" {
		card, _ = r.Catalog.LookupCard(r.Official.List, r.Official.Model)
	}
	rates := r.fromCard(card)
	if r.Policy.Official != nil {
		rates = r.published(card)
	}
	if rates.Source == SourceUnknown {
		return rates
	}
	rates.Source, rates.BaseModel, rates.OffPeak = SourceOfficial, r.Official.Model, nil
	if !r.Catalog.PriceListFor(r.Official.List, r.Official.Model).Official {
		rates.Source = SourceCatalog // kept from an earlier version, see PrefixLink
	}
	rates.Source += PriceSource(":" + r.Official.List)
	return rates
}

// fromCard returns the price of a catalog entry in the currency of the account.
func (r Request) fromCard(card catalog.ModelInfoCard) ResolvedRates {
	rates := quoteRates(card.Prices[strings.ToUpper(strings.TrimSpace(r.Policy.PreferredCurrency))], card)
	if rates.Source == SourceUnknown {
		rates = quoteRates(card.Prices["USD"], card)
	}
	return rates
}

// PrefixLink returns the link that keeps the price of a route which has it only
// because of the prefix rule, and nil for every other route.
func PrefixLink(r Request) *OfficialLink {
	if r.CatalogID != "" || r.Official != nil {
		return nil
	}
	r.Prefix = false
	without := Resolve(r)
	r.Prefix = true
	with := Resolve(r)
	if with.Source == SourceUnknown || sameRates(with, without) {
		return nil
	}
	list, model, _ := strings.Cut(strings.TrimSpace(cmp.Or(with.BaseModel, r.Model)), "/")
	r.Official = &OfficialLink{List: list, Model: model}
	if !sameRates(Resolve(r), with) {
		return nil
	}
	return r.Official
}

// sameRates compares the amounts of two prices, not where they come from.
func sameRates(a, b ResolvedRates) bool {
	for _, r := range []*ResolvedRates{&a, &b} {
		r.Source, r.FactoredSource, r.BaseModel, r.ReadAt, r.OffPeak, r.Charged, r.stated, r.by = "", "", "", nil, nil, nil, nil, share{}
	}
	return reflect.DeepEqual(a, b)
}

// reference returns the published price of one model.
func (r Request) reference(model string) ResolvedRates {
	var card catalog.ModelInfoCard
	if r.Catalog != nil {
		card, _ = r.Catalog.LookupCard(r.CatalogID, model)
	}
	preferred := strings.ToUpper(strings.TrimSpace(r.Policy.PreferredCurrency))
	fromCatalog := r.fromCard(card)
	if r.CatalogID == "" && !r.Prefix && strings.Contains(model, "/") {
		// The name led to the list of another provider. It is not the price of
		// this account, and only fills the cache prices below.
		fromCatalog = ResolvedRates{Source: SourceUnknown}
	}
	if r.Listed == nil {
		return fromCatalog
	}
	listed := r.Listed(model)
	if listed == nil || preferred != "" && preferred != listed.Currency && preferred == fromCatalog.Currency {
		return fromCatalog
	}
	rates := quoteRates(listed.CardCurrencyPrice, catalog.ModelInfoCard{})
	if rates.Source == SourceUnknown {
		return fromCatalog
	}
	fillCachePrices(&rates, quoteRates(card.Prices[listed.Currency], card))
	rates.Source, rates.ReadAt = SourceProvider, nil
	if !listed.ReadAt.IsZero() {
		at := listed.ReadAt
		rates.ReadAt = &at
	}
	return rates
}

// CatalogReferenceRates looks up the USD price in the public catalog. A missing
// or incomplete price is unknown, never zero.
func CatalogReferenceRates(cat *catalog.Catalog, providerID, modelID string) ResolvedRates {
	if cat == nil {
		return ResolvedRates{Source: SourceUnknown}
	}
	card, _ := cat.LookupCard(providerID, modelID)
	return quoteRates(card.Prices["USD"], card)
}

// quoteRates turns one published quote into rates. card carries the cache rules
// of the catalog entry.
func quoteRates(q catalog.CardCurrencyPrice, card catalog.ModelInfoCard) ResolvedRates {
	raw := make([]PriceTier, 0, len(q.Tiers))
	for _, t := range q.Tiers {
		raw = append(raw, PriceTier(t))
	}
	tiers, valid := cloneAndSortPriceTiers(raw)
	if !q.Complete() || !ValidCurrency(q.Currency) || !valid {
		return ResolvedRates{Source: SourceUnknown}
	}
	offPeak := card.OffPeak
	if q.Flat {
		offPeak = nil
	}
	var readAt *time.Time
	if at := card.PricedAt; !at.IsZero() && q.Currency == "USD" { // another currency comes from Tollarch's own list
		readAt = &at
	}
	return ResolvedRates{
		OffPeak:                            offPeak,
		ReadAt:                             readAt,
		Source:                             SourceCatalog,
		Currency:                           q.Currency,
		InputMicrodollarsPer1M:             copyInt64Ptr(q.InputMicrosPer1M),
		OutputMicrodollarsPer1M:            copyInt64Ptr(q.OutputMicrosPer1M),
		CacheReadMicrodollarsPer1M:         copyInt64Ptr(q.CacheReadMicrosPer1M),
		CacheWriteMicrodollarsPer1M:        copyInt64Ptr(q.CacheWriteMicrosPer1M),
		Tiers:                              tiers,
		ExplicitCacheReadBps:               card.ExplicitCacheReadBps,
		CacheWrite1hBps:                    card.CacheWrite1hBps,
		splitWrites:                        card.ProviderID == "anthropic" && card.CacheWrite1hBps > 0,
		ExplicitCacheReadMicrodollarsPer1M: copyInt64Ptr(q.ExplicitCacheReadMicrosPer1M),
		CacheWrite1hMicrodollarsPer1M:      copyInt64Ptr(q.CacheWrite1hMicrosPer1M),
	}
}

// fillCachePrices takes the cache prices that a provider's list leaves out from
// the catalog. It does so only when both state the same input and output prices:
// otherwise the catalog describes another price.
func fillCachePrices(listed *ResolvedRates, cat ResolvedRates) {
	same := func(a, b *int64) bool { return a != nil && b != nil && *a == *b }
	if cat.Source == SourceUnknown || len(listed.Tiers) != len(cat.Tiers) ||
		!same(listed.InputMicrodollarsPer1M, cat.InputMicrodollarsPer1M) || !same(listed.OutputMicrodollarsPer1M, cat.OutputMicrodollarsPer1M) {
		return
	}
	for i, t := range listed.Tiers {
		if c := cat.Tiers[i]; t.AboveTokens != c.AboveTokens || !same(t.InputMicrodollarsPer1M, c.InputMicrodollarsPer1M) || !same(t.OutputMicrodollarsPer1M, c.OutputMicrodollarsPer1M) {
			return
		}
	}
	fill := func(dst **int64, src *int64) {
		if *dst == nil {
			*dst = copyInt64Ptr(src)
		}
	}
	if listed.CacheReadMicrodollarsPer1M == nil {
		listed.ExplicitCacheReadBps = cat.ExplicitCacheReadBps
		fill(&listed.ExplicitCacheReadMicrodollarsPer1M, cat.ExplicitCacheReadMicrodollarsPer1M)
	}
	if listed.CacheWriteMicrodollarsPer1M == nil {
		listed.CacheWrite1hBps = cat.CacheWrite1hBps
		listed.splitWrites = cat.splitWrites
		fill(&listed.CacheWrite1hMicrodollarsPer1M, cat.CacheWrite1hMicrodollarsPer1M)
	}
	fill(&listed.CacheReadMicrodollarsPer1M, cat.CacheReadMicrodollarsPer1M)
	fill(&listed.CacheWriteMicrodollarsPer1M, cat.CacheWriteMicrodollarsPer1M)
	for i := range listed.Tiers {
		fill(&listed.Tiers[i].CacheReadMicrodollarsPer1M, cat.Tiers[i].CacheReadMicrodollarsPer1M)
		fill(&listed.Tiers[i].CacheWriteMicrodollarsPer1M, cat.Tiers[i].CacheWriteMicrodollarsPer1M)
	}
}

// adjust applies the account's factor. With a factor the price is one an
// administrator set; FactoredSource keeps where it came from. A linked price keeps
// its source: records must name its list. An account that charges official prices has
// arithmetic of its own.
func (r Request) adjust(rates ResolvedRates) ResolvedRates {
	if r.Policy.Official != nil {
		return r.Policy.charge(rates)
	}
	factor := r.Policy.EffectiveFactorBPS()
	if factor == DefaultCostFactorBPS || rates.Source == SourceUnknown {
		return rates
	}
	rates.FactoredSource = rates.Source
	if _, linked := rates.Source.List(); !linked {
		rates.Source = SourceRateCard
	}
	return rates.scaled(factor, factor)
}

// At returns the rates of one moment, with the off-peak discount when it applies.
// A provider that names the moment charges by the end of the response, so a
// request is settled with the time it ended. Its hold uses the peak price: the
// end is not known yet.
func (r ResolvedRates) At(t time.Time) ResolvedRates {
	if r.OffPeak.ActiveAt(t) {
		discount := r.OffPeak
		r.OffPeak = nil // applied
		return r.scaled(discount.InputBps, discount.OutputBps)
	}
	return r
}

// scaled multiplies the input prices, the cache included, and the output prices.
func (r ResolvedRates) scaled(in, out int64) ResolvedRates {
	if r.defaultWrites != nil {
		source := r.defaultWrites.scaled(in, out)
		r.defaultWrites = &source
	}
	r.InputMicrodollarsPer1M = scaleMicroRateBPS(r.InputMicrodollarsPer1M, in)
	r.OutputMicrodollarsPer1M = scaleMicroRateBPS(r.OutputMicrodollarsPer1M, out)
	for _, p := range []**int64{&r.CacheReadMicrodollarsPer1M, &r.CacheWriteMicrodollarsPer1M,
		&r.ExplicitCacheReadMicrodollarsPer1M, &r.CacheWrite1hMicrodollarsPer1M} {
		*p = scaleMicroRateBPS(*p, in)
	}
	r.Tiers = slices.Clone(r.Tiers)
	for i, t := range r.Tiers {
		r.Tiers[i] = PriceTier{
			AboveTokens:                 t.AboveTokens,
			InputMicrodollarsPer1M:      scaleMicroRateBPS(t.InputMicrodollarsPer1M, in),
			OutputMicrodollarsPer1M:     scaleMicroRateBPS(t.OutputMicrodollarsPer1M, out),
			CacheReadMicrodollarsPer1M:  scaleMicroRateBPS(t.CacheReadMicrodollarsPer1M, in),
			CacheWriteMicrodollarsPer1M: scaleMicroRateBPS(t.CacheWriteMicrodollarsPer1M, in),
		}
	}
	return r
}

// ResolveModelRates resolves an administrator's price, or the USD price of the
// public catalog without one. An own price keeps its currency and is never
// filled from the catalog, its tiers included. A partial or negative one stays
// unknown rather than mixing currencies or assuming zero (INV-03, B5).
func ResolveModelRates(own *RateCard, cat *catalog.Catalog, providerID, modelID string) ResolvedRates {
	if !own.stated() {
		return CatalogReferenceRates(cat, providerID, modelID)
	}
	cur := strings.ToUpper(strings.TrimSpace(own.Currency))
	if cur == "" {
		cur = "USD"
	}
	tiers, validTiers := cloneAndSortPriceTiers(own.Tiers)
	if !ValidCurrency(cur) || !validTiers ||
		own.InputMicrodollarsPer1M == nil || own.OutputMicrodollarsPer1M == nil ||
		!validMicrodollarPtr(own.InputMicrodollarsPer1M) || !validMicrodollarPtr(own.OutputMicrodollarsPer1M) ||
		!validMicrodollarPtr(own.CacheReadMicrodollarsPer1M) || !validMicrodollarPtr(own.CacheWriteMicrodollarsPer1M) ||
		!validMicrodollarPtr(own.ExplicitCacheReadMicrodollarsPer1M) || !validMicrodollarPtr(own.CacheWrite1hMicrodollarsPer1M) ||
		own.ExplicitCacheReadBps < 0 || own.CacheWrite1hBps < 0 {
		return ResolvedRates{Source: SourceUnknown}
	}
	// The context threshold only annotates a complete, explicit quote. It
	// never selects a rate or changes the reservation or settlement.
	var threshold int64
	if p := own.ContextThresholdTokens; p != nil && *p > 0 && *p <= maxExactTokenQuantity {
		threshold = *p
	}
	return ResolvedRates{
		ContextThresholdTokens:             threshold,
		Source:                             SourceRateCard,
		Currency:                           cur,
		InputMicrodollarsPer1M:             copyInt64Ptr(own.InputMicrodollarsPer1M),
		OutputMicrodollarsPer1M:            copyInt64Ptr(own.OutputMicrodollarsPer1M),
		CacheReadMicrodollarsPer1M:         copyInt64Ptr(own.CacheReadMicrodollarsPer1M),
		CacheWriteMicrodollarsPer1M:        copyInt64Ptr(own.CacheWriteMicrodollarsPer1M),
		Tiers:                              tiers,
		ExplicitCacheReadBps:               own.ExplicitCacheReadBps,
		CacheWrite1hBps:                    own.CacheWrite1hBps,
		ExplicitCacheReadMicrodollarsPer1M: copyInt64Ptr(own.ExplicitCacheReadMicrodollarsPer1M),
		CacheWrite1hMicrodollarsPer1M:      copyInt64Ptr(own.CacheWrite1hMicrodollarsPer1M),
		splitWrites:                        own.CacheWrite1hBps > 0 || own.CacheWrite1hMicrodollarsPer1M != nil,
	}
}

// HasOwnTokenPrice reports whether the rate card declares or attempts to declare
// token pricing. A search-only override (SearchPerCallMicrodollars without any
// token rate or tier) returns false so token resolution continues to inherit
// account, official, listed, or catalog prices while a currency-only card still
// fails closed as unknown (INV-03).
func (c *RateCard) HasOwnTokenPrice() bool {
	if c == nil {
		return false
	}
	if c.InputMicrodollarsPer1M != nil ||
		c.OutputMicrodollarsPer1M != nil ||
		c.CacheReadMicrodollarsPer1M != nil ||
		c.CacheWriteMicrodollarsPer1M != nil ||
		c.ExplicitCacheReadBps != 0 || c.CacheWrite1hBps != 0 ||
		c.ExplicitCacheReadMicrodollarsPer1M != nil || c.CacheWrite1hMicrodollarsPer1M != nil ||
		len(c.Tiers) > 0 {
		return true
	}
	if c.SearchPerCallMicrodollars != nil {
		return false
	}
	return strings.TrimSpace(c.Currency) != ""
}

// stated reports whether an administrator entered any token price. A partial
// one is not replaced by another source.
func (c *RateCard) stated() bool {
	return c.HasOwnTokenPrice()
}
