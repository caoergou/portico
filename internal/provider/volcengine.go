package provider

// Official docs, read 2026-12-05 and 2026-12-18:
// https://docs.volcengine.com/docs/ark/models-api?lang=zh
// https://www.volcengine.com/docs/82379/1554219
// https://docs.volcengine.com/docs/ark/agent-model-invocation-practice?lang=zh
// https://docs.volcengine.com/docs/ark/messages-api?lang=zh
// https://docs.volcengine.com/docs/ark/coding-plan-personal-ai-deepseek-harness?lang=zh
// https://docs.volcengine.com/docs/ark/coding-plan-personal-ai-other-tools?lang=zh
var volcengine = func() Definition {
	const origin = "https://ark.cn-beijing.volces.com"
	const base = origin + "/api/v3"
	const messages = origin + "/api/compatible"
	const keys = "https://ark.volcengine.com/region:cn-beijing/apikey"
	return Definition{
		ID: "volcengine", Name: "Volcengine Ark", Group: groupCloud,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_VOLCENGINE",
		KeysURL:       keys,
		ModelCatalog:  true, CatalogURL: base + "/models", CatalogAuth: "bearer",
		endpoints: compatibleEndpoints(base, messages),
		failures: []failureRule{
			{code: "AccountOverdueError", class: FailureBalanceExhausted},
			{code: "InvalidEndpointOrModel.NotFound", class: FailureModelNotFound},
			{code: "SensitiveContentDetected", class: FailureContentRefused},
		},
		behavior: &Behavior{
			RewriteRequest: volcengineRewriteRequest,
		},
		Regions: []Region{
			{Name: "China", Endpoints: compatibleEndpoints(base, messages), KeysURL: keys, catalogURL: base + "/models"},
			{Name: "Coding Plan", DefaultBillingMode: "subscription_quota", SubscriptionTerms: "https://docs.volcengine.com/docs/ark/subscription-package-service-terms-conditions", Restricted: true, Endpoints: compatibleEndpoints(origin+"/api/coding/v3", ""), KeysURL: keys, catalogID: "volcengine-coding-plan"},
		},
		Deployments: []Deployment{
			suggested("volcengine", "doubao-seed-2-1-pro-260915", "Doubao Seed 2.1 Pro", "openai-chat", base),
			suggested("volcengine", "doubao-seed-2-1-pro-260915", "Doubao Seed 2.1 Pro", "anthropic", messages),
			suggested("volcengine", "doubao-seed-2-1-pro-260915", "Doubao Seed 2.1 Pro", "openai-responses", base),
		},
	}
}()

func volcengineRewriteRequest(protocol, _ string, body map[string]any) ([]string, error) {
	if body == nil {
		return nil, nil
	}
	var warnings []string

	if protocol == "openai-chat" {
		pr, reqErr := inspectReasoning(body)
		if reqErr != nil {
			return nil, reqErr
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
		} else if pr.enableRequested {
			changed := false
			for _, k := range []string{"reasoning", "enable_thinking", "thinking_budget"} {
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
		}
		return warnings, nil
	}

	if protocol != "openai-responses" {
		return nil, nil
	}

	if rawTC, ok := body["tool_choice"]; ok && rawTC != nil {
		if tcStr, isStr := rawTC.(string); isStr && tcStr == "auto" {
			delete(body, "tool_choice")
			warnings = appendWarn(warnings, "stripped redundant tool_choice=auto on Responses endpoint")
		} else {
			return nil, &RequestError{
				Code:    "unsupported_parameter",
				Param:   "tool_choice",
				Message: "non-default tool_choice is not supported on this Responses endpoint",
			}
		}
	}

	if rawPTC, ok := body["parallel_tool_calls"]; ok && rawPTC != nil {
		delete(body, "parallel_tool_calls")
		warnings = appendWarn(warnings, "stripped unsupported parallel_tool_calls on Responses endpoint")
	}

	return warnings, nil
}
