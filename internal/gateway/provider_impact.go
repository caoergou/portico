package gateway

import (
	"cmp"
	"context"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

type changeCaller struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	Service  bool   `json:"service"`
	Requests int    `json:"requests"`
}

type changeEstimate struct {
	Currency   string `json:"currency"`
	Before     int64  `json:"before"`
	After      int64  `json:"after"`
	Difference int64  `json:"difference"`
}

type changeImpact struct {
	providerChange
	ID                       string                      `json:"id"`
	Account                  string                      `json:"account"`
	Checked                  *time.Time                  `json:"checked"`
	Models                   []string                    `json:"models"`
	Fixed                    []string                    `json:"fixed"`
	Groups                   []string                    `json:"groups"`
	Callers                  []changeCaller              `json:"callers"`
	Effective                map[string]*adminModelPrice `json:"effective"`
	Estimate                 *changeEstimate             `json:"estimate"`
	Applies                  bool                        `json:"applies"`          // every route already uses the new price
	Behind                   []string                    `json:"behind,omitempty"` // models with a route that does not
	Deferred                 bool                        `json:"deferred"`
	CacheUnknown             bool                        `json:"cache_unknown,omitempty"`
	Excluded                 int                         `json:"excluded,omitempty"`
	Reason                   string                      `json:"estimate_reason,omitempty"`
	Context                  int                         `json:"context,omitempty"`
	Inputs                   []string                    `json:"inputs,omitempty"`
	hourRatio, explicitRatio bool
	upstream                 []string
	connection               string
	users                    map[callerKey]int
	rates                    [2]pricing.ResolvedRates
}

type callerKey struct{ user, kind string }

func quoteRatesForReview(q *catalog.CardCurrencyPrice) pricing.ResolvedRates {
	if q == nil || !pricing.ValidCurrency(q.Currency) {
		return pricing.ResolvedRates{Source: pricing.SourceUnknown}
	}
	return pricing.Resolve(pricing.Request{Model: "quote", Listed: func(string) *pricing.ListedPrice { return &pricing.ListedPrice{CardCurrencyPrice: *q} }})
}

// Replay the same recorded token quantities at the two published rates. Never
// infer tokens from money or mix currencies. Exclude unsettled requests as a unit.
func (p *changeImpact) priceAttempt(dims []meter.Dim) {
	if p.Estimate == nil {
		return
	}
	u := pricing.Usage{}
	for _, d := range dims {
		if _, dup := u[d.Dim]; dup || d.Currency != p.Estimate.Currency || d.PriceStatus == "unknown" || d.Dim == "pixels" {
			p.Estimate = nil
			p.Reason = "usage"
			if d.Currency != "" && d.Currency != p.Before.Currency {
				p.Reason = "currency"
			}
			return
		}
		if d.Quantity > 0 {
			for _, q := range []*catalog.CardCurrencyPrice{p.Before, p.After} {
				if d.Dim == "cache_write_tokens" && (q.CacheWrite1hMicrosPer1M != nil || p.hourRatio) || d.Dim == "cache_read_tokens" && (q.ExplicitCacheReadMicrosPer1M != nil || p.explicitRatio) {
					p.Estimate = nil
					p.CacheUnknown = true
					return
				}
			}
		}
		u[d.Dim] = d.Quantity
	}
	for i, total := range []*int64{&p.Estimate.Before, &p.Estimate.After} {
		cost, _, pending := pricing.ComputeMicrodollars(p.rates[i], u)
		if pending || cost == nil || *cost >= math.MaxInt64-*total {
			p.Estimate = nil
			p.Reason = "price"
			if _, ok := u["input_tokens"]; !ok {
				p.Reason = "usage"
			} else if _, ok := u["output_tokens"]; !ok {
				p.Reason = "usage"
			} else if len(p.rates[i].Tiers) == 0 && u["cache_write_tokens"] > 0 && p.rates[i].CacheWriteMicrodollarsPer1M == nil {
				p.Reason = "write"
			} else if len(p.rates[i].Tiers) == 0 && u["cache_read_tokens"] > 0 && p.rates[i].CacheReadMicrodollarsPer1M == nil {
				p.Reason = "read"
			}
			return
		}
		*total += *cost
	}
	p.Estimate.Difference = p.Estimate.After - p.Estimate.Before
}

