package gateway

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/pricing"
)

// SettleOfficialPrices decides once about the price of each route that a version
// without official prices saved. Such a version took the part of a model name
// before "/" as the price list of an account that has none. A route priced this
// way gets the link that keeps its price; the others get none. Until then the old
// rule applies to them, so no price changes in between.
//
// It waits for the catalog that the gateway is configured to read, because the
// bundled one can give another answer.
func (g *Gateway) SettleOfficialPrices(ctx context.Context) error {
	repo := g.configRepo()
	if repo == nil || g.role == RoleProxy || g.Catalog == nil || !g.Catalog.Current() {
		return nil
	}
	conns := g.listConnections()
	var prices []access.SettledPrice
	for _, c := range conns {
		for _, d := range c.Deployments {
			if !d.priceOpen {
				continue
			}
			p := access.SettledPrice{DeploymentID: d.ID, UpstreamModel: d.UpstreamModel, BaseModel: d.BaseModel}
			if d.archivedAt == nil {
				row, err := c.channel(d)
				if err != nil {
					return err
				}
				request := g.priceRequest(row.priceQuery(g.describeDestination(row.BaseURL, d.UpstreamModel).CatalogID))
				if link := pricing.PrefixLink(request); link != nil {
					p.List, p.Model = link.List, link.Model
				}
			}
			prices = append(prices, p)
		}
	}
	links := map[string]pricing.OfficialLink{}
	for _, p := range prices {
		links[p.DeploymentID] = pricing.OfficialLink{List: p.List, Model: p.Model}
	}
	written, err := repo.SettleOfficialPrices(ctx, prices, func(linked map[string]bool) (events []access.AuditEvent) {
		for _, c := range conns {
			var changes access.AuditChanges
			n := 0
			for _, d := range c.Deployments {
				if linked[d.ID] {
					n++
					link := links[d.ID]
					auditOfficialPrice(&changes, cmp.Or(strings.TrimSpace(d.Name), d.ID), nil, &link)
				}
			}
			if n > 0 {
				events = append(events, withAuditChanges(access.AuditEvent{
					Actor: "system", AuthMethod: "internal", Action: "supplier.official_price.keep", TargetKind: "connection", TargetID: c.ID,
					Summary: fmt.Sprintf("supplier.official_price.keep %s (routes=%d)", c.ID, n), CreatedAt: time.Now().UTC(),
				}, c.Name, changes))
			}
		}
		return events
	})
	if err != nil || len(prices) == 0 {
		return err
	}
	if written > 0 {
		slog.Info("official prices: decided for routes of an earlier version", "routes", written)
	}
	return g.LoadChannels()
}
