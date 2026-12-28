package meter

import "strings"

// FinancialSnapshot captures the 8 freeze-on-write immutable financial ledger columns
// persisted at settlement time so historical totals and exports never drift when model
// rate cards, catalog prices, or foreign-exchange rates change later.
type FinancialSnapshot struct {
	PricingVersion       string `json:"pricing_version"`
	BilledServiceTier    string `json:"billed_service_tier"`
	ContextTierApplied   int    `json:"context_tier_applied"`
	NativeCurrency       string `json:"native_currency"`
	NativeCostMicros     int64  `json:"native_cost_micros"`
	FXRateBps            int64  `json:"fx_rate_bps"`
	SettledCostMicros    int64  `json:"settled_cost_micros"`
	OrgShareBps          int    `json:"org_share_bps"`
	ExplicitZeroOrgShare bool   `json:"explicit_zero_org_share,omitempty"`
}

// Normalized fills safe freeze-on-write defaults when individual snapshot fields are omitted.
func (f FinancialSnapshot) Normalized(fallbackCurrency string, fallbackMicros *int64, costPending bool) FinancialSnapshot {
	out := f
	out.PricingVersion = strings.TrimSpace(out.PricingVersion)
	out.BilledServiceTier = strings.ToLower(strings.TrimSpace(out.BilledServiceTier))
	if out.BilledServiceTier == "" {
		out.BilledServiceTier = "standard"
	}
	if out.ContextTierApplied < 0 {
		out.ContextTierApplied = 0
	}
	out.NativeCurrency = strings.ToUpper(strings.TrimSpace(out.NativeCurrency))
	if out.NativeCurrency == "" {
		cur := strings.ToUpper(strings.TrimSpace(fallbackCurrency))
		if cur != "" {
			out.NativeCurrency = cur
		} else {
			out.NativeCurrency = "USD"
		}
	}
	if out.FXRateBps <= 0 {
		out.FXRateBps = 10000
	}
	if out.OrgShareBps <= 0 && !out.ExplicitZeroOrgShare {
		out.OrgShareBps = 10000
	}
	if out.OrgShareBps < 0 {
		out.OrgShareBps = 0
	} else if out.OrgShareBps > 10000 {
		out.OrgShareBps = 10000
	}
	if !costPending && fallbackMicros != nil && *fallbackMicros >= 0 {
		if out.NativeCostMicros == 0 {
			out.NativeCostMicros = *fallbackMicros
		}
		if out.SettledCostMicros == 0 {
			out.SettledCostMicros = *fallbackMicros
		}
	}
	return out
}
