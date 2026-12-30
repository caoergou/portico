package provider

import (
	"fmt"
	"strings"
)

// Official docs, read 2026-12-05 and 2026-12-18:
// https://platform.kimi.com/docs/api/overview.md
// https://platform.kimi.com/docs/api/list-models
// https://platform.kimi.com/docs/api/chat
// https://platform.kimi.com/docs/api/errors
// https://platform.kimi.com/docs/guide/use-thinking-models
// https://platform.kimi.ai/docs/api/overview
// https://platform.kimi.ai/docs/api/list-models
const (
	moonshotOrigin   = "https://api.moonshot.cn"
	moonshotOpenAI   = moonshotOrigin + "/v1"
	moonshotMessages = moonshotOrigin + "/anthropic"
	moonshotModel    = "kimi-k3.1-pro"
)

var moonshot = Definition{
	ID: "moonshotai-cn", Name: "Kimi", Group: groupVendor,
	KeysURL: "https://platform.kimi.com/console/api-keys",
	Regions: []Region{
		{Name: "China", Endpoints: compatibleEndpoints(moonshotOpenAI, moonshotMessages), KeysURL: "https://platform.kimi.com/console/api-keys", catalogURL: moonshotOpenAI + "/models"},
		{Name: "Global", Endpoints: compatibleEndpoints("https://api.moonshot.ai/v1", "https://api.moonshot.ai/anthropic"), KeysURL: "https://platform.kimi.ai/console/api-keys", catalogURL: "https://api.moonshot.ai/v1/models", catalogID: "moonshotai"},
	},
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_MOONSHOT",
	ModelCatalog:  true, CatalogURL: moonshotOpenAI + "/models", CatalogAuth: "bearer",
	endpoints: map[string]string{"openai-chat": moonshotOpenAI, "openai-responses": moonshotOpenAI, "anthropic": moonshotMessages},
	failures: []failureRule{
		{status: 503, errType: "server_unavailable", class: FailureOverloaded},
		{status: 429, errType: "engine_overloaded_error", class: FailureOverloaded},
		{errType: "exceeded_current_quota_error", class: FailureBalanceExhausted},
		{errType: "invalid_authentication_error", class: FailureKeyInvalid},
		{errType: "incorrect_api_key_error", class: FailureKeyInvalid},
		{errType: "resource_not_found_error", class: FailureModelNotFound},
		{errType: "content_filter", class: FailureContentRefused},
		{status: 400, phrase: PhrasePromptTooLong, class: FailureContextTooLong},
	},
	behavior: &Behavior{
		RewriteRequest: moonshotRewriteRequest,
		ReasoningHistory: &ReasoningHistoryRule{
			RequireOnToolCalls:     moonshotRequireReasoningHistory,
			DisableThinkingForTurn: moonshotDisableThinkingForTurn,
		},
	},
	Deployments: []Deployment{
		suggested("moonshot", moonshotModel, "Kimi K3.1 Pro", "openai-chat", moonshotOpenAI),
		suggested("moonshot", moonshotModel, "Kimi K3.1 Pro", "openai-responses", moonshotOpenAI),
		suggested("moonshot", moonshotModel, "Kimi K3.1 Pro", "anthropic", moonshotMessages),
	},
}

func moonshotIsK3(m string) bool {
	return strings.HasPrefix(m, "kimi-k3")
}

func moonshotIsK2ThinkingOnly(m string) bool {
	return strings.Contains(m, "-thinking") || strings.HasPrefix(m, "kimi-k2.7-code")
}

func moonshotIsDefaultThinkingHybrid(m string) bool {
	return strings.HasPrefix(m, "kimi-k2.5") || strings.HasPrefix(m, "kimi-k2.6")
}

