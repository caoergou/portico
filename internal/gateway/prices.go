package gateway

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

// Every price in the gateway comes from pricing.Resolve through this file: the
// hold and the settlement of a request, the model page, the member page and the
// filter that hides models a member cannot call.

// listedModel is what the provider's own model list says about one model.
type listedModel struct {
	price     *pricing.ListedPrice
	maxInput  int
	maxOutput int
}

func (s *connectionSyncState) index() {
	s.listed = make(map[string]listedModel, len(s.Upstream))
	for _, entry := range s.Upstream {
		m := listedModel{maxInput: entry.Context, maxOutput: entry.MaxOutput}
		if entry.ListPrice != nil && entry.ListPriceAt != nil {
			m.price = &pricing.ListedPrice{CardCurrencyPrice: *entry.ListPrice, ReadAt: *entry.ListPriceAt}
		}
		s.listed[entry.ID] = m
	}
}

// listedModels returns the list of the account's present address. A list read
// from another address, such as another region, says nothing about this one.
func (c Connection) listedModels() map[string]listedModel {
	if c.SyncState == nil || c.SyncState.ListAddress == "" ||
		c.SyncState.ListAddress != provider.CatalogURLForConnection(derefStr(c.ProviderID), c.BaseURL) {
		return nil
	}
	return c.SyncState.listed
}

// priceQuery holds what decides the price of a route. A candidate carries a copy
// from the moment it was selected.
type priceQuery struct {
	own         *pricing.RateCard
	model, base string
	listed      map[string]listedModel
	policy      pricing.AccountBillingPolicy
	catalogID   string
	official    *pricing.OfficialLink
	open        bool // see Deployment.priceOpen
}

func effectiveTokenRateCard(own, account *pricing.RateCard, official *pricing.OfficialLink) *pricing.RateCard {
	if own != nil && !own.HasOwnTokenPrice() && official == nil && account.HasOwnTokenPrice() {
		return account
	}
	return own
}

func (c Channel) priceQuery(catalogID string) priceQuery {
	return priceQuery{own: effectiveTokenRateCard(c.RateCard, c.accountPrice, c.OfficialPrice), model: c.UpstreamModel, base: c.BaseModel, listed: c.listed, policy: c.billingPolicy, catalogID: catalogID,
		official: c.OfficialPrice, open: c.priceOpen}
}

func (c candidate) priceQuery(catalogID string) priceQuery {
	return priceQuery{own: effectiveTokenRateCard(c.rateCard, c.accountRateCard, c.officialPrice), model: c.upstream, base: c.baseModel, listed: c.listed, policy: c.billingPolicy, catalogID: catalogID,
		official: c.officialPrice, open: c.priceOpen}
}

func (g *Gateway) resolvePrice(q priceQuery) pricing.ResolvedRates {
	return pricing.Resolve(g.priceRequest(q))
}

func (g *Gateway) priceRequest(q priceQuery) pricing.Request {
	return pricing.Request{
		Own: q.own, Catalog: g.Catalog, CatalogID: q.catalogID, Model: q.model, BaseModel: strings.TrimSpace(q.base),
		Listed: func(model string) *pricing.ListedPrice { return q.listed[model].price },
		Policy: q.policy, Official: q.official, Prefix: q.open,
	}
}

func perMillion(rate *int64) *float64 {
	if rate == nil {
		return nil
	}
	v := float64(*rate) / 1e6
	return &v
}

