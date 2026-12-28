package provider

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
)

// Behavior attaches optional supplier-specific request and response rules to a
// registered provider Definition. Shared packages invoke these hooks without
// naming any supplier.
type Behavior struct {
	RewriteRequest       func(protocol, upstreamModel string, body map[string]any) (warnings []string, err error)
	NormalizeStreamFrame func(protocol, upstreamModel string, data []byte) (normalized []byte, streamErr *EmbeddedError)
	DetectStatus200Error func(protocol, upstreamModel string, raw []byte) (normalized []byte, embeddedErr *EmbeddedError)
	ReasoningHistory     *ReasoningHistoryRule
	// OfficialEndpointOnly drops the hooks for an account that names this supplier
	// but points at another address, such as a compatible relay.
	OfficialEndpointOnly bool
}

// ReasoningHistoryRule describes when a supplier requires prior assistant
// reasoning_content on multi-turn tool calls and whether thinking can be turned
// off for a single turn when prior reasoning cannot be restored.
type ReasoningHistoryRule struct {
	RequireOnToolCalls     func(protocol, upstreamModel string, body map[string]any) bool
	DisableThinkingForTurn func(protocol, upstreamModel string, body map[string]any) (warning string, ok bool)
}

// RequestError reports a pre-egress request parameter incompatibility when an
// explicit caller control cannot take effect on the selected supplier/model.
type RequestError struct {
	Code    string
	Param   string
	Message string
}

func (e *RequestError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Param != "" {
		return fmt.Sprintf("unsupported parameter %s", e.Param)
	}
	return "invalid request parameter"
}

// EmbeddedError describes an upstream failure hidden inside an HTTP 200 payload
// or SSE frame. Upstream message strings are never carried here.
type EmbeddedError struct {
	Status int
	Type   string
	Code   string
}

// Behavior returns the supplier's optional behavior hooks, or nil.
func (d Definition) Behavior() *Behavior { return d.behavior }

// ResolveSupplierID resolves a registered supplier ID from an explicit account
// provider ID or, when empty or unregistered, from an official endpoint URL.
func ResolveSupplierID(supplierID, rawURL string) string {
	id := strings.ToLower(strings.TrimSpace(supplierID))
	if id != "" {
		if d, ok := Lookup(id); ok {
			return d.ID
		}
	}
	if strings.TrimSpace(rawURL) != "" {
		if d := supplierAt(rawURL); d != nil {
			return d.ID
		}
	}
	return ""
}

// ResolveBehavior returns the registered Behavior for supplierID or rawURL, or nil.
func ResolveBehavior(supplierID, rawURL string) *Behavior {
	id := ResolveSupplierID(supplierID, rawURL)
	if id == "" {
		return nil
	}
	d, ok := Lookup(id)
	if !ok {
		return nil
	}
	if d.behavior != nil && d.behavior.OfficialEndpointOnly && strings.TrimSpace(rawURL) != "" {
		if at := supplierAt(rawURL); at == nil || at.ID != d.ID {
			return nil
		}
	}
	return d.behavior
}

// --- Package-internal helpers shared by supplier definitions ---

var validEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

type parsedReasoning struct {
	hasEffort        bool
	effort           string
	effortParam      string
	hasReasoningObj  bool
	hasThinkingObj   bool
	thinkingType     string
	hasEnableBool    bool
	enableBool       bool
	hasBudget        bool
	budget           int
	budgetSource     string
	disableRequested bool
	enableRequested  bool
}