func moonshotRewriteRequest(protocol, upstreamModel string, body map[string]any) ([]string, error) {
	if protocol != "openai-chat" || body == nil {
		return nil, nil
	}
	pr, reqErr := inspectReasoning(body)
	if reqErr != nil {
		return nil, reqErr
	}
	var warnings []string
	m := normalizedModelName(upstreamModel)

	if moonshotIsK3(m) {
		if pr.disableRequested {
			return nil, cannotDisableThinkingErr(pr)
		}
		if pr.enableRequested {
			if rawTemp, ok := body["temperature"]; ok && rawTemp != nil {
				if temp, isNum := numberToFloat(rawTemp); !isNum || temp != 1.0 {
					delete(body, "temperature")
					warnings = appendWarn(warnings, "stripped non-1.0 temperature (thinking model requires fixed temperature=1.0)")
				}
			}
		}
		cleaned := false
		for _, k := range []string{"reasoning", "thinking", "enable_thinking", "thinking_budget"} {
			if body[k] != nil {
				delete(body, k)
				cleaned = true
			}
		}
		if pr.hasEffort {
			mapped := mapEffortToLowHighMax(pr.effort)
			if body["reasoning_effort"] != mapped {
				body["reasoning_effort"] = mapped
				warnings = appendWarn(warnings, fmt.Sprintf("rewrote reasoning_effort=%s to %s", pr.effort, mapped))
			} else if cleaned {
				warnings = appendWarn(warnings, fmt.Sprintf("normalized reasoning controls to reasoning_effort=%s", mapped))
			}
			if pr.hasBudget {
				warnings = appendWarn(warnings, strippedBudgetNote)
			}
		} else if cleaned {
			warnings = appendWarn(warnings, "stripped unsupported thinking/budget parameters")
		}
		return warnings, nil
	}

	if moonshotIsK2ThinkingOnly(m) {
		if pr.disableRequested {
			return nil, cannotDisableThinkingErr(pr)
		}
		var stripped []string
		for _, k := range []string{"reasoning_effort", "reasoning", "enable_thinking", "thinking_budget"} {
			if body[k] != nil {
				delete(body, k)
				stripped = append(stripped, k)
			}
		}
		if tm, ok := body["thinking"].(map[string]any); ok && tm["budget_tokens"] != nil {
			delete(tm, "budget_tokens")
			stripped = append(stripped, "thinking.budget_tokens")
		}
		if strings.HasPrefix(m, "kimi-k2.7-code") && pr.enableRequested {
			if setThinkingType(body, "enabled") && len(stripped) == 0 {
				warnings = appendWarn(warnings, "rewrote reasoning controls to thinking.type=enabled")
			}
		} else if body["thinking"] != nil {
			delete(body, "thinking")
			stripped = append(stripped, "thinking")
		}
		if len(stripped) > 0 {
			warnings = appendWarn(warnings, fmt.Sprintf("stripped unsupported %s (model always thinks without effort levels)", strings.Join(stripped, ", ")))
		}
		return warnings, nil
	}

	if pr.disableRequested {
		changed := false
		for _, k := range []string{"reasoning_effort", "reasoning", "enable_thinking", "thinking_budget"} {
			if body[k] != nil {
				delete(body, k)
				changed = true
			}
		}
		if setThinkingType(body, "disabled") {
			changed = true
		}
		if changed {
			warnings = appendWarn(warnings, "rewrote reasoning controls to thinking.type=disabled")
		}
		return warnings, nil
	}
	if !pr.enableRequested {
		return nil, nil
	}

	changed := false
	for _, k := range []string{"reasoning_effort", "reasoning", "enable_thinking", "thinking_budget"} {
		if body[k] != nil {
			delete(body, k)
			changed = true
		}
	}
	if tm, ok := body["thinking"].(map[string]any); ok && tm["budget_tokens"] != nil {
		delete(tm, "budget_tokens")
		changed = true
	}
	if setThinkingType(body, "enabled") {
		changed = true
	}
	if changed {
		warnings = appendWarn(warnings, "rewrote reasoning controls to thinking.type=enabled")
	}
	return warnings, nil
}

func moonshotRequireReasoningHistory(protocol, upstreamModel string, body map[string]any) bool {
	if protocol != "openai-chat" {
		return false
	}
	m := normalizedModelName(upstreamModel)
	if moonshotIsK3(m) || moonshotIsK2ThinkingOnly(m) {
		return true
	}
	if tm, ok := body["thinking"].(map[string]any); ok {
		switch tm["type"] {
		case "disabled":
			return false
		case "enabled":
			return true
		}
	}
	return moonshotIsDefaultThinkingHybrid(m)
}

func moonshotDisableThinkingForTurn(protocol, upstreamModel string, body map[string]any) (string, bool) {
	if protocol != "openai-chat" || body == nil {
		return "", false
	}
	m := normalizedModelName(upstreamModel)
	if moonshotIsK3(m) || moonshotIsK2ThinkingOnly(m) {
		return "", false
	}
	delete(body, "reasoning_effort")
	body["thinking"] = map[string]any{"type": "disabled"}
	return "disabled thinking because prior assistant reasoning_content could not be restored", true
}
