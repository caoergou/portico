package cost

import (
	"strings"
	"time"
)

// Refusal records the policy decision in the limit's currency, independently
// of any charge. An unavailable amount (e.g. a pause before sizing) stays nil.
// This is private ledger evidence. Never embed it in a member response.
type Refusal struct {
	Layer        string    `json:"layer"`
	Period       string    `json:"period"`
	Currency     string    `json:"currency,omitempty"`
	OwnerID      string    `json:"owner_id,omitempty"`
	OwnerName    string    `json:"owner_name,omitempty"`
	SpentMicros  *int64    `json:"spent_micros,omitempty"`
	HeldMicros   *int64    `json:"held_micros,omitempty"`
	NeededMicros *int64    `json:"needed_micros,omitempty"`
	LimitMicros  *int64    `json:"limit_micros,omitempty"`
	ResetsAt     time.Time `json:"resets_at,omitzero"`
	Paused       bool      `json:"paused,omitempty"`
}

// Valid distinguishes a stored refusal from an absent or damaged record.
func (r *Refusal) Valid() bool {
	if r == nil || r.LimitMicros == nil || len(r.Currency) != 3 || strings.Trim(r.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
		return false
	}
	switch r.Layer {
	case "person", "group", "everyone", "group_pool":
		if r.Period != "day" && r.Period != "week" && r.Period != "month" {
			return false
		}
	case "key":
		if r.Period != "total" || !r.ResetsAt.IsZero() {
			return false
		}
	default:
		return false
	}
	for _, amount := range []*int64{r.LimitMicros, r.SpentMicros, r.HeldMicros, r.NeededMicros} {
		if amount != nil && *amount < 0 {
			return false
		}
	}
	if r.Paused {
		return *r.LimitMicros == 0 && r.ResetsAt.IsZero()
	}
	return (r.SpentMicros != nil && r.HeldMicros != nil) || (r.NeededMicros != nil && *r.NeededMicros > *r.LimitMicros)
}