func inspectReasoning(body map[string]any) (parsedReasoning, *RequestError) {
	var p parsedReasoning
	if body == nil {
		return p, nil
	}
	if rawEffort, ok := body["reasoning_effort"]; ok && rawEffort != nil {
		eff, isStr := rawEffort.(string)
		eff = strings.ToLower(strings.TrimSpace(eff))
		if !isStr || !slices.Contains(validEfforts, eff) {
			return p, &RequestError{
				Code:    "invalid_reasoning_effort",
				Param:   "reasoning_effort",
				Message: "reasoning_effort must be one of none, minimal, low, medium, high, xhigh, or max",
			}
		}
		p.hasEffort = true
		p.effort = eff
		p.effortParam = "reasoning_effort"
		if eff == "none" {
			p.disableRequested = true
		} else {
			p.enableRequested = true
		}
	}
	if rawR, ok := body["reasoning"]; ok && rawR != nil {
		if rm, isMap := rawR.(map[string]any); isMap {
			p.hasReasoningObj = true
			if rawEff, has := rm["effort"]; has && rawEff != nil {
				eff, isStr := rawEff.(string)
				eff = strings.ToLower(strings.TrimSpace(eff))
				if !isStr || !slices.Contains(validEfforts, eff) {
					return p, &RequestError{
						Code:    "invalid_reasoning_effort",
						Param:   "reasoning.effort",
						Message: "reasoning.effort must be one of none, minimal, low, medium, high, xhigh, or max",
					}
				}
				if !p.hasEffort {
					p.hasEffort = true
					p.effort = eff
					p.effortParam = "reasoning.effort"
				}
				if eff == "none" {
					p.disableRequested = true
				} else {
					p.enableRequested = true
				}
			}
			if en, isBool := rm["enabled"].(bool); isBool {
				if en {
					p.enableRequested = true
				} else {
					p.disableRequested = true
				}
			}
			if b, ok := positiveInt(rm["budget_tokens"]); ok && !p.hasBudget {
				p.hasBudget, p.budget, p.budgetSource = true, b, "reasoning.budget_tokens"
				p.enableRequested = true
			} else if b, ok := positiveInt(rm["max_tokens"]); ok && !p.hasBudget {
				p.hasBudget, p.budget, p.budgetSource = true, b, "reasoning.max_tokens"
				p.enableRequested = true
			}
		}
	}
	if rawT, ok := body["thinking"]; ok && rawT != nil {
		if tm, isMap := rawT.(map[string]any); isMap {
			p.hasThinkingObj = true
			tt, _ := tm["type"].(string)
			tt = strings.ToLower(strings.TrimSpace(tt))
			p.thinkingType = tt
			switch tt {
			case "disabled":
				p.disableRequested = true
			case "enabled", "adaptive":
				p.enableRequested = true
			}
			if b, ok := positiveInt(tm["budget_tokens"]); ok && !p.hasBudget {
				p.hasBudget, p.budget, p.budgetSource = true, b, "thinking.budget_tokens"
				if tt != "disabled" {
					p.enableRequested = true
				}
			}
		}
	}
	if rawEn, ok := body["enable_thinking"]; ok && rawEn != nil {
		if en, isBool := rawEn.(bool); isBool {
			p.hasEnableBool = true
			p.enableBool = en
			if en {
				p.enableRequested = true
			} else {
				p.disableRequested = true
			}
		}
	}
	if rawB, ok := body["thinking_budget"]; ok && rawB != nil {
		if b, ok := positiveInt(rawB); ok {
			p.hasBudget, p.budget, p.budgetSource = true, b, "thinking_budget"
			if !p.disableRequested {
				p.enableRequested = true
			}
		}
	}
	if p.disableRequested && p.enableRequested {
		param := p.effortParam
		if param == "" {
			param = "thinking"
		}
		return p, &RequestError{
			Code:    "conflicting_reasoning_controls",
			Param:   param,
			Message: "conflicting reasoning controls cannot both enable and disable thinking",
		}
	}
	return p, nil
}

func (p parsedReasoning) disableParam() string {
	if p.effortParam != "" && p.effort == "none" {
		return p.effortParam
	}
	if p.hasThinkingObj && p.thinkingType == "disabled" {
		return "thinking"
	}
	if p.hasEnableBool && !p.enableBool {
		return "enable_thinking"
	}
	return "reasoning_effort"
}

func cannotDisableThinkingErr(p parsedReasoning) *RequestError {
	return &RequestError{
		Code:    "unsupported_reasoning_effort",
		Param:   p.disableParam(),
		Message: "thinking cannot be disabled on an always-thinking model",
	}
}

func normalizedModelName(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	return m
}

func positiveInt(v any) (int, bool) {
	f, ok := numberToFloat(v)
	if !ok || f <= 0 || f > float64(math.MaxInt32) || math.Trunc(f) != f {
		return 0, false
	}
	return int(f), true
}

func numberToFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func mapEffortToLowHighMax(effort string) string {
	switch effort {
	case "minimal", "low":
		return "low"
	case "xhigh", "max":
		return "max"
	default:
		return "high"
	}
}

func setThinkingType(body map[string]any, typ string) bool {
	if tm, ok := body["thinking"].(map[string]any); ok && tm != nil {
		if len(tm) == 1 && tm["type"] == typ {
			return false
		}
	}
	body["thinking"] = map[string]any{"type": typ}
	return true
}

// strippedBudgetNote says that a token budget for thinking was dropped, for
// notes that otherwise only name the level.
const strippedBudgetNote = "stripped unsupported thinking token budget"

func appendWarn(warns []string, msg string) []string {
	if msg == "" || slices.Contains(warns, msg) {
		return warns
	}
	return append(warns, msg)
}
