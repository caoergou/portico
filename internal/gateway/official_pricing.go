package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/caoergou/portico/internal/pricing"
)

// An account can charge the official prices of the makers times its cost factor, in
// one currency, and at a fixed rate where a maker publishes in USD only. pricing.Resolve
// applies the terms. This file checks them and shows their effect before they are saved.

// checkOfficialPricing refuses terms that leave a number out. What a write omits
// keeps its saved value, but the multiplier has to come with the terms: the saved
// one can be a default that nobody stated for them.
func (c *Connection) checkOfficialPricing(omitted omittedBilling) error {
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
	}
	return nil
}

// What the terms do to one model of the account.
const (
	pricingOfficial  = "official"  // the official price applies
	pricingOwn       = "own"       // a price typed for the model stays
	pricingOther     = "other"     // another source has the price: the provider's list or the catalog
	pricingConfirm   = "confirm"   // no price until an administrator chooses one of the offers
	pricingUnmatched = "unmatched" // no price, and none of a maker that the account can use
)

// officialPricingModel is one route of the account. The formats of a model can have
// prices of their own, so none speaks for another.
type officialPricingModel struct {
	RouteID       string           `json:"route_id,omitempty"` // empty for a model to add
	Protocol      string           `json:"protocol"`
	Model         string           `json:"model"`
	UpstreamModel string           `json:"upstream_model"`
	Enabled       bool             `json:"enabled"`
	Result        string           `json:"result"`
	Price         *adminModelPrice `json:"price"`  // with the terms
	Before        *adminModelPrice `json:"before"` // as saved
	// Offers are the official prices that an administrator can choose instead. Without
	// any, PublishedIn names the currencies that the maker publishes and the account
	// cannot use.
	Offers      []officialPrice `json:"offers,omitempty"`
	PublishedIn []string        `json:"published_in,omitempty"`
}

type officialPricingPreview struct {
	Models []officialPricingModel `json:"models"`
	// MissingRate is a currency that spending limits cannot count yet.
	MissingRate string `json:"missing_rate,omitempty"`
}

// pricingDraft holds the settings of an account write that its prices depend on,
// with the names they have in PUT /admin/api/connections/{id}. What it leaves out
// keeps its saved value, as in that write.
type pricingDraft struct {
	Revision          uint64                       `json:"revision"`
	Provider          *string                      `json:"provider"`
	BaseURL           *string                      `json:"base_url"`
	CredentialEnv     *string                      `json:"credential_env"`
	BillingMode       sent[string]                 `json:"billing_mode"`
	CostFactorBPS     sent[*int64]                 `json:"cost_factor_bps"`
	PreferredCurrency sent[string]                 `json:"preferred_currency"`
	OfficialPricing   sent[*pricing.OfficialTerms] `json:"official_pricing"`
	// Models are names that the account does not have yet, as in its publish
	// endpoint. The answer is then about them instead of the saved models.
	Models []json.RawMessage `json:"models"`
}

// apply returns saved as the write of d would store it.
func (d pricingDraft) apply(saved Connection) (Connection, error) {
	next := saved.clone()
	next.ProviderID = d.Provider
	if d.BaseURL != nil {
		next.BaseURL = *d.BaseURL
	}
	if d.CredentialEnv != nil {
		next.CredentialEnv = *d.CredentialEnv
	}
	next.BillingMode, next.CostFactorBPS, next.PreferredCurrency, next.OfficialPricing = d.BillingMode.value, d.CostFactorBPS.value, d.PreferredCurrency.value, d.OfficialPricing.value
	next.omitted = omittedBilling{mode: !d.BillingMode.present, factor: !d.CostFactorBPS.present, currency: !d.PreferredCurrency.present, official: !d.OfficialPricing.present}
	next.RateCard = nil // official prices replace the default price, so it is not part of a draft
	return draftConnection(next, saved, true)
}

// previewOfficialPricing resolves the models of a saved account as if draft were
// saved. It changes nothing.
func (g *Gateway) previewOfficialPricing(ctx context.Context, id string, draft pricingDraft) (*officialPricingPreview, error) {
	saved, ok := g.findConnection(id)
	if !ok {
		return nil, channelNotFound
	}
	if saved.Revision != draft.Revision {
		return nil, fmt.Errorf("%w: connection revision changed, reload before previewing", channelConflict)
	}
	next, err := draft.apply(saved)
	if err != nil {
		return nil, err
	}
	if next.OfficialPricing == nil {
		return nil, badRequestHint("Send official_pricing with a currency and a rate.")
	}
	adding := len(draft.Models) > 0
	if adding {
		names, err := parsePublishSelections(draft.Models)
		if err != nil {
			return nil, err
		}
		g.channels.mu.RLock()
		next.Deployments, err = g.expandNativeDeployments(next, names)
		g.channels.mu.RUnlock()
		if err != nil {
			return nil, err
		}
	}
	out := &officialPricingPreview{Models: []officialPricingModel{}}
	needsRate := g.needsRate(ctx)
	for i, d := range next.Deployments {
		if d.archivedAt != nil {
			continue
		}
		row, err := next.channel(d)
		if err != nil {
			return nil, err
		}
		var before *adminModelPrice
		if !adding {
			now, err := saved.channel(saved.Deployments[i])
			if err != nil {
				return nil, err
			}
			before = g.resolveAdminModelPrice(now, g.describeChannelDestination(now).CatalogID)
		}
		catalogID := g.describeChannelDestination(row).CatalogID
		rates := g.resolvePrice(row.priceQuery(catalogID))
		currency, err := needsRate(rates)
		if err != nil {
			return nil, err
		}
		if d.Enabled || adding {
			out.MissingRate = cmp.Or(out.MissingRate, currency)
		}
		m := officialPricingModel{RouteID: d.ID, Protocol: d.Protocol, Model: d.PublicModel, UpstreamModel: d.UpstreamModel, Enabled: d.Enabled,
			Price: adminPrice(g.Catalog, rates, row.billingPolicy), Before: before}
		switch {
		case m.Price == nil:
			m.Result = pricingUnmatched
			if m.Offers = g.officialOffers(row, catalogID); len(m.Offers) > 0 {
				m.Result = pricingConfirm
			} else {
				m.PublishedIn = g.publishedIn(row, catalogID)
			}
		case row.ownPrice:
			m.Result = pricingOwn
		case rates.Charged != nil:
			m.Result = pricingOfficial
		default:
			m.Result = pricingOther
			m.Offers = g.officialOffers(row, catalogID)
		}
		if adding {
			m.RouteID = "" // it has none yet
		}
		out.Models = append(out.Models, m)
	}
	return out, nil
}

// handlePreviewOfficialPricing serves POST /admin/api/connections/{id}/official-pricing/preview.
func (g *Gateway) handlePreviewOfficialPricing(w http.ResponseWriter, r *http.Request) {
	var draft pricingDraft
	ensureRequestID(w)
	if !readSupplierJSON(w, r, 256<<10, &draft) {
		return
	}
	preview, err := g.previewOfficialPricing(r.Context(), r.PathValue("id"), draft)
	writeChannelSaveResult(w, false, preview, err)
}
