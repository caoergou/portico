package gateway

import (
	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

// A package cannot choose which API accounts its report can describe.
// Operators confirm the allowance and choose accounts within this list.
// A report without a reviewed product/region mapping stays standalone.
func readerAccount(o extension.Offer, a *access.ChannelRecord) bool {
	if a.ProviderID == "" || a.SecretUpdatedAt == nil || a.BillingMode != string(pricing.BillingSubscriptionQuota) || a.ArchivedAt != nil {
		return false
	}
	return provider.MatchesReport(a.ProviderID, a.BaseURL, o.Vendor, o.Product, o.Regions)
}
