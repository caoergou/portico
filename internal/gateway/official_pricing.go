package gateway

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/caoergou/portico/internal/pricing"
)

// An account can charge the official prices of the makers: the price in USD times
// its cost factor, in one currency at a fixed rate. pricing.Resolve applies the
// terms. This file checks them and shows their effect before they are saved.

// checkOfficialPricing refuses terms that leave a number out. What a write omits
// keeps its saved value, but the multiplier has to come with the terms: the saved
// one can be a default that nobody stated for them.
func (c *Connection) checkOfficialPricing(omitted omittedBilling, setsAccountPrice bool) error {
	terms := c.OfficialPricing
	if terms == nil {
		return nil
	}
	terms.Currency = strings.ToUpper(strings.TrimSpace(terms.Currency))
	switch {
	case !pricing.ValidCurrency(terms.Currency):
		return badRequestHint("Set official_pricing.currency to a three-letter code such as USD or CNY.")
	case !terms.Valid() && terms.Currency == "USD":
		return badRequestHint("Set official_pricing.rate_micros to 1000000 for USD.")
	case !terms.Valid():
		return badRequestHint("Set official_pricing.rate_micros to the units of the currency for one USD times 1000000, from 1 to 1000000000000.")
	case c.CostFactorBPS == nil || *c.CostFactorBPS <= 0 || !omitted.official && omitted.factor:
		return badRequestHint("Send cost_factor_bps from 1 to 1000000 with official_pricing (10000 = 1.00x).")
	case c.rateCardID != nil && (setsAccountPrice || !omitted.official):
		return badRequestHint("The price of the account applies to all of its models. Clear rate_card, or send official_pricing as null.")
	}
	return nil
}

// What the terms do to one model of the account.
const (
	pricingOfficial  = "official"  // the official price applies
	pricingOwn       = "own"       // a price typed for the model stays
	pricingOther     = "other"     // another source has the price: the provider's list or the catalog
	pricingConfirm   = "confirm"   // no price until an administrator chooses one of the offers
	pricingUnmatched = "unmatched" // no price, and no maker publishes one
)

type officialPricingModel struct {
	Model         string           `json:"model"`
	UpstreamModel string           `json:"upstream_model"`
	Enabled       bool             `json:"enabled"`
	Result        string           `json:"result"`
	Price         *adminModelPrice `json:"price"`  // with the terms
	Before        *adminModelPrice `json:"before"` // as saved
	Offers        []officialPrice  `json:"offers,omitempty"`
}

type officialPricingPreview struct {
	Models []officialPricingModel `json:"models"`
	// MissingRate is a currency that spending limits cannot count yet.
	MissingRate string `json:"missing_rate,omitempty"`
}

// previewOfficialPricing resolves every model of a saved account as if terms and
// factor were saved. It changes nothing.
func (g *Gateway) previewOfficialPricing(ctx context.Context, id string, revision uint64, terms *pricing.OfficialTerms, factor *int64, clearPrice bool) (*officialPricingPreview, error) {
	saved, ok := g.findConnection(id)
	if !ok {
		return nil, channelNotFound
	}
	if saved.Revision != revision {
		return nil, fmt.Errorf("%w: connection revision changed, reload before previewing", channelConflict)
	}
	if terms == nil {
		return nil, badRequestHint("Send official_pricing with a currency and a rate.")
	}
	next := saved.clone()
	next.OfficialPricing, next.CostFactorBPS = cloneTerms(terms), cloneInt64Ptr(factor)
	if clearPrice {
		next.rateCardID, next.RateCard = nil, nil
	}
	if factor != nil && *factor > pricing.MaxCostFactorBPS {
		*next.CostFactorBPS = 0 // out of range is refused like a missing one
	}
	if err := next.checkOfficialPricing(omittedBilling{}, false); err != nil {
		return nil, err
	}
	out := &officialPricingPreview{Models: []officialPricingModel{}}
	needsRate := g.needsRate(ctx)
	at := map[[2]string]int{}
	for i, d := range next.Deployments {
		if d.archivedAt != nil {
			continue
		}
		row, err := next.channel(d)
		if err != nil {
			return nil, err
		}
		before, err := saved.channel(saved.Deployments[i])
		if err != nil {
			return nil, err
		}
		catalogID := g.describeChannelDestination(row).CatalogID
		rates := g.resolvePrice(row.priceQuery(catalogID))
		currency, err := needsRate(rates)
		if err != nil {
			return nil, err
		}
		if d.Enabled {
			out.MissingRate = cmp.Or(out.MissingRate, currency)
		}
		m := officialPricingModel{Model: d.PublicModel, UpstreamModel: d.UpstreamModel, Enabled: d.Enabled,
			Price: adminPrice(g.Catalog, rates, row.billingPolicy), Before: g.resolveAdminModelPrice(before, catalogID)}
		switch {
		case m.Price == nil:
			m.Result = pricingUnmatched
			if m.Offers = g.officialOffers(row, catalogID); len(m.Offers) > 0 {
				m.Result = pricingConfirm
			}
		case row.ownPrice:
			m.Result = pricingOwn
		case rates.Charged != nil:
			m.Result = pricingOfficial
		default:
			m.Result = pricingOther
		}
		// The formats of a model share a row. One without a price speaks for all.
		key := [2]string{m.Model, m.UpstreamModel}
		j, known := at[key]
		if !known {
			at[key] = len(out.Models)
			out.Models = append(out.Models, m)
			continue
		}
		enabled := out.Models[j].Enabled || m.Enabled
		if m.Price == nil && out.Models[j].Price != nil {
			out.Models[j] = m
		}
		out.Models[j].Enabled = enabled
	}
	return out, nil
}

// handlePreviewOfficialPricing serves POST /admin/api/connections/{id}/official-pricing/preview.
func (g *Gateway) handlePreviewOfficialPricing(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Revision        uint64                 `json:"revision"`
		OfficialPricing *pricing.OfficialTerms `json:"official_pricing"`
		CostFactorBPS   *int64                 `json:"cost_factor_bps"`
		ClearRateCard   bool                   `json:"clear_rate_card"`
	}
	ensureRequestID(w)
	if !readSupplierJSON(w, r, 4<<10, &body) {
		return
	}
	preview, err := g.previewOfficialPricing(r.Context(), r.PathValue("id"), body.Revision, body.OfficialPricing, body.CostFactorBPS, body.ClearRateCard)
	writeChannelSaveResult(w, false, preview, err)
}