func (p *changeImpact) prepare(rows []Channel, g *Gateway, groups map[string]string, reach *access.GroupReach) {
	p.Effective = map[string]*adminModelPrice{}
	p.users = map[callerKey]int{}
	p.rates = [2]pricing.ResolvedRates{quoteRatesForReview(p.Before), quoteRatesForReview(p.After)}
	if p.Kind == "price" && p.rates[0].Currency != "" && p.rates[0].Currency == p.rates[1].Currency {
		p.Estimate = &changeEstimate{Currency: p.rates[0].Currency}
	} else if p.Kind == "price" {
		p.Reason = "price"
		if p.Before != nil && p.After != nil && p.Before.Currency != p.After.Currency {
			p.Reason = "currency"
		}
	}
	// The catalog can state a cache rate as a multiple of another one. The
	// records then lack a quantity, whichever price the routes use today.
	if c, ok := g.findConnection(p.connection); ok && p.Kind == "price" && g.Catalog != nil {
		list, model, linked := strings.Cut(p.Source, "/")
		if !linked {
			list, model = g.describeDestination(c.BaseURL, p.Model).CatalogID, p.Model
		}
		if card, ok := g.Catalog.LookupCard(list, model); ok {
			p.hourRatio, p.explicitRatio = card.CacheWrite1hBps > 0, card.ExplicitCacheReadBps > 0
		}
	}
	type route struct {
		Channel
		price *adminModelPrice
		used  bool
	}
	var routes []route
	on := map[string]bool{}
	for _, c := range rows {
		if c.ConnectionID != p.connection || c.UpstreamModel != p.Model && !(p.Kind == "price" && c.BaseModel == p.Model) {
			continue
		}
		q := c.priceQuery(g.describeChannelDestination(c).CatalogID)
		rates := g.resolvePrice(q)
		price, from := adminPrice(g.Catalog, rates, c.billingPolicy), rates
		base := price != nil && price.Source == "base_model" && price.BaseModel == p.Model
		if c.UpstreamModel != p.Model && !base {
			continue
		}
		if base {
			// The list or the catalog can state the price of the other model.
			q.model, q.base = p.Model, ""
			from = g.resolvePrice(q)
			if !slices.Contains(p.upstream, c.UpstreamModel) && c.UpstreamModel != p.Model {
				p.upstream = append(p.upstream, c.UpstreamModel)
			}
		}
		if p.Kind == "price" {
			p.hourRatio = p.hourRatio || rates.CacheWrite1hBps > 0
			p.explicitRatio = p.explicitRatio || rates.ExplicitCacheReadBps > 0
		}
		on[c.PublicModel] = on[c.PublicModel] || c.Enabled
		routes = append(routes, route{c, price, p.Kind != "price" || price != nil && (p.follows(c, from) || p.sameAmounts(rates))})
	}
	for _, r := range routes {
		if on[r.PublicModel] && !r.Enabled {
			continue // no request uses this price
		}
		_, known := p.Effective[r.PublicModel]
		if !known {
			p.Models = append(p.Models, r.PublicModel)
		}
		late := !r.used && !slices.Contains(p.Behind, r.PublicModel)
		if late {
			p.Behind = append(p.Behind, r.PublicModel)
		}
		if late || !known {
			p.Effective[r.PublicModel] = r.price // of a route that needs a step, if there is one
		}
	}
	p.Applies = p.Kind == "price" && len(p.Models) > 0 && len(p.Behind) == 0
	slices.Sort(p.Behind)
	for _, slot := range g.slotList() {
		if slices.ContainsFunc(p.Models, func(m string) bool { return slot.PrimaryModel == m || slices.Contains(slot.FallbackModels, m) }) {
			p.Fixed = append(p.Fixed, slot.Name)
		}
	}
	for group, name := range groups {
		if slices.ContainsFunc(p.Models, func(m string) bool { return reach.Allows(group, "model:managed/"+m) }) {
			p.Groups = append(p.Groups, name)
		}
	}
	slices.Sort(p.Groups)
}

// follows reports whether the price of a route comes from the source that changed.
func (p *changeImpact) follows(c Channel, rates pricing.ResolvedRates) bool {
	switch source := cmp.Or(rates.FactoredSource, rates.Source); p.Source {
	case "list":
		return source == pricing.SourceProvider
	case "catalog":
		return source == pricing.SourceCatalog
	default:
		_, linked := source.List()
		return linked && c.OfficialPrice != nil && c.OfficialPrice.List+"/"+c.OfficialPrice.Model == p.Source
	}
}

