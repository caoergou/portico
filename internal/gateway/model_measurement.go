package gateway

import (
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/meter"
)

// recordedModel is the model that a request is recorded under, and empty for a
// request that was not for a model. A fixed name is what the client asked for. The
// capability records where it was served, even after the route has changed or
// disappeared.
func recordedModel(capability string) string {
	id, ok := strings.CutPrefix(capability, "model:")
	if !ok {
		return ""
	}
	return strings.TrimPrefix(id, "managed/")
}

func matchesResolvedModel(r meter.Row, name string) bool { return recordedModel(r.Capability) == name }

// What became of a request, by what its calls showed about the providers. With
// statusUnsent and statusPending every request has exactly one of them, and the
// status filter selects by it.
const (
	statusAnswered   = "answered"
	statusUnanswered = "unanswered" // it failed at a provider, and no other one answered
	statusCanceled   = "canceled"   // the client ended it
	statusRejected   = "rejected"   // the provider refused the request itself
	statusPending    = "pending"
)

// outcomeOf reads a request as the verdict on the providers does, by the calls
// to one account or, without one, by all of them. The cause says why it was not
// answered.
func outcomeOf(r meter.Row, account string) (outcome, cause string) {
	switch result := flowOutcome(r); {
	case result == "running":
		return statusPending, ""
	case result == "unsent":
		return statusUnsent, rowCause(r)
	case len(r.Attempts) == 0 && result == "error":
		return statusUnanswered, rowCause(r) // interrupted
	case len(r.Attempts) == 0:
		return statusAnswered, "" // recorded before calls were
	}
	asked := func(a meter.Attempt) bool { return account == "" || auditAccount(a) == account }
	// The record of the request shows its own cause, so all calls together have that one.
	why := func(a meter.Attempt) string {
		if cause := rowCause(r); account == "" && cause != causeCanceled {
			return cause
		}
		return callCause(a)
	}
	eachResult(r, asked, func(counts bool, a meter.Attempt, result callResult) {
		switch {
		case !counts:
		case result == callAnswered:
			outcome = statusAnswered
		default:
			outcome, cause = statusUnanswered, why(a)
		}
	})
	if outcome != "" {
		return outcome, cause
	}
	for i, a := range slices.Backward(r.Attempts) {
		if !asked(a) {
			continue
		}
		if a.EndedBy == meter.EndedByClient || i == len(r.Attempts)-1 && canceledRequest(r.Status, r.Error, r.Attempts) {
			return statusCanceled, causeCanceled
		}
		return statusRejected, why(a)
	}
	return statusUnsent, rowCause(r) // not to this account
}

func modelCostSample(r meter.Row) bool {
	status := r.Status
	return (status == "ok" || status == "error" || status == "succeeded" || status == "failed") && len(r.Attempts) > 0 && !r.CostPending && r.Microdollars != nil && *r.Microdollars >= 0 &&
		strings.EqualFold(r.Currency, "USD") && meter.KnownPriceSource(r.PriceSource) && !r.HasUnpricedSearch()
}

func (s *modelSpeedSamples) observeRequest(r meter.Row) {
	if len(r.Attempts) == 0 && eventStatus(r.Status) == "ok" {
		s.unknownMode = true
	}
	for _, a := range r.Attempts {
		s.askedStream = s.askedStream || !a.Test && a.Stream != nil && *a.Stream
		if !a.Test && a.Status == "ok" && eventStatus(r.Status) == "ok" {
			s.observe(a, r.Status)
			return
		}
	}
}

// reportsCache reports whether a share of the input of a request is known to be cached.
func reportsCache(r meter.Row) bool {
	var cache channelStats
	cache.addCacheUsage(r.Dims)
	return cache.CacheInputReports > 0 && cache.pairedInput > 0
}

func hasMeasurement(r meter.Row, sample string) bool {
	if !strings.HasPrefix(r.Capability, "model:") {
		return false
	}
	switch sample {
	case "spend":
		return len(requestCost(r).Cost) > 0
	case "cache":
		return reportsCache(r)
	case "median_cost":
		return modelCostSample(r)
	}
	var speed modelSpeedSamples
	speed.observeRequest(r)
	switch sample {
	case "total":
		return len(speed.totals) > 0
	case "streaming":
		return len(speed.ttft) > 0
	case "non_stream":
		return len(speed.nonStreamRates) > 0
	}
	return false
}

// forModelAccount measures a request once, using the last attempt by the
// selected account. A retry elsewhere must not change its outcome or spend.
// Callers keep the original request for the record panel and the export.
func forModelAccount(r meter.Row, id string) (meter.Row, bool) {
	if id == "" {
		return r, true
	}
	if !strings.HasPrefix(r.Capability, "model:") {
		return meter.Row{}, false
	}
	for i := len(r.Attempts) - 1; i >= 0; i-- {
		a := r.Attempts[i]
		if a.Test || auditAccount(a) != id {
			continue
		}
		if i != len(r.Attempts)-1 {
			r.Error = ""
		}
		if len(r.Attempts) > 1 {
			r.CostEstimated = false
			r.Microdollars, r.Currency, r.PriceSource = nil, "", "dims"
			r.Dims = a.Dims
			r.CostPending = attemptCost(a, false).PendingCostRows > 0
		}
		r.LatencyMS, r.Status = a.LatencyMS, a.Status
		r.Skipped = nil
		r.Attempts = r.Attempts[i : i+1]
		return r, true
	}
	return meter.Row{}, false
}
