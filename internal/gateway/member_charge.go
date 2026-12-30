package gateway

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

// Why a member's request has no known cost. The member's usage shows these
// verdicts as they are; the page never works them out from other fields.
const (
	chargeNotBilled = "not_billed" // refused or failed before any billable execution
	chargeUnpriced  = "unpriced"   // the usage is known but the model has no price
	chargeSearchFee = "unpriced_search_fee"
	chargePending   = "pending" // still running, or the usage is not known yet
)

// memberCharge is empty when the request's cost is a known amount.
func memberCharge(row meter.Row) string {
	if neverSent(row) || zeroUsageRejected(row) {
		return chargeNotBilled
	}
	if strings.HasPrefix(row.Capability, "skill:") && !hasCostValue(row.CostSummary()) {
		return chargeNotBilled // the gateway serves skill files itself
	}
	if row.CostSettled() {
		if row.HasUnpricedSearch() {
			return chargeSearchFee
		}
		return ""
	}
	if row.Status == "pending" || row.Status == "unknown" {
		return chargePending
	}
	for _, a := range row.Attempts {
		if a.Status == "unknown" {
			return chargePending
		}
	}
	for _, d := range row.Dims {
		if d.Dim != meter.UnpricedSearchFee && (d.PriceStatus == "unknown" || d.PriceStatus == "" && row.PriceSource == "unknown") {
			return chargeUnpriced
		}
	}
	return chargePending
}

// shownCurrency is the currency of a recorded amount for the pages. A settled
// amount without one is in USD, and a page cannot know that.
func shownCurrency(row meter.Row) string {
	if _, currency, ok := row.SettledAmount(); ok && row.Microdollars != nil {
		return currency
	}
	return row.Currency
}

// eventCharge is memberCharge for a stored event, with the row that it judged. A
// success at an amount needs no list, and most events are one.
func eventCharge(ev meter.LedgerEvent) (row meter.Row, charge string) {
	row = meter.VerdictRow(ev, false)
	if row.CostSettled() && !row.HasUnpricedSearch() && eventStatus(ev.Status) == "ok" && !strings.HasPrefix(ev.Capability, "skill:") {
		return row, ""
	}
	row = meter.VerdictRow(ev, true)
	return row, memberCharge(row)
}

// unsentCauses are failures the gateway decides before it calls a provider.
// Any other failure without a recorded attempt may still have been sent: an
// older record, a cancel in flight or an unknown error stays pending.
var unsentCauses = map[string]bool{
	causeFormat: true, causeInput: true, causeHistory: true, causeLimit: true, causeKeyLimit: true, causePrice: true,
	causeVideoOff: true, causeVideoLink: true, causeVideoType: true, causeVideoSize: true,
	causeBound: true, causeRate: true, causeAccess: true, causePolicy: true, causeGuardrail: true, causePaused: true,
	causeCredential: true, causeCooldown: true, causeNoRoute: true, causeBusy: true, causeUpload: true,
	causeBalanceExhausted: true, causeKeyInvalid: true, causeModelNotFound: true, causeRegionRefused: true,
	causeSpendingPaused: true,
}

// attemptUnbilled reports a call that cannot have been charged: it never reached
// the provider, or the provider refused it without usage. A call whose outcome
// is not confirmed has the status "unknown" and is never one of these. From 500
// on, and inside a 200, only an answer that the provider documents counts, which
// has a class. It proves nothing about what ran before it when content had
// arrived or the client broke off.
func attemptMayHaveSearched(a meter.Attempt) bool {
	return searchModel(a.UpstreamModel) || (a.SlotNeeds != nil && a.SlotNeeds.Hosted)
}

func attemptUnbilled(a meter.Attempt) bool {
	if a.Status != "error" || len(a.Dims) != 0 {
		return false
	}
	if a.HTTPStatus == 0 {
		return a.FailureStage == model.StageNotSent || stageCause(a) == causeUnreachable
	}
	// A searching model or hosted-tool attempt that fails with 429 may already
	// have executed a billable web search before hitting the rate limit (INV-03).
	if a.HTTPStatus == http.StatusTooManyRequests && attemptMayHaveSearched(a) {
		return false
	}
	return model.UnbilledRejection(a.HTTPStatus) ||
		causeForFailureClass(a.FailureClass) != "" && a.FirstByteMS == nil && a.EndedBy != meter.EndedByClient
}

// attemptCost uses the same evidence of a refusal as zeroUsageRejected.
// A successful call without a subtotal can fall back to the settled request
// amount. The caller adds that amount once, never on a switch away.
func attemptCost(a meter.Attempt, settledRequest bool) meter.CostSummary {
	if attemptUnbilled(a) {
		return meter.CostSummary{}
	}
	var input, output bool
	for _, d := range a.Dims {
		input = input || d.Dim == "input_tokens"
		output = output || d.Dim == "output_tokens"
	}
	row := meter.Row{Status: a.Status, Dims: a.Dims, CostPending: (!input || !output) && !(settledRequest && !input && !output && len(a.Dims) > 0)}
	cost := row.CostSummary()
	if settledRequest && a.Status == "ok" && !hasCostValue(cost) && !row.HasUnpricedSearch() {
		return meter.CostSummary{}
	}
	return cost
}