// sameAmounts reports whether an administrator entered the new price. A price
// that the provider named neither before nor now is not part of the change.
func (p *changeImpact) sameAmounts(rates pricing.ResolvedRates) bool {
	q, old := ordered(p.After), p.Before
	if q == nil || !q.Complete() || rates.Currency != q.Currency {
		return false
	}
	if old == nil {
		old = &catalog.CardCurrencyPrice{}
	}
	same := func(was, want, have *int64) bool {
		if want == nil || have == nil {
			return want == have || want == nil && was == nil
		}
		return *want == *have
	}
	tiers := func(in []catalog.CardPriceTier) []pricing.PriceTier {
		out := make([]pricing.PriceTier, len(in))
		for i, t := range in {
			out[i] = pricing.PriceTier(t)
		}
		return out
	}
	if want := tiers(q.Tiers); len(want)+len(old.Tiers) > 0 && !(len(want) == len(rates.Tiers) && (len(want) == 0 || reflect.DeepEqual(want, rates.Tiers))) {
		return false
	}
	return same(old.InputMicrosPer1M, q.InputMicrosPer1M, rates.InputMicrodollarsPer1M) &&
		same(old.OutputMicrosPer1M, q.OutputMicrosPer1M, rates.OutputMicrodollarsPer1M) &&
		same(old.CacheReadMicrosPer1M, q.CacheReadMicrosPer1M, rates.CacheReadMicrodollarsPer1M) &&
		same(old.CacheWriteMicrosPer1M, q.CacheWriteMicrosPer1M, rates.CacheWriteMicrodollarsPer1M) &&
		same(old.CacheWrite1hMicrosPer1M, q.CacheWrite1hMicrosPer1M, rates.CacheWrite1hMicrodollarsPer1M) &&
		same(old.ExplicitCacheReadMicrosPer1M, q.ExplicitCacheReadMicrosPer1M, rates.ExplicitCacheReadMicrodollarsPer1M)
}

func reviewAttempt(r meter.Row, a meter.Attempt, now time.Time) bool {
	return !r.Time.After(now) && r.Origin != meter.OriginTest && !meter.IsProbe(r.Capability) && r.Status != "denied" && !a.Test && !attemptUnbilled(a)
}

// One ledger pass for all open changes, never on the sidebar count path.
// Only outbound attempts identify the provider that actually received a call.
func (g *Gateway) addChangeUsage(ctx context.Context, items []changeImpact, now time.Time) error {
	type key struct{ account, model string }
	byModel := map[key][]*changeImpact{}
	for i := range items {
		p := &items[i]
		k := key{p.connection, p.Model}
		byModel[k] = append(byModel[k], p)
		for _, model := range p.upstream {
			k := key{p.connection, model}
			byModel[k] = append(byModel[k], p)
		}
	}
	if len(byModel) == 0 {
		return nil
	}
	priced := map[*changeImpact]bool{}
	err := g.Ledger.EachSince(ctx, now.Add(-30*24*time.Hour), func(r meter.Row) {
		attempts := map[*changeImpact][]meter.Attempt{}
		for _, a := range r.Attempts {
			if !reviewAttempt(r, a, now) {
				continue
			}
			for _, p := range byModel[key{auditAccount(a), a.UpstreamModel}] {
				attempts[p] = append(attempts[p], a)
			}
		}
		for p, matched := range attempts {
			p.users[callerKey{r.User, usagePrincipalKind(r.PrincipalKind, r.User)}]++
			if p.Kind != "price" {
				continue
			}
			if r.CostPending || canceledRequest(r.Status, r.Error, r.Attempts) || slices.ContainsFunc(matched, unsettledAttempt) {
				p.Excluded++
				continue
			}
			if r.BilledServiceTier != "" && r.BilledServiceTier != "standard" && r.BilledServiceTier != "default" {
				p.Estimate = nil
				p.Reason = "tier"
				continue
			}
			priced[p] = true
			for _, a := range matched {
				p.priceAttempt(a.Dims)
			}
		}
	})
	if err != nil {
		return err
	}
	accounts := g.callerAccounts(ctx)
	people, err := g.Access.PeopleNames(ctx)
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, person := range people {
		names[person.User] = person.Name
	}
	for i := range items {
		p := &items[i]
		if !priced[p] && p.Estimate != nil {
			p.Reason = "empty"
			if p.Excluded > 0 {
				p.Reason = "usage"
			}
			p.Estimate = nil
		}
		for k, n := range p.users {
			caller := changeCaller{Name: k.user, Requests: n}
			if a := accounts(&k.kind, k.user); a != nil {
				caller.Service = true
				caller.Name = a.Name
			} else if name := names[k.user]; name != "" && name != k.user {
				caller.ID, caller.Name = k.user, name
			}
			p.Callers = append(p.Callers, caller)
		}
		slices.SortFunc(p.Callers, func(a, b changeCaller) int {
			if a.Requests != b.Requests {
				return b.Requests - a.Requests
			}
			return strings.Compare(a.Name, b.Name)
		})
	}
	return nil
}

func unsettledAttempt(a meter.Attempt) bool {
	return a.EndedBy == meter.EndedByClient || len(a.Dims) == 0 || slices.ContainsFunc(a.Dims, func(d meter.Dim) bool { return d.PriceStatus == "unknown" })
}
