package gateway

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota/cost"
)

func sentSubscription(a meter.Attempt) string {
	if a.Test || a.FailureStage == "not_sent" || a.Funding == nil || a.Funding.Mode != "subscription_quota" {
		return ""
	}
	return a.Funding.SubscriptionID
}

// A ring segment is exclusive. A subscription's history also includes a
// request in which another source participated, still listed only once.
func matchesFunding(row meter.Row, group, subscription string) bool {
	if group == "" && subscription == "" {
		return true
	}
	if !fundingModel(row) || group != "" && requestFunding(row).Key() != group {
		return false
	}
	return subscription == "" || slices.ContainsFunc(row.Attempts, func(a meter.Attempt) bool { return sentSubscription(a) == subscription })
}

func subscriptionIDs(row meter.Row) string {
	if !fundingModel(row) {
		return ""
	}
	var ids []string
	for _, a := range row.Attempts {
		if id := sentSubscription(a); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return strings.Join(ids, " ")
}

// Keep the whole request destination columns intact in exports. Identify
// the attempts the selected subscription's measures came from separately.
func selectedDeployments(row meter.Row, selected string) string {
	if selected == "" {
		return ""
	}
	var deployments []string
	for _, a := range row.Attempts {
		if a.DeploymentID != "" && sentSubscription(a) == selected && !slices.Contains(deployments, a.DeploymentID) {
			deployments = append(deployments, a.DeploymentID)
		}
	}
	return sanitizeCSVCell(strings.Join(deployments, " "))
}

// The stored whole charge may include a currency conversion or adjustment.
// Only use an attempt subtotal when every sent attempt reconciles to that
// receipt, in its recorded currency and at the ledger's precision.
func attemptSubtotal(row meter.Row, id string) (int64, string, bool) {
	total, currency, ok := row.SettledAmount()
	if !ok || row.HasUnpricedSearch() {
		return 0, "", false
	}
	var part int64
	for _, a := range row.Attempts {
		if a.FailureStage == "not_sent" || attemptUnbilled(a) {
			continue
		}
		if len(a.Dims) == 0 || a.Status == "unknown" {
			return 0, "", false
		}
		for _, d := range a.Dims {
			if cost.Currency(d.Currency) != currency || d.PriceStatus == "unknown" {
				return 0, "", false
			}
			amount, exact := exactDimMicros(d)
			if !exact || amount > total {
				return 0, "", false
			}
			total -= amount
			if sentSubscription(a) == id {
				part += amount
			}
		}
	}
	return part, currency, total == 0
}

// Convert the stored decimal representation once. There is no per-attempt
// rounding policy in a request receipt, so never allocate fractional micros.
func exactDimMicros(d meter.Dim) (int64, bool) {
	whole, decimal, _ := strings.Cut(strconv.FormatFloat(d.Cost, 'f', -1, 64), ".")
	if len(decimal) > 6 {
		return 0, false
	}
	v, err := strconv.ParseInt(whole+decimal+strings.Repeat("0", 6-len(decimal)), 10, 64)
	return v, err == nil && v >= 0
}

// Scope only the measures of a mixed or partially identified request.
// Keep its full attempt list for the group, drill-down and audit trail.
func subscriptionMeasures(row meter.Row, id string) meter.Row {
	if id == "" || requestFunding(row).SubscriptionID == id {
		return row
	}
	amount, currency, ok := attemptSubtotal(row, id)
	// The marker describes the whole request, never an attempt subtotal.
	row.CostEstimated = false
	row.Dims = nil
	row.NativeCostMicros, row.NativeCurrency, row.SettledCostMicros, row.FXRateBps, row.OrgShareBps = 0, "", 0, 0, 0
	row.Microdollars, row.Currency, row.CostPending = nil, "", !ok
	if ok {
		row = row.WithReconciledAmount(amount, currency)
	} else {
		row.PriceSource = "unknown"
	}
	for _, a := range row.Attempts {
		if sentSubscription(a) != id {
			continue
		}
		for _, d := range a.Dims {
			if !ok {
				d.PriceStatus, d.Cost, d.UnitPrice = "unknown", 0, 0
			}
			row.Dims = append(row.Dims, d)
		}
	}
	return row
}

func (f focusQuery) includes(r meter.Row) bool {
	return (f.model == "" || auditType(r.Capability) == "model" && auditModel(r) == f.model) && matchesFunding(r, f.funding, f.subscription)
}

func (f focusQuery) selectedEvent(ev meter.LedgerEvent) (meter.LedgerEvent, bool) {
	if f.subscription == "" && f.funding == "" && f.model == "" {
		return ev, true
	}
	r := meter.EventRow(ev)
	if !f.includes(r) {
		return ev, false
	}
	if f.subscription != "" && requestFunding(r).SubscriptionID != f.subscription {
		r = subscriptionMeasures(r, f.subscription)
		dims, _ := json.Marshal(r.Dims)
		ev.DimsJSON = string(dims)
		ev.CostEstimated = r.CostEstimated
		ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.CacheWriteTokens = nil, nil, nil, nil
		ev.Microdollars, ev.Currency, ev.CostPending, ev.PriceSource = r.Microdollars, r.Currency, r.CostPending, r.PriceSource
		ev.NativeCostMicros, ev.NativeCurrency = 0, ""
		ev.SettledCostMicros, ev.FXRateBps, ev.OrgShareBps = 0, 0, 0
	}
	return ev, true
}
