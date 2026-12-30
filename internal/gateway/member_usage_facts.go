package gateway

import (
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota/cost"
)

// minSpeedWindowMS is the shortest answer whose output speed says something.
// A few tokens that arrive together would read as thousands per second.
const minSpeedWindowMS = 1000

// memberUsageFacts are the facts of a call a member may know. They name no
// provider, account, route or provider text (INV-11).
type memberUsageFacts struct {
	BudgetRefusal *budgetRefusal `json:"budget_refusal,omitempty"`
	// Sent says whether a provider was called.
	Sent bool `json:"sent"`
	// Stream says whether the answer was streamed. It is absent when no provider was called.
	Stream *bool `json:"stream,omitempty"`
	// FirstTokenMS is absent when it was not recorded, and after a retry: it is
	// measured from the last try, so it would not fit the duration of the request.
	FirstTokenMS *int64 `json:"first_token_ms,omitempty"`
	// OutputTPS is absent when the answer was too short to measure.
	OutputTPS *float64 `json:"output_tps,omitempty"`
	// Tries counts the calls to providers when there was more than one.
	Tries int `json:"tries,omitempty"`
	// CacheSaved is what the cache saved compared with the input price.
	CacheSaved map[string]float64 `json:"cache_saved,omitempty"`
}

func usageFacts(row meter.Row, charge string) memberUsageFacts {
	out := memberUsageFacts{BudgetRefusal: recordedBudgetRefusal(row, false)}
	if charge == "" {
		out.CacheSaved = rowCacheSaving(row.Dims)
	}
	n := len(row.Attempts)
	if n == 0 {
		out.Sent = toolFailed(row)
		return out
	}
	last := row.Attempts[n-1]
	out.Sent, out.Stream = true, last.Stream
	if n > 1 {
		out.Tries = n
	} else if last.Stream != nil && *last.Stream {
		out.FirstTokenMS = last.FirstByteMS
	}
	if first, tps, ok := last.SpeedSample(); ok && last.LatencyMS-first >= minSpeedWindowMS {
		out.OutputTPS = &tps
	}
	return out
}

// rowCacheSaving needs one input and one cache price in the same currency. With
// several of either, which belong together is not known.
func rowCacheSaving(dims []meter.Dim) map[string]float64 {
	var input, read *meter.Dim
	for i := range dims {
		d := &dims[i]
		switch d.Dim {
		case "input_tokens":
			if input != nil {
				return nil
			}
			input = d
		case "cache_read_tokens":
			if read != nil {
				return nil
			}
			read = d
		}
	}
	if input == nil || read == nil || input.PriceStatus == "unknown" || read.PriceStatus == "unknown" || read.UnitPrice < 0 || read.Quantity <= 0 {
		return nil
	}
	currency := sessionCurrency(read.Currency)
	if currency == "" || currency != sessionCurrency(input.Currency) {
		return nil
	}
	if saved, _ := cacheSaving(input.UnitPrice, read.UnitPrice, read.Quantity).Float64(); saved > 0 {
		return map[string]float64{currency: saved}
	}
	return nil
}

// budgetRefusal is an explicit allowlist. The ledger snapshot itself is private.
// A missing amount is different from a known zero.
type budgetRefusal struct {
	Unrecorded bool      `json:"unrecorded,omitempty"`
	Layer      string    `json:"layer,omitempty"`
	Period     string    `json:"period,omitempty"`
	Paused     bool      `json:"paused,omitempty"`
	ResetsAt   time.Time `json:"resets_at,omitzero"`
	OwnerID    string    `json:"owner_id,omitempty"`
	OwnerName  string    `json:"owner_name,omitempty"`
	Currency   string    `json:"currency,omitempty"`
	// Decimal strings preserve all 64 bits when a browser reads the decision.
	LimitMicros  *int64 `json:"limit_micros,string,omitempty"`
	SpentMicros  *int64 `json:"spent_micros,string,omitempty"`
	HeldMicros   *int64 `json:"held_micros,string,omitempty"`
	NeededMicros *int64 `json:"needed_micros,string,omitempty"`
}

func recordedBudgetRefusal(row meter.Row, admin bool) *budgetRefusal {
	switch row.Status {
	case "ok", "succeeded", "pending":
		return nil
	}
	if r := showBudgetRefusal(row.Refusal, admin); r != nil {
		if !admin && row.Refusal.Layer == "group" {
			// As in My limits, identify the per-member rule. A shared
			// pool never exposes its owner, amounts or membership.
			r.OwnerName = row.Refusal.OwnerName
		}
		return r
	}
	// Older spending refusals have a stable prefix. A throttle or a
	// request-count quota can have the same short cause in the console.
	text := row.Error
	if text == access.ErrBudget.Error() || strings.HasPrefix(text, access.ErrBudget.Error()+":") ||
		text == "scoped key sub-budget exhausted" || text == "key_budget_exceeded" {
		return &budgetRefusal{Unrecorded: true}
	}
	return nil
}

// The caller and the member see the same facts, with no group identifier
// or other members' figures. Only the admin may follow a link to the policy.
func showBudgetRefusal(r *cost.Refusal, admin bool) *budgetRefusal {
	if !r.Valid() {
		return nil
	}
	out := &budgetRefusal{Layer: r.Layer, Period: r.Period, Paused: r.Paused, ResetsAt: r.ResetsAt}
	if admin {
		out.OwnerID, out.OwnerName = r.OwnerID, r.OwnerName
	} else if r.Layer == "group_pool" {
		return out
	}
	out.Currency, out.LimitMicros = r.Currency, r.LimitMicros
	out.SpentMicros, out.HeldMicros, out.NeededMicros = r.SpentMicros, r.HeldMicros, r.NeededMicros
	return out
}
