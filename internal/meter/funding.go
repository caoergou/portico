package meter

// FundingSource is the administrator's dispatch-time evidence. It describes
// where a request went. Only a provider receipt can establish a quota debit.
type FundingSource struct {
	// RouteReason describes the account selection. Only dimensions received
	// from the provider can establish cache reads and writes.
	RouteReason      string   `json:"route_reason,omitempty"`
	AccountRef       string   `json:"account_ref,omitempty"`
	ProjectRef       string   `json:"project_ref,omitempty"`
	AllowanceRefs    []string `json:"allowance_refs,omitempty"`
	ApprovalRevision int64    `json:"approval_revision,omitempty"`
	Product          string   `json:"product,omitempty"`
	Mode             string   `json:"mode"`
	SubscriptionID   string   `json:"subscription_id,omitempty"`
	Label            string   `json:"label,omitempty"`
	Provider         string   `json:"provider,omitempty"`
	Plan             string   `json:"plan,omitempty"`
	// MeteredEquivalent is a comparison at the routing-time reference price.
	// It never enters ledger charges, holds, provider balances or spend limits.
	MeteredEquivalent map[string]float64 `json:"metered_equivalent,omitempty"`
}

// Funding counts a request once even when several providers were tried.
// Missing evidence cannot establish either a free call or a local refusal.
func (r Row) Funding() FundingSource {
	var source FundingSource
	incomplete := false
	for _, a := range r.Attempts {
		if a.FailureStage == "not_sent" {
			continue
		}
		f := FundingSource{Mode: "unknown"}
		if a.Funding != nil {
			switch a.Funding.Mode {
			case "paygo", "free_pool":
				f.Mode = a.Funding.Mode
			case "subscription_quota":
				if a.Funding.SubscriptionID != "" {
					f = *a.Funding
				}
			}
		}
		if f.Mode == "unknown" {
			incomplete = true
			continue
		}
		if source.Mode != "" {
			if source.Mode != f.Mode || source.SubscriptionID != f.SubscriptionID {
				return FundingSource{Mode: "mixed"}
			}
			// An attempt's reference price cannot value the whole request
			// when more than one attempt reached the same source.
			f.MeteredEquivalent = nil
		}
		source = f
	}
	// One identified attempt and an unknown one do not prove the
	// existence of a second source. Two distinct receipts above do.
	if incomplete {
		return FundingSource{Mode: "unknown"}
	}
	if source.Mode != "" {
		return source
	}
	if len(r.Attempts) > 0 || r.ConfirmedNoEgress() {
		return FundingSource{Mode: "unsent"}
	}
	return FundingSource{Mode: "unknown"}
}

// ConfirmedNoEgress requires a recorded local zero. A cancellation or
// missing attempt history alone cannot tell whether the provider was called.
func (r Row) ConfirmedNoEgress() bool {
	return (r.Status == "denied" || r.Status == "error" || r.Status == "aborted") &&
		len(r.Attempts) == 0 && len(r.Dims) == 0 && !r.CostPending &&
		r.PriceSource == "no_egress" && r.Microdollars != nil && *r.Microdollars == 0
}

func (f FundingSource) Key() string {
	if f.SubscriptionID != "" {
		return f.SubscriptionID
	}
	return f.Mode
}

// WithReconciledAmount uses the exact integer amount of a validated
// selection instead of re-summing the displayed price components.
// The original price source and persisted receipt remain unchanged.
func (r Row) WithReconciledAmount(micros int64, currency string) Row {
	r.Microdollars, r.Currency, r.reconciled = &micros, currency, true
	return r
}
