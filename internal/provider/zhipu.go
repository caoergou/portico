package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Official docs, read 2026-12-05 and 2026-12-18:
// https://docs.bigmodel.cn/cn/api/introduction
// https://docs.bigmodel.cn/cn/faq/api-code
// https://docs.bigmodel.cn/cn/guide/capabilities/thinking
// https://docs.bigmodel.cn/cn/guide/models/text/glm-5.3
// https://docs.bigmodel.cn/cn/guide/develop/claude/introduction
// https://docs.bigmodel.cn/cn/guide/develop/responses/introduction.md
// https://docs.bigmodel.cn/cn/coding-plan/notice/api-key-management
// https://docs.bigmodel.cn/cn/coding-plan/tool/others
var zhipu = func() Definition {
	const origin = "https://open.bigmodel.cn"
	const base = origin + "/api/paas/v4"
	const messages = origin + "/api/anthropic"
	const keys = "https://bigmodel.cn/usercenter/proj-mgmt/apikeys"
	return Definition{
		ID: "zhipuai", Name: "Zhipu AI", Group: groupVendor,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_ZHIPU",
		KeysURL:       keys,
		// OpenAI-compatible directory per region; verified against the
		// cc-switch PR #7330 field capture (third-party evidence):
		// standard /api/paas/v4/models and coding /api/coding/paas/v4/models
		// both answer {"data":[{"id":...}]} with Bearer auth.
		ModelCatalog: true,
		CatalogURL:   base + "/models",
		CatalogAuth:  "bearer",
		endpoints:    zhipuEndpoints(base, messages),
		failures: []failureRule{
			{code: "1001", class: FailureKeyInvalid},
			{code: "1002", class: FailureKeyInvalid},
			{code: "1003", class: FailureKeyInvalid},
			{code: "1004", class: FailureKeyInvalid},
			{code: "1113", class: FailureBalanceExhausted},
			{code: "1211", class: FailureModelNotFound},
			{code: "1261", class: FailureContextTooLong},
			{code: "1301", class: FailureContentRefused},
			{code: "1302", class: FailureRateLimited},
			{code: "1303", class: FailureRateLimited},
			{code: "1305", class: FailureOverloaded},
		},
		behavior: &Behavior{
			RewriteRequest:       zhipuRewriteRequest,
			NormalizeStreamFrame: zhipuNormalizeFinishReason,
			DetectStatus200Error: zhipuNormalizeFinishReason,
		},
		Regions: []Region{
			{Name: "Standard", Endpoints: zhipuEndpoints(base, messages), KeysURL: keys, catalogURL: base + "/models", catalogID: "zhipuai"},
			{Name: "Coding Plan", DefaultBillingMode: "subscription_quota", SubscriptionTerms: "https://docs.bigmodel.cn/cn/coding-plan/usage-notes", Restricted: true, Endpoints: zhipuEndpoints(origin+"/api/coding/paas/v4", messages), KeysURL: "https://bigmodel.cn/apikey/coding-plan-per", catalogURL: origin + "/api/coding/paas/v4/models", catalogID: "zhipuai-coding-plan"},
		},
		Deployments: []Deployment{
			suggested("zhipu", "glm-5.3", "GLM 5.3", "openai-chat", base),
			suggested("zhipu", "glm-5.3", "GLM 5.3", "anthropic", messages),
			suggested("zhipu", "glm-5.3", "GLM 5.3", "openai-responses", origin+"/api/v1"),
		},
	}
}()

func zhipuEndpoints(chat, messages string) map[string]string {
	return map[string]string{"openai-chat": chat, "openai-responses": "https://open.bigmodel.cn/api/v1", "anthropic": messages}
}

func zhipuIsAlwaysThinking(m string) bool {
	return strings.HasPrefix(m, "glm-5.3") ||
		strings.HasPrefix(m, "glm-5.4") ||
		strings.HasPrefix(m, "glm-z1")
}

func zhipuIsGLM52(m string) bool {
	return strings.HasPrefix(m, "glm-5.2")
}

