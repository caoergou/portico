package gateway

import (
	"fmt"
	"net/http"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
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

// A contract matches prices automatically. Existing links remain readable
// through officialPrice, but there are no new choices while the policy is on.
func (g *Gateway) officialOffers(ch Channel, catalogID string) (offers []officialPrice) {
	if ch.billingPolicy.Official != nil || ch.billingPolicy.Mode == pricing.BillingSubscriptionQuota || ch.billingPolicy.Mode == pricing.BillingFreePool {
		return nil
	}
	for _, p := range g.Catalog.OfficialPrices(ch.effectiveCatalogModel(), catalogID) {
		offer := g.officialPrice(ch, catalogID, pricing.OfficialLink{List: p.List.ID, Model: p.Model})
		if offer == nil || offer.Price == nil {
			continue
		}
		offer.Undated = p.Undated
		offers = append(offers, *offer)
	}
	return offers
}

// A batch must check the policy before skipping saved links or reporting price conflicts.
func (c *Connection) checkManualOfficialPrice() error {
	if c.OfficialPricing != nil {
		return badRequestHint("This account matches official prices automatically. Set a custom price to override the match.")
	}
	return nil
}

// checkOfficialPrice refuses a link to anything but an offer. The amounts come
// from the catalog, never from the request.
func (g *Gateway) checkOfficialPrice(c Connection, d Deployment, s supplierSettings) error {
	if s.OfficialPrice == nil {
		return nil
	}
	if err := c.checkManualOfficialPrice(); err != nil {
		return err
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

// officialChoice is the official price that an administrator ticked for a supplier.
type officialChoice struct {
	Routes        []routeRef           `json:"routes"`
	OfficialPrice pricing.OfficialLink `json:"official_price"`
}

// chooseOfficialPrices prices several models of one account in one write, or none
// of them. It is for models without a price: one that got a price since the page
// was read is a conflict, because nobody chose to replace that price.
func (g *Gateway) chooseOfficialPrices(models []officialChoice, actor auditActorContext) error {
	if len(models) == 0 || len(models) > maxOfficialChoices {
		return badRequestHint("Choose the price of 1 to 200 models.")
	}
	list := make([]supplierChange, len(models))
	for i, m := range models {
		list[i] = supplierChange{m.Routes, func(c *Connection, first Deployment, routes []*Deployment) error {
			if err := c.checkManualOfficialPrice(); err != nil {
				return err
			}
			var todo []*Deployment
			for _, d := range routes {
				if !parseRateCard(d.rateCardID).HasOwnTokenPrice() && d.OfficialPrice.Same(&m.OfficialPrice) {
					continue
				}
				row, err := c.channel(*d)
				if err != nil {
					return err
				}
				if g.resolveAdminModelPrice(row, g.describeDestination(row.BaseURL, d.UpstreamModel).CatalogID) != nil {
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
		Models []officialChoice `json:"models"`
	}
	if !readSupplierJSON(w, r, 256<<10, &body) {
		return
	}
	writeChannelSaveResult(w, false, map[string]any{"ok": true}, g.chooseOfficialPrices(body.Models, g.auditActor(w, r)))
}
