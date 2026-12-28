package meter

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

var historicalSubscription = regexp.MustCompile(`^sub_[0-9a-f]{32}$`)
var accountRef = regexp.MustCompile(`^acct_[0-9a-f]{32}$`)
var projectRef = regexp.MustCompile(`^proj_[0-9a-f]{32}$`)
var allowanceRef = regexp.MustCompile(`^limit_[0-9a-f]{32}$`)
var historicalCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

// Isolate damage to attribution from the financial receipt. In particular,
// an ill-typed optional field must not discard the other attempts or their
// measured quantities. All projections decode the same funding object.
func (f *FundingSource) UnmarshalJSON(raw []byte) error {
	type fields FundingSource
	var v fields
	*f = FundingSource{Mode: "unknown"}
	if json.Unmarshal(raw, &v) != nil || !FundingSource(v).validReceipt() {
		return nil
	}
	// A damaged optional explanation cannot invalidate a financial receipt
	// or supply arbitrary labels to an administrator.
	switch v.RouteReason {
	case "reused", "miss_new", "miss_expired", "released_cooldown",
		"released_disabled", "released_revoked", "released_revision",
		"released_missing", "released_higher_tier", "released_preflight",
		"skipped_pin", "skipped_disabled_model", "no_session_key":
	default:
		v.RouteReason = ""
	}
	*f = FundingSource(v)
	return nil
}

func (f FundingSource) validReceipt() bool {
	switch f.Mode {
	case "subscription_quota":
		if f.ApprovalRevision < 0 || len(f.AllowanceRefs) > 32 {
			return false
		}
		if f.AccountRef != "" || f.ProjectRef != "" || len(f.AllowanceRefs) != 0 {
			if !accountRef.MatchString(f.AccountRef) || !projectRef.MatchString(f.ProjectRef) || f.ApprovalRevision == 0 {
				return false
			}
			for j, id := range f.AllowanceRefs {
				if !allowanceRef.MatchString(id) || j > 0 && id <= f.AllowanceRefs[j-1] {
					return false
				}
			}
		}
		if !historicalSubscription.MatchString(f.SubscriptionID) {
			return false
		}
		for _, s := range []string{f.Label, f.Product, f.Plan, f.Provider} {
			if len(s) > 1024 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
				return false
			}
		}
		if f.MeteredEquivalent != nil {
			if len(f.MeteredEquivalent) != 1 {
				return false
			}
			for code, value := range f.MeteredEquivalent {
				if !historicalCurrency.MatchString(code) || value <= 0 || value > float64(1<<63-1)/1e6 {
					return false
				}
			}
		}
		return true
	case "paygo", "free_pool", "unknown", "unsent", "mixed":
		return f.ApprovalRevision == 0 && f.AccountRef == "" && f.ProjectRef == "" && len(f.AllowanceRefs) == 0 && f.SubscriptionID == "" && f.MeteredEquivalent == nil && f.Label == "" && f.Provider == "" && f.Plan == "" && f.Product == ""
	}
	return false
}
