package provider

import (
	"fmt"
	"strings"
)

// Official docs, read 2026-12-05 and 2026-12-18:
// https://platform.minimax.cn/docs/api-reference/text-openai-api
// https://platform.minimax.cn/docs/api-reference/responses-create.md
// https://platform.minimax.cn/docs/api-reference/text-chat-anthropic.md
// https://platform.minimax.cn/docs/api-reference/models/openai/list-models.md
// https://platform.minimax.io/docs/api-reference/models/openai/list-models
// https://platform.minimax.io/docs/api-reference/responses-create.md
// https://platform.minimax.io/docs/api-reference/text-chat-anthropic.md
// https://platform.minimax.io/docs/api-reference/errorcode
const (
	minimaxOrigin   = "https://api.minimax.cn"
	minimaxOpenAI   = minimaxOrigin + "/v1"
	minimaxMessages = minimaxOrigin + "/anthropic"
	minimaxModel    = "MiniMax-M3.1-Flash"
)

var minimax = Definition{
	ID: "minimax-cn", Name: "MiniMax", Group: groupVendor,
	KeysURL: "https://platform.minimax.cn/user-center/basic-information/interface-key",
	Regions: []Region{
		{Name: "China", Endpoints: compatibleEndpoints(minimaxOpenAI, minimaxMessages), KeysURL: "https://platform.minimax.cn/user-center/basic-information/interface-key", catalogURL: minimaxOpenAI + "/models"},
		{Name: "Global", report: &reportSource{vendor: "minimax", product: "m-plan", region: "global"}, Endpoints: compatibleEndpoints("https://api.minimax.io/v1", "https://api.minimax.io/anthropic"), KeysURL: "https://platform.minimax.io/user-center/basic-information/interface-key", catalogURL: "https://api.minimax.io/v1/models", catalogID: "minimax"},
	},
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_MINIMAX",
	ModelCatalog:  true, CatalogURL: minimaxOpenAI + "/models", CatalogAuth: "bearer",
	endpoints: map[string]string{"openai-chat": minimaxOpenAI, "openai-responses": minimaxOpenAI, "anthropic": minimaxMessages},
	failures: []failureRule{
		{baseCode: 1004, class: FailureKeyInvalid},
		{baseCode: 2049, class: FailureKeyInvalid},
		{baseCode: 2057, class: FailureKeyInvalid},
		{baseCode: 1008, class: FailureBalanceExhausted},
		{baseCode: 2053, class: FailureBalanceExhausted},
		{baseCode: 2067, class: FailureBalanceExhausted},
		{baseCode: 1002, class: FailureRateLimited},
		{baseCode: 1041, class: FailureRateLimited},
		{baseCode: 1045, class: FailureRateLimited},
		{baseCode: 2045, class: FailureRateLimited},
		{baseCode: 2046, class: FailureRateLimited},
		{baseCode: 2047, class: FailureRateLimited},
		{baseCode: 2056, class: FailureRateLimited},
		{baseCode: 2062, class: FailureRateLimited},
		{baseCode: 1039, class: FailureContextTooLong},
		{baseCode: 1026, class: FailureContentRefused},
		{baseCode: 1027, class: FailureContentRefused},
		{baseCode: 1046, class: FailureContentRefused},
		{baseCode: 2022, class: FailureModelNotFound},
		{baseCode: 2061, class: FailureModelNotFound},
		{baseCode: 2064, class: FailureOverloaded},
	},
	behavior: &Behavior{
		RewriteRequest: minimaxRewriteRequest,
	},
	Deployments: []Deployment{
		suggested("minimax", minimaxModel, "MiniMax M3.1 Flash", "openai-chat", minimaxOpenAI),
		suggested("minimax", minimaxModel, "MiniMax M3.1 Flash", "openai-responses", minimaxOpenAI),
		suggested("minimax", minimaxModel, "MiniMax M3.1 Flash", "anthropic", minimaxMessages),
	},
}

func minimaxIsThinkingOnly(m string) bool {
	return strings.HasPrefix(m, "minimax-m2") || strings.HasPrefix(m, "minimax-m3.1-flash")
}

func minimaxIsM2Series(m string) bool {
	return strings.HasPrefix(m, "minimax-m2")
}

func minimaxRewriteRequest(protocol, upstreamModel string, body map[string]any) ([]string, error) {
	if protocol != "openai-chat" || body == nil {
		return nil, nil
	}
	pr, reqErr := inspectReasoning(body)
	if reqErr != nil {
		return nil, reqErr
	}
	var warnings []string
	m := normalizedModelName(upstreamModel)

	if pr.disableRequested {
		if minimaxIsThinkingOnly(m) {
			return nil, cannotDisableThinkingErr(pr)
		}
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

	if pr.hasBudget {
		warnings = appendWarn(warnings, strippedBudgetNote)
	}
	splitAdded := false
	if existing, ok := body["reasoning_split"].(bool); !ok || !existing {
		body["reasoning_split"] = true
		splitAdded = true
	}
	cleaned := false
	for _, k := range []string{"reasoning", "enable_thinking", "thinking_budget"} {
		if body[k] != nil {
			delete(body, k)
			cleaned = true
		}
	}
	if tm, ok := body["thinking"].(map[string]any); ok && tm["budget_tokens"] != nil {
		delete(tm, "budget_tokens")
		cleaned = true
	}

	if minimaxIsM2Series(m) {
		if body["reasoning_effort"] != nil {
			delete(body, "reasoning_effort")
			warnings = appendWarn(warnings, "enabled reasoning_split=true and stripped unsupported reasoning_effort")
			return warnings, nil
		}
	} else if pr.hasEffort {
		mapped := pr.effort
		if mapped == "minimal" {
			mapped = "low"
		}
		if body["reasoning_effort"] != mapped {
			body["reasoning_effort"] = mapped
			warnings = appendWarn(warnings, fmt.Sprintf("enabled reasoning_split=true and rewrote reasoning_effort=%s to %s", pr.effort, mapped))
			return warnings, nil
		}
	}

	if splitAdded || cleaned {
		warnings = appendWarn(warnings, "enabled reasoning_split=true for separated reasoning_details output")
	}
	return warnings, nil
}
