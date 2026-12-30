package gateway

import (
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

// What an adjustment can change for the person who sent the request.
const (
	effectCost    = "cost"
	effectAnswer  = "answer"
	effectNone    = "none"
	effectUnknown = "unknown"
)

// The console lists the groups in this order.
var effectOrder = []string{effectCost, effectAnswer, effectUnknown, effectNone}

// adjustment is one kind of change the gateway made so that the provider
// accepts the request. The console has a text for each kind and shows the
// effect it is given (INV-14).
type adjustment struct {
	Kind   string `json:"kind"`
	Effect string `json:"effect"`
	// Names are the settings concerned, when there is something to name.
	Names []string `json:"names,omitempty"`
	// Codes are the recorded texts, for a bug report.
	Codes []string `json:"codes"`
}

// callAdjustments are the changes for one provider account. After a switch the
// next provider can have others, or none.
type callAdjustments struct {
	Account string       `json:"account,omitempty"`
	Items   []adjustment `json:"items"`
}

// adjustmentEffects holds every kind. A test checks that each has a text.
var adjustmentEffects = map[string]string{
	"cache_markers":        effectCost,
	"cache_lifetime":       effectCost,
	"history_trimming":     effectCost,
	"sampling_thinking":    effectAnswer,
	"unsupported_setting":  effectAnswer,
	"earlier_thinking":     effectAnswer,
	"strict_schema":        effectAnswer,
	"thinking_translated":  effectAnswer,
	"thinking_budget":      effectAnswer,
	"thinking_too_low":     effectAnswer,
	"thinking_unsupported": effectAnswer,
	"thinking_off":         effectAnswer,
	"beta_header":          effectNone,
	"renamed":              effectNone,
	"redundant":            effectNone,
	"thinking_separate":    effectNone,
	"thinking_same":        effectNone,
	"other":                effectUnknown,
}

var (
	renamedNote   = regexp.MustCompile(`^renamed (\S+) to (\S+)$`)
	redundantNote = regexp.MustCompile(`^stripped redundant (\S+) on `)
	settingNote   = regexp.MustCompile(`^stripped unsupported (\w+) on `)
	// A level that was asked for, and what was sent instead.
	effortNote = regexp.MustCompile(`^(?:enabled .+ and )?rewrote reasoning_effort=(\S+) to (.+)$`)
	// The same request in the provider's words: off, or the same budget or level.
	sameThinking = regexp.MustCompile(`^(?:rewrote reasoning controls to (?:thinking\.type=disabled|enable_thinking=false|enable_thinking=true, thinking_budget=\d+)|normalized reasoning controls to reasoning_effort=\S+)$`)
	// On, without the level or budget that may have come with it.
	thinkingOn    = regexp.MustCompile(`^rewrote reasoning controls to (?:thinking\.type=enabled|enable_thinking=true)$`)
	noThinkingSet = regexp.MustCompile(`^stripped unsupported (?:thinking/budget parameters|.+ \(model always thinks .+\))$|^enabled .+ and stripped unsupported reasoning_effort$`)
	separateNote  = regexp.MustCompile(`^enabled .+ for separated reasoning_details output$`)
)

// classifyEffort compares the level that was asked for with what was sent.
func classifyEffort(asked, sent string) (kind, name string) {
	if strings.HasSuffix(sent, "thinking.type=disabled") {
		return "thinking_too_low", asked
	}
	if before, _, omitted := strings.Cut(sent, " (omitted "); omitted {
		return "thinking_translated", asked + " → " + before
	}
	last := sent[strings.LastIndex(sent, " ")+1:]
	level := strings.TrimPrefix(last, "reasoning_effort=")
	if level == asked {
		return "thinking_same", asked
	}
	return "thinking_translated", asked + " → " + level
}

// classifyAdjustment reads one recorded text: a compatibility code, or a note
// of a provider's own rules.
func classifyAdjustment(text string) (kind, name string) {
	switch text {
	case model.WarnStrippedUnsupportedCacheControl:
		return "cache_markers", ""
	case model.WarnStrippedUnsupportedCacheTTL:
		return "cache_lifetime", ""
	case model.WarnAutoStrippedSamplingParamsForThinking:
		return "sampling_thinking", ""
	case model.WarnStrippedForeignReasoningEnvelope:
		return "earlier_thinking", ""
	case model.WarnDowngradedIncompatibleStrictSchema:
		return "strict_schema", ""
	}
	if name, ok := strings.CutPrefix(text, model.WarnAutoStrippedVendorParamPrefix); ok {
		switch name {
		case "anthropic-beta":
			return "beta_header", name
		case "context_management":
			return "history_trimming", name
		}
		return "unsupported_setting", name
	}
	if name, ok := strings.CutPrefix(text, model.WarnAutoStrippedDisabledParamPrefix); ok {
		return "unsupported_setting", name
	}
	if m := renamedNote.FindStringSubmatch(text); m != nil {
		return "renamed", m[1] + " → " + m[2]
	}
	if m := effortNote.FindStringSubmatch(text); m != nil {
		return classifyEffort(m[1], m[2])
	}
	if m := settingNote.FindStringSubmatch(text); m != nil {
		return "unsupported_setting", m[1]
	}
	if m := redundantNote.FindStringSubmatch(text); m != nil {
		return "redundant", m[1]
	}
	// Only texts that are known get a kind. A new one reads as "other", and
	// fails the test until it has its own.
	switch {
	case sameThinking.MatchString(text):
		return "thinking_same", ""
	case thinkingOn.MatchString(text):
		return "thinking_translated", ""
	case noThinkingSet.MatchString(text):
		return "thinking_unsupported", ""
	case separateNote.MatchString(text):
		return "thinking_separate", ""
	case text == "stripped unsupported thinking token budget":
		return "thinking_budget", ""
	case text == "disabled thinking because prior assistant reasoning_content could not be restored":
		return "thinking_off", ""
	case strings.HasPrefix(text, "stripped non-1.0 temperature "):
		return "sampling_thinking", "temperature"
	}
	return "other", ""
}

// rowAdjustments keeps the calls apart: what was changed for a provider that
// failed was not changed for the one that answered.
func rowAdjustments(row meter.Row) []callAdjustments {
	var out []callAdjustments
	for _, attempt := range row.Attempts {
		items := attemptAdjustments(attempt.Warnings)
		if len(items) == 0 {
			continue
		}
		call := callAdjustments{Account: attempt.AccountName, Items: items}
		// A retry with the same account makes the same changes.
		if !slices.ContainsFunc(out, func(c callAdjustments) bool { return reflect.DeepEqual(c, call) }) {
			out = append(out, call)
		}
	}
	return out
}

// attemptAdjustments groups the changes of one call by effect.
func attemptAdjustments(warnings []string) []adjustment {
	var out []adjustment
	for _, w := range warnings {
		w = strings.TrimSpace(w)
		text := strings.TrimSpace(strings.TrimPrefix(w, "compat:"))
		if text == "" || strings.HasPrefix(w, guardrailNote) {
			continue
		}
		kind, name := classifyAdjustment(text)
		i := slices.IndexFunc(out, func(a adjustment) bool { return a.Kind == kind })
		if i < 0 {
			i = len(out)
			out = append(out, adjustment{Kind: kind, Effect: adjustmentEffects[kind]})
		}
		if name != "" && !slices.Contains(out[i].Names, name) {
			out[i].Names = append(out[i].Names, name)
		}
		if !slices.Contains(out[i].Codes, text) {
			out[i].Codes = append(out[i].Codes, text)
		}
	}
	slices.SortStableFunc(out, func(a, b adjustment) int {
		return slices.Index(effectOrder, a.Effect) - slices.Index(effectOrder, b.Effect)
	})
	return out
}
