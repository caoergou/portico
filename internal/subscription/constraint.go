package subscription

import (
	"slices"
	"time"
)

// Constraint describes a reading, never an entitlement. Recheck is the
// latest known lower bound across simultaneous limits, not a promise
// that a rolling window will be full or a plan renewed.
type Constraint struct {
	Source   string     `json:"binding_source,omitempty"`
	Primary  string     `json:"primary,omitempty"`
	Blocked  bool       `json:"blocked"`
	Unknown  bool       `json:"unknown"`
	Partial  bool       `json:"partial,omitempty"`
	Recheck  *time.Time `json:"recheck,omitempty"`
	Covering *int       `json:"covering_resets,omitempty"`
}

func (s Snapshot) Constraint(model, tool string) Constraint {
	return s.ForConsumer(model, tool, "", "")
}

func (w Window) matchesUse(model, tool string) bool {
	return (w.Tool == "" || w.Tool == tool) && (model == "" || len(w.Models) == 0 || slices.Contains(w.Models, model))
}

// Excludes requires explicit evidence that every capacity window is for
// a different model or tool. No data, or usage alone, cannot prove this.
func (s Snapshot) Excludes(model, tool string) bool {
	scoped := false
	for _, w := range s.Windows {
		if w.Kind == "usage" {
			continue
		}
		if w.Expired || w.matchesUse(model, tool) {
			return false
		}
		scoped = true
	}
	return s.State == "ok" && scoped
}

func (s Snapshot) ForConsumer(model, tool, account, project string) Constraint {
	if s.State != "ok" {
		return Constraint{Unknown: true}
	}
	var result Constraint
	var binding []string
	var earliest *time.Time
	var unknownEnd bool
	var fraction float64
	hasScope, matched := map[string]bool{}, map[string]bool{}
	for _, w := range s.Windows {
		if w.Kind == "usage" || !w.matchesUse(model, tool) {
			continue
		}
		if w.Scope == "account" || w.Scope == "project" {
			hasScope[w.Scope] = true
			ref := account
			if w.Scope == "project" {
				ref = project
			}
			if w.Subject == "" {
				result.Unknown = true
				continue
			}
			if w.Subject != ref {
				continue
			}
			matched[w.Scope] = true
		}
		if w.Expired {
			result.Unknown = true
			continue
		}
		if w.Blocked {
			binding = append(binding, w.ID)
			result.Blocked = true
			var next *time.Time
			switch w.Kind {
			case "rolling":
				next = w.Next
			case "fixed", "resetting":
				next = w.End
			}
			if next == nil {
				unknownEnd = true
				result.Partial = w.Kind == "rolling"
				result.Primary = w.ID
				result.Recheck = nil
			} else if !unknownEnd && (result.Recheck == nil || result.Recheck.Before(*next)) {
				result.Recheck = next
				result.Partial = w.Kind == "rolling"
				result.Primary = w.ID
			}
			continue
		}
		if w.Remaining == nil || w.Total == nil || *w.Total <= 0 {
			result.Unknown = true
			continue
		}
		if result.Blocked {
			continue
		}
		left := *w.Remaining / *w.Total
		if result.Primary == "" || w.Exhaustion != nil && (earliest == nil || w.Exhaustion.Before(*earliest)) ||
			earliest == nil && left < fraction {
			result.Primary = w.ID
			earliest = w.Exhaustion
			fraction = left
		}
	}
	if result.Primary == "" || len(matched) < len(hasScope) {
		result.Unknown = true
	}
	if result.Unknown || !result.Blocked || s.Resets == nil {
		return result
	}
	n := 0
	for _, g := range s.Resets {
		if slices.ContainsFunc(binding, func(id string) bool { return !slices.Contains(g.Covers, id) }) {
			continue
		}
		usable := g.usable()
		if usable == nil {
			return result
		}
		n += *usable
	}
	result.Covering = &n
	return result
}
