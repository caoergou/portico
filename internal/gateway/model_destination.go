package gateway

import (
	"cmp"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/provider"
)

// Descriptive metadata for the admin portal and attempt history. Catalog
// matches never supply routing credentials, entitlements or egress addresses.
type channelDestination struct {
	SupplierID   string         `json:"supplier_id,omitempty"`
	SupplierName string         `json:"supplier_name,omitempty"`
	CatalogModel *catalog.Model `json:"catalog_model,omitempty"`
	// CatalogID is the price list for this endpoint. One supplier can publish a
	// separate list for each region.
	CatalogID string `json:"-"`
}

// recordedSupplier uses the account identity captured at candidate selection.
// Endpoint metadata remains available for catalog lookup and pricing.
func (d channelDestination) recordedSupplier(c candidate) (id, name string) {
	if c.revision != 0 {
		if d.SupplierID == "" {
			// Before account IDs were recorded, the trace used the plugin as its title.
			d.SupplierName = c.m.ID
		}
		d.SupplierID = c.providerID
	}
	return d.SupplierID, d.SupplierName
}

func (g *Gateway) describeDestination(endpoint, modelID string) channelDestination {
	supplier, catalogID := provider.IdentifyEndpoint(endpoint)
	d := channelDestination{SupplierID: supplier, CatalogID: catalogID}
	if g.Catalog == nil {
		return d
	}
	if catalogID != "" {
		if model, ok := g.Catalog.Lookup(catalogID, modelID); ok {
			d.CatalogModel = &model
		}
		return d
	}
	id, name, model, ok := g.Catalog.MatchEndpoint(endpoint, modelID)
	if !ok {
		return d
	}
	// A catalog cannot relabel a custom endpoint as a registered official origin.
	if _, reserved := provider.Lookup(id); reserved {
		return d
	}
	return channelDestination{SupplierID: id, SupplierName: name, CatalogModel: &model, CatalogID: id}
}

// describeChannelDestination resolves endpoint supplier identity and catalog
// intelligence for ch, falling back to ch.BaseModel when ch.UpstreamModel is
// an opaque deployment ID (such as Volcengine ep-*, Azure deployment names, or
// fine-tuned checkpoints).
func (g *Gateway) describeChannelDestination(ch Channel) channelDestination {
	d := g.describeDestination(ch.BaseURL, ch.UpstreamModel)
	bm := strings.TrimSpace(ch.BaseModel)
	if d.CatalogModel != nil || bm == "" || g.Catalog == nil {
		return d
	}
	if catalog.IsDatedVersion(ch.UpstreamModel, bm) {
		// The base model gives the price. Facts known for the version itself stay.
		if cm, ok := g.Catalog.LookupCanonicalDisplay(cmp.Or(d.SupplierID, ch.providerID), ch.UpstreamModel); ok {
			d.CatalogModel = withoutPrice(cm)
			return d
		}
	}
	if d.CatalogID != "" {
		if cm, ok := g.Catalog.Lookup(d.CatalogID, bm); ok {
			d.CatalogModel = &cm
			return d
		}
	}
	if cm, ok := g.Catalog.LookupCanonicalDisplay(cmp.Or(d.SupplierID, ch.providerID), bm); ok {
		d.CatalogModel = withoutPrice(cm)
	}
	return d
}

// withoutPrice keeps the facts of a model found at another provider and leaves
// out the prices, which do not apply here.
func withoutPrice(m catalog.Model) *catalog.Model {
	m.ModelPrice, m.LaterPrices, m.Prices = catalog.ModelPrice{}, nil, nil
	m.ExplicitCacheReadBps, m.CacheWrite1hBps = 0, 0
	return &m
}
