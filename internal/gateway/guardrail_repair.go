package gateway

import (
	"encoding/json"
	"strconv"

	"github.com/caoergou/tollarch/internal/guardrails"
)

// unknownValue stands in the change history for a value that nobody can read.
const unknownValue = "unknown"

// guardrailRemains is what can be read of a stored policy. For a valid one that
// is everything.
type guardrailRemains struct {
	savedGuardrailPolicy
	// unknown holds the fields, by their stored names, without a readable value.
	unknown map[string]bool
	// patterns counts the custom patterns, damaged ones included. damaged has
	// the positions of those, from 1.
	patterns int
	damaged  []int
}

// readGuardrailRemains reads a damaged document field by field. Values that are
// not valid are left out, so that nothing quotes them.
func readGuardrailRemains(raw json.RawMessage) guardrailRemains {
	r := guardrailRemains{unknown: map[string]bool{}}
	var fields map[string]json.RawMessage
	readable := json.Unmarshal(raw, &fields) == nil && fields != nil
	read := func(name string, value any) {
		// A field that is not there is off, as in a valid policy.
		if stored, ok := fields[name]; !readable || ok && json.Unmarshal(stored, value) != nil {
			r.unknown[name] = true
		}
	}
	read("action", &r.Action)
	if !r.Action.Valid() {
		r.Action, r.unknown["action"] = "", true
	}
	read("enable_secrets", &r.EnableSecrets)
	read("enable_pii", &r.EnablePII)
	read("off_kinds", &r.OffKinds)
	read("kinds_version", &r.KindsVersion)
	read("exempt_private_channel", &r.ExemptPrivateChannel)
	read("turned_off", &r.TurnedOff)
	read("min_score", &r.MinScore)
	if (guardrails.Policy{Action: guardrails.ActionBlock, MinScore: r.MinScore}).Validate() != nil {
		r.MinScore, r.unknown["min_score"] = 0, true
	}
	r.dropUnknownKinds()
	if r.knowsKinds(true) {
		r.applyLegacyKinds()
	}

	var patterns []json.RawMessage
	read("custom_patterns", &patterns)
	r.patterns = len(patterns)
	for i, stored := range patterns {
		var pattern string
		if json.Unmarshal(stored, &pattern) != nil || (guardrails.Policy{Action: guardrails.ActionBlock, CustomPatterns: []string{pattern}}).Validate() != nil {
			r.damaged = append(r.damaged, i+1)
			continue
		}
		r.CustomPatterns = append(r.CustomPatterns, pattern)
	}
	return r
}

// strict is the start of a replacement: every kind on, internal providers
// included, and the custom patterns that still work. A field that the
// administrator does not send cannot weaken the policy.
func (r guardrailRemains) strict() guardrails.Policy {
	return guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true, EnablePII: true, CustomPatterns: r.CustomPatterns}
}

// was returns the old value of a field for the change history.
func (r guardrailRemains) was(field, value string) string {
	if r.unknown[field] {
		return unknownValue
	}
	return value
}

// knowsKinds reports whether the choice of each kind can be read, for keys or
// for personal data.
func (r guardrailRemains) knowsKinds(personal bool) bool {
	if personal {
		return !r.unknown["enable_pii"] && !r.unknown["off_kinds"]
	}
	return !r.unknown["enable_secrets"] && !r.unknown["off_kinds"]
}

// guardrailRemainsView tells an administrator what a replacement keeps and what
// it loses. A field that cannot be read is missing. It has no pattern text.
type guardrailRemainsView struct {
	Action               guardrails.Action `json:"action,omitempty"`
	EnableSecrets        *bool             `json:"enable_secrets,omitempty"`
	EnablePII            *bool             `json:"enable_pii,omitempty"`
	OffKinds             *[]string         `json:"off_kinds,omitempty"`
	ExemptPrivateChannel *bool             `json:"exempt_private_channel,omitempty"`
	MinScore             *float64          `json:"min_score,omitempty"`
	PatternsKept         *int              `json:"patterns_kept,omitempty"`
	PatternsDamaged      []int             `json:"patterns_damaged,omitempty"`
}

// view is nil when nothing can be read.
func (r guardrailRemains) view() *guardrailRemainsView {
	v := guardrailRemainsView{Action: r.Action, PatternsDamaged: r.damaged}
	found := r.Action != ""
	known := func(field string) bool {
		found = found || !r.unknown[field]
		return !r.unknown[field]
	}
	if known("enable_secrets") {
		v.EnableSecrets = &r.EnableSecrets
	}
	if known("enable_pii") {
		v.EnablePII = &r.EnablePII
	}
	if known("off_kinds") {
		kinds := nonNil(r.OffKinds)
		v.OffKinds = &kinds
	}
	if known("exempt_private_channel") {
		v.ExemptPrivateChannel = &r.ExemptPrivateChannel
	}
	if known("min_score") {
		v.MinScore = &r.MinScore
	}
	if known("custom_patterns") {
		kept := len(r.CustomPatterns)
		v.PatternsKept = &kept
	}
	if !found {
		return nil
	}
	return &v
}

func yesNo(v bool) string { return strconv.FormatBool(v) }

func scoreText(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