// callsModel reports a request whose calls to providers are all recorded.
func callsModel(row meter.Row) bool {
	return strings.HasPrefix(row.Capability, "model:") || meter.IsProbe(row.Capability)
}

// zeroUsageRejected reports a failed model call or search none of whose attempts can have
// been charged (for example HTTP 429, a confirmed non-executed HTTP 503/529, a
// classified HTTP 200 inline error envelope or a refused connection).
func zeroUsageRejected(row meter.Row) bool {
	search := row.Capability == access.WebSearch && !row.CostPending
	if eventStatus(row.Status) != "error" || !callsModel(row) && !search || len(row.Attempts) == 0 || len(row.Dims) != 0 {
		return false
	}
	if row.Microdollars != nil && *row.Microdollars != 0 {
		return false
	}
	for _, v := range row.CostSummary().Cost {
		if v != 0 {
			return false
		}
	}
	rowSearches := searchModel(row.RequestedModel) || searchModel(row.UpstreamModel)
	return !slices.ContainsFunc(row.Attempts, func(a meter.Attempt) bool {
		if rowSearches && a.HTTPStatus == http.StatusTooManyRequests {
			return true
		}
		return !attemptUnbilled(a)
	})
}

// unsentForCost applies the same evidence as the compact cost reads. Full
// rows can additionally flag a damaged attempt list for the explanation of
// a refusal. That flag must not change historical costs or funding.
func unsentForCost(row meter.Row) bool {
	row.AttemptsUnknown = false
	return unsentCauses[rowCause(row)]
}

// neverSent reports a request that ended before any provider was called, so
// nothing can be charged.
func neverSent(row meter.Row) bool {
	if callsModel(row) && row.ConfirmedNoEgress() {
		return true
	}
	// Older searches have no attempts. The price source tells the new ones apart.
	if row.Capability == access.WebSearch && row.PriceSource == priceNoEgress && len(row.Attempts) == 0 && len(row.Dims) == 0 {
		return true
	}
	if len(row.Attempts) == 0 && eventStatus(row.Status) == "error" && callsModel(row) && len(row.Dims) == 0 && unsentForCost(row) {
		for _, v := range row.CostSummary().Cost {
			if v != 0 {
				return false
			}
		}
		return true
	}
	return unsent(row.Status, row.Error, row.Capability, len(row.Attempts), len(row.Dims), row.CostSummary().Cost)
}

// unsent is the one rule behind neverSent, for callers that hold a ledger
// event instead of a row. Only model calls record their attempts, so another
// failed call is never judged unsent from a missing attempt, except when its
// body did not arrive. A failed call of an MCP tool costs nothing and has no
// quantity, also when the tool answered (see toolFailed). One whose outcome is
// not known has the status "unknown" and stays pending. Older records have a
// quantity with the amount that was charged.
func unsent(status, recorded, capability string, attempts, dims int, cost map[string]float64) bool {
	if attempts != 0 {
		return false
	}
	// Whatever has an amount was charged.
	for _, v := range cost {
		if v != 0 {
			return false
		}
	}
	switch eventStatus(status) {
	case "denied":
		return true
	case "error":
		if dims != 0 {
			return false
		}
		if strings.HasPrefix(capability, "mcp:") {
			return true
		}
		cause := failureCause(status, recorded, false)
		return cause == causeUpload || strings.HasPrefix(capability, "model:") && unsentCauses[cause]
	}
	return false
}

// toolFailed reports a call that reached an MCP server and got an error from it
// or from its tool. It costs nothing either, but it was sent. That stays true when
// the client left afterwards: the record then has the cancellation before the
// answer of the server (see mcp.ErrRefused), and its cause is the cancellation.
func toolFailed(row meter.Row) bool {
	row.Error = strings.TrimPrefix(row.Error, context.Canceled.Error()+": ")
	return strings.HasPrefix(row.Capability, "mcp:") && eventStatus(row.Status) == "error" && rowCause(row) == causeTool
}

// memberCost is the row's contribution to the member's totals. An unsent or
// zero-token rejected request adds nothing; an unpriced one is counted apart
// from pending costs.
func memberCost(row meter.Row) (cost meter.CostSummary, unpriced bool) {
	switch memberCharge(row) {
	case chargeNotBilled:
		return meter.CostSummary{Cost: map[string]float64{}}, false
	case chargeUnpriced:
		cost = row.CostSummary()
		cost.PendingCostRows = 0
		return cost, true
	}
	return row.CostSummary(), false
}
