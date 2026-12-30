// Layer 4: 3-Tier Parameter Negotiation for cross-protocol, vendor-specific,
// and declarative model wire-constraint normalization (X-Tollarch-Compat-Warnings).
package model

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

const (
	// WarnAutoStrippedSamplingParamsForThinking is emitted when conflicting
	// temperature (!= 1), top_p, or top_k parameters are stripped for active
	// reasoning / thinking mode.
	WarnAutoStrippedSamplingParamsForThinking = "auto_stripped_sampling_params_for_thinking"
	// WarnAutoStrippedDisabledParamPrefix prefixes each parameter stripped via
	// declarative catalog/route WireConstraints.DisabledParams.
	WarnAutoStrippedDisabledParamPrefix = "auto_stripped_disabled_param:"
	// WarnAutoStrippedVendorParamPrefix 标记跨供应商或跨协议切备时自动剥离的供应商专属扩展参数。
	WarnAutoStrippedVendorParamPrefix = "auto_stripped_vendor_param:"
	// WarnStrippedUnsupportedCacheTTL is emitted when cache_control.ttl is stripped
	// on AWS Bedrock while preserving the cache_control breakpoint.
	WarnStrippedUnsupportedCacheTTL = "stripped_unsupported_cache_ttl"
	// WarnStrippedUnsupportedCacheControl is emitted when Anthropic cache_control
	// breakpoints are stripped for an upstream protocol (such as OpenAI Chat
	// Completions) that has no cache_control representation.
	WarnStrippedUnsupportedCacheControl = "stripped_unsupported_cache_control"
)

// NegotiationSpec describes declarative outbound parameter hygiene combining
// target protocol, upstream vendor family, and model/route wire constraints.
type NegotiationSpec struct {
	TargetProtocol               string
	OriginVendor                 string
	UpstreamVendor               string
	DisabledParams               []string
	AllowedParams                []string
	VendorOnlyParams             []string
	DisableSamplingWhenReasoning bool
}

// NegotiateParams normalizes target-protocol and upstream-vendor parameter
// conflicts in place on body, returning deduplicated compatibility warnings.
func NegotiateParams(body map[string]any, targetProtocol, upstreamVendor string) (warnings []string) {
	return NegotiateOutbound(body, NegotiationSpec{
		TargetProtocol: targetProtocol,
		UpstreamVendor: upstreamVendor,
	})
}

// NegotiateOutbound normalizes protocol, vendor, and declarative model wire
// constraints in place on body, returning deduplicated compatibility warnings.
func NegotiateOutbound(body map[string]any, spec NegotiationSpec) (warnings []string) {
	if body == nil {
		return nil
	}
	target := strings.ToLower(strings.TrimSpace(spec.TargetProtocol))
	vendor := strings.ToLower(strings.TrimSpace(spec.UpstreamVendor))

	// 1. Anthropic Extended / Adaptive Thinking sampling parameter auto-strip.
	if target == "" || target == "anthropic" || target == "messages" {
		if isAnthropicThinkingActive(body["thinking"]) {
			if stripSamplingFields(body) {
				warnings = appendUniqueWarning(warnings, WarnAutoStrippedSamplingParamsForThinking)
			}
		}
	}

	// 2. Declarative model WireConstraints: unconditionally disabled parameters
	// (e.g. strict reasoning models o1/o3/o4/deepseek-reasoner/qwq).
	for _, rawParam := range spec.DisabledParams {
		p := strings.TrimSpace(rawParam)
		if p == "" {
			continue
		}
		stripped := false
		if v, exists := body[p]; exists && v != nil {
			delete(body, p)
			stripped = true
		}
		if stripGeminiGenerationConfigField(body, p) {
			stripped = true
		}
		if stripped {
			warnings = appendUniqueWarning(warnings, WarnAutoStrippedDisabledParamPrefix+p)
		}
	}

	// 3. Declarative hybrid-reasoning constraint: strip conflicting sampling
	// parameters across Chat / Responses / Messages / Gemini when reasoning is active.
	if spec.DisableSamplingWhenReasoning && isAnyReasoningActive(body) {
		if stripSamplingFields(body) {
			warnings = appendUniqueWarning(warnings, WarnAutoStrippedSamplingParamsForThinking)
		}
	}

	// 4. AWS Bedrock cache_control.ttl stripping (preserve {"type": "ephemeral"} breakpoint).
	if vendor == "bedrock" || vendor == "aws-bedrock" {
		if stripCacheControlTTL(body) {
			warnings = appendUniqueWarning(warnings, WarnStrippedUnsupportedCacheTTL)
		}
	}

	// 5. 跨供应商切备时剥离声明式供应商专属参数，防止异构供应商私有扩展泄漏触发上游 400。
	originVendor := strings.ToLower(strings.TrimSpace(spec.OriginVendor))
	if len(spec.VendorOnlyParams) > 0 && originVendor != vendor {
		for _, rawParam := range spec.VendorOnlyParams {
			p := strings.TrimSpace(rawParam)
			if p == "" || slices.Contains(spec.AllowedParams, p) {
				continue
			}
			if v, exists := body[p]; exists && v != nil {
				delete(body, p)
				warnings = appendUniqueWarning(warnings, WarnAutoStrippedVendorParamPrefix+p)
			}
		}
	}

	return warnings
}

const CompatWarningsHeader = "X-Tollarch-Compat-Warnings"

func appendCompatWarnings(tokens, lines []string) []string {
	for _, line := range lines {
		for token := range strings.SplitSeq(line, ",") {
			tokens = appendUniqueWarning(tokens, strings.TrimSpace(token))
		}
	}
	return tokens
}

