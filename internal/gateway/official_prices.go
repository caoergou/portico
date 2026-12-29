package gateway

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/pricing"
)

// officialPrice is an entry of a maker's price list with the amounts that it
// gives the account, its cost factor included. Price is nil when the entry is
// gone from the catalog. PeakOnly is true when the entry has prices by time of
// day that a chosen official price does not use.
type officialPrice struct {
	catalog.OfficialPrice
	Price    *adminModelPrice `json:"price"`
	PeakOnly bool             `json:"peak_only,omitempty"`
}

func (g *Gateway) officialPrice(ch Channel, catalogID string, link pricing.OfficialLink) *officialPrice {
	if ch.billingPolicy.Mode == pricing.BillingSubscriptionQuota || ch.billingPolicy.Mode == pricing.BillingFreePool {
		return nil
	}
	ch.RateCard, ch.OfficialPrice = nil, &link
	price := g.resolveAdminModelPrice(ch, catalogID)
	peakOnly := false
	if price != nil && g.Catalog != nil && link.List != "" {
		currency := price.Currency
		if price.OfficialPricing != nil {
			currency = price.OfficialPricing.From // the terms start from this price
		}
		if card, ok := g.Catalog.LookupCard(link.List, link.Model); ok && card.OffPeak != nil && !card.Prices[currency].Flat {
			peakOnly = true
		}
	}
	return &officialPrice{
		OfficialPrice: catalog.OfficialPrice{List: g.Catalog.PriceListFor(link.List, link.Model), Model: link.Model},
		Price:         price,
		PeakOnly:      peakOnly,
	}
}

// officialOffers returns the prices of the maker that an administrator can
// choose for a route. Nothing applies one by itself: a reseller can charge more
// or less. A plan costs nothing per request, so there is nothing to choose.
func (g *Gateway) officialOffers(ch Channel, catalogID string) (offers []officialPrice) {
	if ch.billingPolicy.Mode == pricing.BillingSubscriptionQuota || ch.billingPolicy.Mode == pricing.BillingFreePool {
		return nil
	}
	list := g.Catalog.OfficialPrices
	if ch.billingPolicy.Official != nil {
		list = g.Catalog.OfficialPricesInAnyCurrency
	}
	for _, p := range list(ch.effectiveCatalogModel(), catalogID) {
		offer := g.officialPrice(ch, catalogID, pricing.OfficialLink{List: p.List.ID, Model: p.Model})
		if offer == nil || offer.Price == nil {
			continue
		}
		offer.Undated = p.Undated
		offers = append(offers, *offer)
	}
	return offers
}

// publishedIn names the currencies in which the maker of a model publishes a price.
// It is for a route without an offer: then none of them is one that the account can use.
func (g *Gateway) publishedIn(ch Channel, catalogID string) (currencies []string) {
	for _, p := range g.Catalog.OfficialPricesInAnyCurrency(ch.effectiveCatalogModel(), catalogID) {
		card, _ := g.Catalog.LookupCard(p.List.ID, p.Model)
		for currency, q := range card.Prices {
			if q.Complete() && !q.Flat && !slices.Contains(currencies, currency) {
				currencies = append(currencies, currency)
			}
		}
	}
	slices.Sort(currencies)
	return currencies
}

// checkOfficialPrice refuses a link to anything but an offer. The amounts come
// from the catalog, never from the request.
func (g *Gateway) checkOfficialPrice(c Connection, d Deployment, s supplierSettings) error {
	if s.OfficialPrice == nil {
		return nil
	}
	row, err := c.channel(d)
	if err != nil {
		return err
	}
	for _, offer := range g.officialOffers(row, g.describeDestination(row.BaseURL, d.UpstreamModel).CatalogID) {
		if offer.List.ID == s.OfficialPrice.List && offer.Model == s.OfficialPrice.Model {
			return nil
		}
	}
	return badRequestHint("The maker of this model has no such price. Reload to see the prices that you can choose.")
}

// An official price is chosen at the terms at which it was shown, so a write names the
// revision that the account had when the offers were read. Every account needs it: one
// without official pricing now can have had it then.
func requireOfferRevision(revision uint64) error {
	if revision == 0 {
		return badRequestHint("Send connection_revision from the list of suppliers that has the offers.")
	}
	return nil
}

func (c *Connection) checkOfferRevision(revision uint64) error {
	if revision != c.Revision {
		return fmt.Errorf("%w: connection revision changed, reload before saving", channelConflict)
	}
	return nil
}

// officialChoice is the official price that an administrator ticked for a supplier.
type officialChoice struct {
	Routes        []routeRef           `json:"routes"`
	OfficialPrice pricing.OfficialLink `json:"official_price"`
}

// chooseOfficialPrices prices several models of one account in one write, or none
// of them. It is for models without a price: one that got a price since the page
// was read is a conflict, because nobody chose to replace that price. An account that
// charges official prices replaces any other price this way. The page names the one
// that applies now, and the revision of the route covers a price typed meanwhile.
// The terms of the account decide the amounts too, and they have the revision of the
// account: the one that the page read together with the offers.
func (g *Gateway) chooseOfficialPrices(account uint64, models []officialChoice, actor auditActorContext) error {
	if len(models) == 0 || len(models) > maxOfficialChoices {
		return badRequestHint("Choose the price of 1 to 200 models.")
	}
	if err := requireOfferRevision(account); err != nil {
		return err
	}
	list := make([]supplierChange, len(models))
	for i, m := range models {
		list[i] = supplierChange{m.Routes, func(c *Connection, first Deployment, routes []*Deployment) error {
			if err := c.checkOfferRevision(account); err != nil {
				return err
			}
			var todo []*Deployment
			for _, d := range routes {
				if d.rateCardID == nil && d.OfficialPrice.Same(&m.OfficialPrice) {
					continue
				}
				row, err := c.channel(*d)
				if err != nil {
					return err
				}
				if c.OfficialPricing == nil && g.resolveAdminModelPrice(row, g.describeDestination(row.BaseURL, d.UpstreamModel).CatalogID) != nil {
					return fmt.Errorf("%w: %s has a price now", channelConflict, first.PublicModel)
				}
				todo = append(todo, d)
			}
			if len(todo) == 0 {
				return nil
			}
			return g.applySettings(c, first, todo, supplierSettings{OfficialPrice: &m.OfficialPrice})
		}}
	}
	return g.changeSuppliers(list, "supplier.official_price.choose", actor)
}

// maxOfficialChoices is as many models as the console adds to an account at once.
// The text of the refusal names it too.
const maxOfficialChoices = 200

// handleChooseOfficialPrices serves PUT /admin/api/suppliers/official-prices.
func (g *Gateway) handleChooseOfficialPrices(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ConnectionRevision uint64           `json:"connection_revision"`
		Models             []officialChoice `json:"models"`
	}
	if !readSupplierJSON(w, r, 256<<10, &body) {
		return
	}
	writeChannelSaveResult(w, false, map[string]any{"ok": true}, g.chooseOfficialPrices(body.ConnectionRevision, body.Models, g.auditActor(w, r)))
}