// adminPrice shows a price with its source, and the account's cost factor beside
// it. Unknown is nil, never zero.
func adminPrice(cat *catalog.Catalog, rates pricing.ResolvedRates, policy pricing.AccountBillingPolicy) *adminModelPrice {
	if rates.Source == pricing.SourceUnknown {
		return nil
	}
	p := &adminModelPrice{
		Currency: rates.Currency, Input: perMillion(rates.InputMicrodollarsPer1M), Output: perMillion(rates.OutputMicrodollarsPer1M),
		CacheRead: perMillion(rates.CacheReadMicrodollarsPer1M), CacheWrite: perMillion(rates.CacheWriteMicrodollarsPer1M),
		ReadAt: rates.ReadAt, BaseModel: rates.BaseModel, offPeak: rates.OffPeak,
	}
	if rates.Charged != nil {
		list := rates.Stated()
		p.OfficialPricing = &officialCharge{*rates.Charged, listAmounts{Input: perMillion(list.InputMicrodollarsPer1M), Output: perMillion(list.OutputMicrodollarsPer1M),
			CacheRead: perMillion(list.CacheReadMicrodollarsPer1M), CacheWrite: perMillion(list.CacheWriteMicrodollarsPer1M)}}
	}
	source := cmp.Or(rates.FactoredSource, rates.Source)
	p.Source = string(source)
	if rates.FactoredSource != "" {
		p.CostFactorBPS = new(policy.EffectiveFactorBPS())
	}
	if list, linked := source.List(); linked {
		named := cat.PriceListFor(list, rates.BaseModel)
		p.Source, p.List = strings.TrimSuffix(string(source), ":"+list), &named
	}
	if policy.Mode == pricing.BillingSubscriptionQuota || policy.Mode == pricing.BillingFreePool {
		p.Source = "plan"
	}
	return p
}

// resolveAdminModelPrice 解析单条路由的有效价格，未定价时返回 nil 以保持未知语义。
func (g *Gateway) resolveAdminModelPrice(ch Channel, catalogID string) *adminModelPrice {
	return adminPrice(g.Catalog, g.resolvePrice(ch.priceQuery(catalogID)), ch.billingPolicy)
}

// priceOffer is the price of the model without its date, for a dated version
// that has no price. An administrator decides: the two often cost the same, but
// not always.
type priceOffer struct {
	Model string           `json:"model"`
	Price *adminModelPrice `json:"price"`
}

func (g *Gateway) offerPrice(ch Channel, catalogID string) *priceOffer {
	undated, ok := catalog.UndatedModel(ch.UpstreamModel)
	if !ok || undated == strings.TrimSpace(ch.BaseModel) || ch.RateCard.HasOwnTokenPrice() {
		return nil
	}
	price := g.modelPrice(ch, undated, catalogID)
	if price == nil {
		return nil
	}
	return &priceOffer{Model: undated, Price: price}
}

// modelPrice is the price that ch gets by using the price of model.
func (g *Gateway) modelPrice(ch Channel, model, catalogID string) *adminModelPrice {
	ch.UpstreamModel, ch.BaseModel, ch.OfficialPrice, ch.priceOpen = model, "", nil, false
	return g.resolveAdminModelPrice(ch, catalogID)
}

// What a missing price means for the requests of a model.
const (
	unpricedRefused = "refused" // members with a spending limit cannot call the model
	unpricedSkipped = "skipped" // their requests pass over the providers without a price
	unpricedUnknown = "unknown_cost"
)

// needsRate names the currency of a price that a limit in force cannot count,
// because it has no exchange rate. A limit in the same currency needs none. The
// settings and the limits are read once, and only when a price needs them.
func (g *Gateway) needsRate(ctx context.Context) func(pricing.ResolvedRates) (string, error) {
	settings := sync.OnceValues(func() (quotaSettings, error) { return g.currentQuotaSettings(ctx) })
	limits := sync.OnceValues(func() ([]string, error) { return g.limitCurrencies(ctx) })
	return func(price pricing.ResolvedRates) (string, error) {
		if price.Currency == "USD" {
			return "", nil
		}
		s, err := settings()
		if err != nil || !quota.RateMissing(price, "USD", s.ExchangeRates) {
			return "", err
		}
		currencies, err := limits()
		if err != nil || !slices.ContainsFunc(currencies, func(limit string) bool { return quota.RateMissing(price, limit, s.ExchangeRates) }) {
			return "", err
		}
		return price.Currency, nil
	}
}