// ExtractCompatWarnings reads unique tokens in first-seen order across all header lines.
func ExtractCompatWarnings(hdr http.Header) []string {
	return appendCompatWarnings(nil, hdr.Values(CompatWarningsHeader))
}

// AddCompatWarnings merges existing and new tokens into one response header.
func AddCompatWarnings(hdr http.Header, warnings ...string) {
	if hdr == nil || len(warnings) == 0 {
		return
	}
	merged := appendCompatWarnings(ExtractCompatWarnings(hdr), warnings)
	if len(merged) > 0 {
		hdr.Set(CompatWarningsHeader, strings.Join(merged, ","))
	}
}

func stripSamplingFields(body map[string]any) bool {
	stripped := false
	if rawTemp, ok := body["temperature"]; ok && rawTemp != nil && !isNumericOne(rawTemp) {
		delete(body, "temperature")
		stripped = true
	}
	for _, field := range []string{"top_p", "top_k"} {
		if v, ok := body[field]; ok && v != nil {
			delete(body, field)
			stripped = true
		}
	}
	for _, gcKey := range []string{"generationConfig", "generation_config"} {
		if gc, ok := body[gcKey].(map[string]any); ok && gc != nil {
			if rawTemp, has := gc["temperature"]; has && rawTemp != nil && !isNumericOne(rawTemp) {
				delete(gc, "temperature")
				stripped = true
			}
			for _, f := range []string{"topP", "top_p", "topK", "top_k"} {
				if v, has := gc[f]; has && v != nil {
					delete(gc, f)
					stripped = true
				}
			}
		}
	}
	return stripped
}

func stripGeminiGenerationConfigField(body map[string]any, param string) bool {
	aliases := []string{param}
	switch param {
	case "top_p":
		aliases = append(aliases, "topP")
	case "top_k":
		aliases = append(aliases, "topK")
	case "presence_penalty":
		aliases = append(aliases, "presencePenalty")
	case "frequency_penalty":
		aliases = append(aliases, "frequencyPenalty")
	}
	stripped := false
	for _, gcKey := range []string{"generationConfig", "generation_config"} {
		if gc, ok := body[gcKey].(map[string]any); ok && gc != nil {
			for _, k := range aliases {
				if v, has := gc[k]; has && v != nil {
					delete(gc, k)
					stripped = true
				}
			}
		}
	}
	return stripped
}

func isAnyReasoningActive(body map[string]any) bool {
	if isAnthropicThinkingActive(body["thinking"]) {
		return true
	}
	if eff, ok := body["reasoning_effort"].(string); ok {
		e := strings.ToLower(strings.TrimSpace(eff))
		if e != "" && e != "none" && e != "disabled" && e != "off" {
			return true
		}
	}
	if rm, ok := body["reasoning"].(map[string]any); ok && rm != nil {
		if eff, isStr := rm["effort"].(string); isStr {
			e := strings.ToLower(strings.TrimSpace(eff))
			if e != "" && e != "none" && e != "disabled" && e != "off" {
				return true
			}
		}
		if en, isBool := rm["enabled"].(bool); isBool && en {
			return true
		}
	}
	if en, ok := body["enable_thinking"].(bool); ok && en {
		return true
	}
	switch b := body["thinking_budget"].(type) {
	case float64:
		if b > 0 {
			return true
		}
	case int:
		if b > 0 {
			return true
		}
	case int64:
		if b > 0 {
			return true
		}
	}
	for _, gcKey := range []string{"generationConfig", "generation_config"} {
		if gc, ok := body[gcKey].(map[string]any); ok && gc != nil {
			if tc, has := gc["thinkingConfig"].(map[string]any); has && tc != nil {
				if tb, okF := tc["thinkingBudget"].(float64); okF && tb == 0 {
					return false
				}
				return true
			}
		}
	}
	return false
}

func isAnthropicThinkingActive(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		return false
	}
	t, _ := m["type"].(string)
	return t == "enabled" || t == "adaptive"
}

func isNumericOne(v any) bool {
	switch n := v.(type) {
	case float64:
		return n == 1.0
	case float32:
		return n == 1.0
	case int:
		return n == 1
	case int64:
		return n == 1
	case json.Number:
		f, err := n.Float64()
		return err == nil && f == 1.0
	default:
		return false
	}
}

// Visit only wire positions that carry cache breakpoints. Tool inputs,
// schemas and metadata may contain arbitrary data named cache_control.
func stripCacheControlTTL(body map[string]any) bool {
	stripped := false
	strip := func(block map[string]any) {
		cc, _ := block["cache_control"].(map[string]any)
		if _, ok := cc["ttl"]; !ok {
			return
		}
		delete(cc, "ttl")
		if cc["type"] == nil || cc["type"] == "" {
			cc["type"] = "ephemeral"
		}
		stripped = true
	}

	strip(body)
	eachCacheBlock(body["tools"], strip)
	eachCacheBlock(body["system"], strip)
	eachCacheBlock(body["messages"], func(message map[string]any) {
		strip(message)
		eachCacheBlock(message["content"], func(block map[string]any) {
			strip(block)
			if block["type"] == "tool_result" {
				eachCacheBlock(block["content"], strip)
			}
		})
	})
	return stripped
}

func eachCacheBlock(list any, visit func(map[string]any)) {
	switch items := list.(type) {
	case []map[string]any: // produced by the Messages encoder
		for _, block := range items {
			visit(block)
		}
	case []any:
		for _, item := range items {
			if block, ok := item.(map[string]any); ok {
				visit(block)
			}
		}
	}
}