func zhipuRewriteRequest(protocol, upstreamModel string, body map[string]any) ([]string, error) {
	if protocol != "openai-chat" || body == nil {
		return nil, nil
	}
	pr, reqErr := inspectReasoning(body)
	if reqErr != nil {
		return nil, reqErr
	}
	var warnings []string
	m := normalizedModelName(upstreamModel)

	cleanExtra := func() bool {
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
		return changed
	}

	if pr.disableRequested {
		if zhipuIsAlwaysThinking(m) {
			return nil, cannotDisableThinkingErr(pr)
		}
		changed := cleanExtra()
		if body["reasoning_effort"] != nil {
			delete(body, "reasoning_effort")
			changed = true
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

	changed := cleanExtra()
	if zhipuIsAlwaysThinking(m) {
		if setThinkingType(body, "enabled") {
			changed = true
		}
		if pr.hasEffort {
			mapped := mapEffortToLowHighMax(pr.effort)
			if body["reasoning_effort"] != mapped {
				body["reasoning_effort"] = mapped
				changed = true
			}
			if changed {
				warnings = appendWarn(warnings, fmt.Sprintf("rewrote reasoning_effort=%s to thinking.type=enabled, reasoning_effort=%s", pr.effort, mapped))
			}
			if pr.hasBudget {
				warnings = appendWarn(warnings, strippedBudgetNote)
			}
		} else if changed {
			warnings = appendWarn(warnings, "rewrote reasoning controls to thinking.type=enabled")
		}
		return warnings, nil
	}

	if zhipuIsGLM52(m) {
		if pr.hasEffort && pr.effort == "minimal" {
			delete(body, "reasoning_effort")
			setThinkingType(body, "disabled")
			warnings = appendWarn(warnings, "rewrote reasoning_effort=minimal to thinking.type=disabled")
			return warnings, nil
		}
		if setThinkingType(body, "enabled") {
			changed = true
		}
		if pr.hasEffort {
			mapped := "high"
			if pr.effort == "xhigh" || pr.effort == "max" {
				mapped = "max"
			}
			if body["reasoning_effort"] != mapped {
				body["reasoning_effort"] = mapped
				changed = true
			}
			if changed {
				warnings = appendWarn(warnings, fmt.Sprintf("rewrote reasoning_effort=%s to thinking.type=enabled, reasoning_effort=%s", pr.effort, mapped))
			}
			if pr.hasBudget {
				warnings = appendWarn(warnings, strippedBudgetNote)
			}
		} else if changed {
			warnings = appendWarn(warnings, "rewrote reasoning controls to thinking.type=enabled")
		}
		return warnings, nil
	}

	// Other hybrid GLM models (glm-4.5, glm-4.6, glm-4.7, glm-5, glm-5.1, glm-5-turbo): binary thinking toggle.
	if body["reasoning_effort"] != nil {
		delete(body, "reasoning_effort")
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

func zhipuNormalizeFinishReason(protocol, _ string, raw []byte) ([]byte, *EmbeddedError) {
	if protocol != "openai-chat" || len(raw) == 0 {
		return raw, nil
	}
	rawStr := string(raw)
	if !strings.Contains(rawStr, `"finish_reason"`) {
		return raw, nil
	}
	if !strings.Contains(rawStr, `"sensitive"`) &&
		!strings.Contains(rawStr, `"network_error"`) &&
		!strings.Contains(rawStr, `"model_context_window_exceeded"`) {
		return raw, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw, nil
	}
	choices, ok := payload["choices"].([]any)
	if !ok || len(choices) == 0 {
		return raw, nil
	}
	modified := false
	for _, rawC := range choices {
		c, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		fr, _ := c["finish_reason"].(string)
		switch fr {
		case "network_error":
			return raw, &EmbeddedError{
				Status: http.StatusBadGateway,
				Type:   "upstream_error",
				Code:   "network_error",
			}
		case "sensitive":
			c["finish_reason"] = "content_filter"
			modified = true
		case "model_context_window_exceeded":
			c["finish_reason"] = "length"
			modified = true
		}
	}
	if !modified {
		return raw, nil
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return raw, nil
	}
	return out, nil
}