// addPrices completes the supplier views and the model summaries with what the
// console says about prices. It returns an error when it cannot tell which
// prices need an exchange rate; the lists are complete all the same.
func (g *Gateway) addPrices(ctx context.Context, views []supplierView, rows []Channel, stats map[string]adminRouteStats, statuses map[string]channelStatusEntry, summaries map[string]adminModelSummary) (ratesErr error) {
	byID := make(map[string]Channel, len(rows))
	routes := map[string]int{} // per account
	for _, c := range rows {
		byID[c.ID] = c
		routes[c.ConnectionID]++
	}
	prices, ratesErr := g.judgePrices(ctx, rows, func(c Channel) string { return statuses[c.ID].CatalogID })
	exempt := prices.exempt
	for i := range views {
		v := &views[i]
		for _, f := range v.Formats {
			c := byID[f.RouteID]
			catalogID := statuses[c.ID].CatalogID
			if !exempt[c.PublicModel] {
				v.MissingRate = cmp.Or(v.MissingRate, prices.routeRate[c.ID])
			}
			if (c.ownPrice || c.OfficialPrice != nil) && v.PriceWithoutOwn == nil {
				inherited := c
				inherited.RateCard, inherited.OfficialPrice = c.accountPrice, nil
				if c.ownPrice && routes[c.ConnectionID] == len(v.Formats) {
					inherited.RateCard = nil // saveSupplier removes it as well
				}
				v.OwnPrice, v.PriceWithoutOwn = v.OwnPrice || c.ownPrice, g.resolveAdminModelPrice(inherited, catalogID)
			}
			if v.OfficialPrice == nil && c.OfficialPrice != nil {
				v.OfficialPrice = g.officialPrice(c, catalogID, *c.OfficialPrice)
			}
			if v.OfficialOffers == nil {
				v.OfficialOffers = g.officialOffers(c, catalogID)
			}
			if stats[c.ID].Price != nil || !f.Enabled && v.Status != supplierDisabled {
				continue
			}
			v.Unpriced = true
			if v.PriceOffer == nil {
				v.PriceOffer = g.offerPrice(c, catalogID)
			}
			if c.billingPolicy.Official != nil && v.OfficialOffers == nil && v.PublishedIn == nil {
				v.PublishedIn = g.Catalog.OtherPublishedCurrencies(c.effectiveCatalogModel(), c.billingPolicy.Official.Currency)
			}
		}
	}
	for i := range views {
		v := &views[i]
		if !v.Unpriced && (!v.OwnPrice && v.OfficialPrice == nil || v.PriceWithoutOwn != nil) {
			continue
		}
		switch {
		case exempt[v.Model]:
			v.UnpricedEffect = unpricedUnknown
		case slices.ContainsFunc(views, func(o supplierView) bool {
			return o.Model == v.Model && o.place != v.place && o.Status != supplierDisabled && !o.Unpriced
		}):
			v.UnpricedEffect = unpricedSkipped
		default:
			v.UnpricedEffect = unpricedRefused
		}
	}
	for name, summary := range summaries {
		summary.UnpricedEffect, summary.MissingRates = prices.effect[name], prices.missingRates[name]
		summary.MissingRate = ""
		if len(summary.MissingRates) > 0 {
			summary.MissingRate = summary.MissingRates[0]
		}
		summaries[name] = summary
	}
	return ratesErr
}

// modelPrices is what a missing price or exchange rate means for the models that
// are on. A model without such a problem has no entry.
type modelPrices struct {
	exempt       map[string]bool     // models that no spending limit covers
	routeRate    map[string]string   // by route: the currency of its price, which has no exchange rate
	effect       map[string]string   // by model: unpricedRefused, unpricedSkipped or unpricedUnknown
	missingRates map[string][]string // by model: distinct currencies in routing order
}

