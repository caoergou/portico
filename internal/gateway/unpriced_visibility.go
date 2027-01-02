package gateway

import (
	"context"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/pricing"
)

// withoutUnpricedRefusals drops the model capabilities that the spend
// reservation (reserveModelAttempt) refuses for p because of the price: a limit,
// a shared amount of a group or the amount of the key binds p, the model is not
// exempt from limits, and none of its routes has an input and an output price
// that all of these can count. Without any of them, calls go through and the
// cost stays pending. caps are unprojected capabilities.
func (g *Gateway) withoutUnpricedRefusals(ctx context.Context, p *access.Principal, caps []Capability) []Capability {
	visible, _ := g.filterPricedModels(ctx, p, caps)
	return visible
}

func (g *Gateway) filterPricedModels(ctx context.Context, p *access.Principal, caps []Capability) ([]Capability, string) {
	if p == nil {
		return caps, ""
	}
	return g.filterPricedRoutes(ctx, p, caps, g.memberSubscriptionRoutes(p, g.channels.snapshot(), ""))
}

func (g *Gateway) filterPricedRoutes(ctx context.Context, p *access.Principal, caps []Capability, channels []Channel) ([]Capability, string) {
	var reason string
	var refused map[string]bool
	err := g.withCallLimits(ctx, p, func(tx access.QuotaTx, limits callLimits) error {
		if !limits.any() {
			return nil
		}
		for _, c := range caps {
			if c.Kind != "model" {
				continue
			}
			block := g.priceBlock(c, channels, limits)
			if block == "" {
				continue
			}
			exempt, _, err := readModelQuotaExemption(ctx, tx, strings.TrimPrefix(c.ID, "model:"))
			if err != nil || exempt {
				// An unreadable exemption is refused at call time for another reason.
				continue
			}
			if refused == nil {
				refused = make(map[string]bool)
			}
			refused[c.ID] = true
			if c.Entitled && len(c.Missing) == 0 && (reason == "" || block == "exchange_rate" || reason == "config_price") {
				reason = block
			}
		}
		return nil
	})
	if err != nil || len(refused) == 0 {
		return caps, ""
	}
	out := make([]Capability, 0, len(caps)-len(refused))
	for _, c := range caps {
		if c.Kind == "model" && refused[c.ID] {
			continue
		}
		out = append(out, c)
	}
	return out, reason
}

// One usable route suffices. Prefer a price that needs only a conversion.
func (g *Gateway) priceBlock(c Capability, channels []Channel, limits callLimits) string {
	if c.Plugin == "managed" {
		reason := ""
		for _, ch := range channels {
			if ch.PublicModel != c.Model || !ch.routable() {
				continue
			}
			block := limits.priceBlock(g.resolvePrice(ch.priceQuery(g.describeDestination(ch.BaseURL, ch.UpstreamModel).CatalogID)))
			if block == "" {
				return ""
			}
			if reason == "" || block == "exchange_rate" {
				reason = block
			}
		}
		return reason
	}
	m := g.plugin(c.Plugin)
	if m == nil {
		return ""
	}
	prices, currency, _ := pricing.ModelRates(m, g.Catalog, c.Model)
	return limits.staticPriceBlock(prices, currency)
}