// judgePrices is the one place that decides which models need a price or a rate:
// for the lists of models and for the work that waits. It reads no request records.
func (g *Gateway) judgePrices(ctx context.Context, rows []Channel, catalogID func(Channel) string) (out modelPrices, ratesErr error) {
	out = modelPrices{routeRate: map[string]string{}, effect: map[string]string{}, missingRates: map[string][]string{}}
	type enabledRoutes struct{ priced, unpriced, usable, usablePriced int }
	models := map[string]enabledRoutes{}
	limited := map[string]bool{} // models for which the limits decide something
	needsRate := g.needsRate(ctx)
	for _, c := range rows {
		price := g.resolvePrice(c.priceQuery(catalogID(c)))
		known := price.Source != pricing.SourceUnknown
		if !known || c.ownPrice || c.OfficialPrice != nil {
			limited[c.PublicModel] = true
		}
		if !c.Enabled {
			continue
		}
		n := models[c.PublicModel]
		if known {
			n.priced++
			currency, err := needsRate(price)
			ratesErr = cmp.Or(ratesErr, err)
			if currency != "" {
				limited[c.PublicModel] = true
				out.routeRate[c.ID] = currency
				rates := out.missingRates[c.PublicModel]
				if !slices.Contains(rates, currency) {
					out.missingRates[c.PublicModel] = append(rates, currency)
				}
			}
		} else {
			n.unpriced++
		}
		if c.routable() {
			n.usable++
			if known {
				n.usablePriced++
			}
		}
		models[c.PublicModel] = n
	}
	exempt, unread := g.exemptModels(ctx, limited)
	out.exempt = exempt
	for name := range out.missingRates {
		ratesErr = cmp.Or(ratesErr, unread[name])
		if exempt[name] {
			delete(out.missingRates, name)
		}
	}
	for name, n := range models {
		switch {
		case n.unpriced == 0:
		case out.exempt[name]:
			out.effect[name] = unpricedUnknown
		case n.usablePriced > 0 || n.usable == 0 && n.priced > 0:
			out.effect[name] = unpricedSkipped
		default:
			out.effect[name] = unpricedRefused
		}
	}
	return out, ratesErr
}

// exemptModels returns the models in names that no spending limit covers, and
// why the exemption of others could not be read. Those count as not exempt here;
// a request to one is refused until it can be read.
func (g *Gateway) exemptModels(ctx context.Context, names map[string]bool) (exempt map[string]bool, unread map[string]error) {
	exempt, unread = map[string]bool{}, map[string]error{}
	store := g.quotaRepo()
	if store == nil || len(names) == 0 {
		return exempt, unread
	}
	if err := store.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		for name := range names {
			if is, _, err := readModelQuotaExemption(ctx, tx, "managed/"+name); err != nil {
				unread[name] = err
			} else if is {
				exempt[name] = true
			}
		}
		return nil
	}); err != nil {
		for name := range names {
			unread[name] = err
		}
	}
	return exempt, unread
}

// auditListPrice renders a price of a provider's list for the change history.
func auditListPrice(p *catalog.CardCurrencyPrice) (rates, cache string) {
	if p == nil {
		return "", ""
	}
	rates = formatRatePair(p.Currency, p.InputMicrosPer1M, p.OutputMicrosPer1M)
	cache = formatRatePair(p.Currency, p.CacheReadMicrosPer1M, p.CacheWriteMicrosPer1M)
	for _, t := range p.Tiers {
		above := " (> " + strconv.FormatInt(t.AboveTokens, 10) + ")"
		rates += ", " + formatRatePair(p.Currency, t.InputMicrodollarsPer1M, t.OutputMicrodollarsPer1M) + above
		if tier := formatRatePair(p.Currency, t.CacheReadMicrodollarsPer1M, t.CacheWriteMicrodollarsPer1M); tier != "" {
			cache += ", " + tier + above
		}
	}
	return rates, strings.TrimPrefix(cache, ", ")
}

// Special cache prices can change independently of ordinary reads and
// writes. Only record their amounts and currency, as for auditListPrice.
func auditExplicitCachePrice(p *catalog.CardCurrencyPrice) string {
	if p == nil {
		return ""
	}
	return formatRatePair(p.Currency, p.ExplicitCacheReadMicrosPer1M, p.CacheWrite1hMicrosPer1M)
}

// auditListPrices records the changed list prices of the models in use.
func auditListPrices(out *access.AuditChanges, conn Connection, next *connectionSyncState) {
	before := map[string]*catalog.CardCurrencyPrice{}
	if conn.SyncState != nil {
		for _, entry := range conn.SyncState.Upstream {
			before[entry.ID] = entry.ListPrice
		}
	}
	used := map[string]bool{}
	for _, d := range conn.Deployments {
		if d.archivedAt == nil {
			used[d.UpstreamModel] = true
			used[strings.TrimSpace(d.BaseModel)] = true
		}
	}
	for _, entry := range next.Upstream {
		if !used[entry.ID] {
			continue
		}
		oldRates, oldCache := auditListPrice(before[entry.ID])
		newRates, newCache := auditListPrice(entry.ListPrice)
		out.Add(entry.ID, "list_price", oldRates, newRates)
		out.Add(entry.ID, "list_cache_price", oldCache, newCache)
	}
	if conn.OfficialPricing == nil || conn.SyncState == nil {
		return
	}
	// The account charges these prices without a choice for each model, so the
	// history also names what the makers changed.
	for _, id := range slices.Sorted(maps.Keys(next.Official)) {
		model, source, _ := strings.Cut(id, "\x00")
		old, known := conn.SyncState.Official[id]
		if !known || source == "catalog" {
			continue
		}
		oldRates, oldCache := auditListPrice(old)
		current := next.Official[id]
		newRates, newCache := auditListPrice(current)
		out.Add(model, "official_list_price", oldRates, newRates)
		out.Add(model, "official_list_cache_price", oldCache, newCache)
		out.Add(model, "official_list_explicit_cache_price", auditExplicitCachePrice(old), auditExplicitCachePrice(current))
	}
}

// routeMaxOutput is the longest answer the gateway knows for a route, or zero. A
// request converted to Messages without an output limit is sent with this number,
// and the hold of a spending limit counts with the same one, so it is never too
// small. A name that only looks like a model of the catalog does not count.
func (g *Gateway) routeMaxOutput(c candidate, destination channelDestination) int {
	return g.routeLimit(c, destination, func(m catalog.Model) int { return m.MaxOutput }, func(m listedModel) int { return m.maxOutput })
}

// routeMaxInput is the most input the model of a route reads, or zero. The hold
// for a video clip counts with it.
func (g *Gateway) routeMaxInput(c candidate, destination channelDestination) int {
	return g.routeLimit(c, destination, func(m catalog.Model) int { return m.Context }, func(m listedModel) int { return m.maxInput })
}

func (g *Gateway) routeLimit(c candidate, destination channelDestination, of func(catalog.Model) int, listed func(listedModel) int) int {
	if cm := destination.CatalogModel; cm != nil && of(*cm) > 0 {
		return of(*cm)
	}
	known := func(provider, model string) int {
		if g == nil || g.Catalog == nil || provider == "" || model == "" {
			return 0
		}
		m, _ := g.Catalog.Lookup(provider, model)
		return of(m)
	}
	n := cmp.Or(known(c.providerID, c.upstream), known(c.m.Provider(), c.upstream), g.priceModelLimit(c, destination.CatalogID, of, listed))
	if n == 0 && c.m.Upstream.Protocol == string(messagesAPI) {
		n = cmp.Or(known("anthropic", c.upstream), known("anthropic", strings.TrimSpace(c.baseModel)))
	}
	return n
}

// priceModelLimit is the limit of a route that the catalog does not list: from
// the provider's own list, else from the model whose price it uses.
func (g *Gateway) priceModelLimit(c candidate, catalogID string, of func(catalog.Model) int, listed func(listedModel) int) int {
	if n := listed(c.listed[c.upstream]); n > 0 || g == nil || g.Catalog == nil {
		return n
	}
	link := c.officialPrice
	if link == nil && c.billingPolicy.Official != nil {
		link = g.priceRequest(c.priceQuery(catalogID)).Match()
	}
	if link != nil {
		if m, ok := g.Catalog.Lookup(link.List, link.Model); ok && of(m) > 0 {
			return of(m)
		}
	}
	base := strings.TrimSpace(c.baseModel)
	if m, ok := g.Catalog.Lookup(catalogID, base); ok && of(m) > 0 {
		return of(m)
	}
	return listed(c.listed[base])
}
