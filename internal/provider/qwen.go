package provider

import (
	"fmt"
	"strings"
)

// https://www.alibabacloud.com/help/en/model-studio/compatibility-of-openai-with-dashscope
// https://help.aliyun.com/zh/model-studio/error-code
// https://www.alibabacloud.com/help/en/model-studio/deep-thinking
const (
	qwenBeijing   = "https://{workspace}.cn-beijing.maas.aliyuncs.com"
	qwenSingapore = "https://{workspace}.ap-southeast-1.maas.aliyuncs.com"
	qwenChatPath  = "/compatible-mode/v1"
	// https://help.aliyun.com/zh/model-studio/anthropic-api-messages
	qwenMessagesPath   = "/apps/anthropic"
	qwenPublicCN       = "https://dashscope.aliyuncs.com"
	qwenPublicIntl     = "https://dashscope-intl.aliyuncs.com"
	qwenCodingPlanCN   = "https://coding.dashscope.aliyuncs.com"
	qwenCodingPlanIntl = "https://coding-intl.dashscope.aliyuncs.com"
)

var qwen = Definition{
	ID: "qwen", Name: "Alibaba Cloud Model Studio",
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_QWEN",
	// Official directory: https://help.aliyun.com/zh/model-studio/list-models
	// GET https://{WorkspaceId}.<region>.maas.aliyuncs.com/api/v1/models,
	// Bearer auth, paginated with page_no/page_size and output.total.
	ModelCatalog: true,
	CatalogURL:   "https://{workspace}.cn-beijing.maas.aliyuncs.com/api/v1/models",
	CatalogAuth:  "bearer",
	directory:    qwenDirectory{},
	priceLists:   []priceList{{catalogID: "alibaba"}, {catalogID: "alibaba-cn", origin: qwenBeijing}},
	endpoints:    chatMessagesEndpoints(qwenBeijing+qwenChatPath, qwenBeijing+qwenMessagesPath),
	failures: []failureRule{
		{status: 503, code: "ServiceUnavailable", class: FailureOverloaded},
		{status: 503, code: "service_unavailable", class: FailureOverloaded},
		{code: "Arrearage", class: FailureBalanceExhausted},
		{code: "AllocationQuota.FreeTierOnly", class: FailureBalanceExhausted},
		{code: "InvalidApiKey", class: FailureKeyInvalid},
		{code: "ModelNotFound", class: FailureModelNotFound},
		{code: "DataInspectionFailed", class: FailureContentRefused},
		{code: "data_inspection_failed", class: FailureContentRefused},
		{status: 400, phrase: PhrasePromptTooLong, class: FailureContextTooLong},
	},
	behavior: &Behavior{
		RewriteRequest: qwenRewriteRequest,
	},
	Regions: []Region{
		{Name: "Bailian China", Endpoints: chatMessagesEndpoints(qwenPublicCN+qwenChatPath, qwenPublicCN+qwenMessagesPath), catalogURL: qwenPublicCN + qwenChatPath + "/models", catalogID: "alibaba-cn"},
		{Name: "Bailian Global", Endpoints: chatMessagesEndpoints(qwenPublicIntl+qwenChatPath, qwenPublicIntl+qwenMessagesPath), catalogURL: qwenPublicIntl + qwenChatPath + "/models", catalogID: "alibaba"},
		{Name: "Coding Plan China", DefaultBillingMode: "subscription_quota", SubscriptionTerms: "https://help.aliyun.com/zh/model-studio/coding-plan-faq", Restricted: true, Endpoints: chatMessagesEndpoints(qwenCodingPlanCN+"/v1", qwenCodingPlanCN+qwenMessagesPath), catalogID: "alibaba-coding-plan-cn"},
		{Name: "Coding Plan Global", DefaultBillingMode: "subscription_quota", SubscriptionTerms: "https://help.aliyun.com/zh/model-studio/coding-plan-faq", Restricted: true, Endpoints: chatMessagesEndpoints(qwenCodingPlanIntl+"/v1", qwenCodingPlanIntl+qwenMessagesPath), catalogID: "alibaba-coding-plan"},
	},
	Deployments: []Deployment{
		suggested("qwen", "qwen-plus", "Qwen Plus \u00b7 Beijing", "openai-chat", qwenBeijing+qwenChatPath),
		suggested("qwen", "qwen-plus", "Qwen Plus \u00b7 Singapore", "openai-chat", qwenSingapore+qwenChatPath),
		suggested("qwen", "qwen-plus", "Qwen Plus \u00b7 Beijing", "anthropic", qwenBeijing+qwenMessagesPath),
		suggested("qwen", "qwen-plus", "Qwen Plus \u00b7 Singapore", "anthropic", qwenSingapore+qwenMessagesPath),
	},
}

func qwenUsesMaxCompletionTokens(m string) bool {
	return strings.HasPrefix(m, "qwen3.5") ||
		strings.HasPrefix(m, "qwen3.6") ||
		strings.HasPrefix(m, "qwen3.7") ||
		strings.HasPrefix(m, "qwen3.8") ||
		strings.HasPrefix(m, "qwen4")
}

func qwenSupportsNativeEffort(m string) bool {
	return strings.HasPrefix(m, "qwen3.8") || strings.HasPrefix(m, "qwen4")
}

func qwenIsThinkingOnly(m string) bool {
	return strings.HasPrefix(m, "qwq") ||
		strings.Contains(m, "-thinking") ||
		strings.HasPrefix(m, "qwen3.8-2.4t-a95b") ||
		strings.HasPrefix(m, "qwen3.7-max-preview")
}

func qwenEffortBudget(effort string) int {
	switch effort {
	case "minimal":
		return 1024
	case "low":
		return 2048
	case "medium":
		return 4096
	case "high":
		return 8192
	default:
		return 16384
	}
}

func qwenMapNativeEffort(effort string) string {
	switch effort {
	case "minimal", "low":
		return "low"
	case "xhigh", "max":
		return "xhigh"
	default:
		return "high"
	}
}

func qwenRewriteRequest(protocol, upstreamModel string, body map[string]any) ([]string, error) {
	if protocol != "openai-chat" || body == nil {
		return nil, nil
	}
	var warnings []string
	m := normalizedModelName(upstreamModel)

	// 1. Token limit normalization: setting both max_tokens and max_completion_tokens is rejected upstream.
	hasMaxTokens := body["max_tokens"] != nil
	hasMaxComp := body["max_completion_tokens"] != nil
	if hasMaxTokens && hasMaxComp {
		return nil, &RequestError{
			Code:    "conflicting_token_limits",
			Param:   "max_completion_tokens",
			Message: "specify only one of max_tokens or max_completion_tokens",
		}
	}
	if qwenUsesMaxCompletionTokens(m) {
		if hasMaxTokens {
			body["max_completion_tokens"] = body["max_tokens"]
			delete(body, "max_tokens")
			warnings = appendWarn(warnings, "renamed max_tokens to max_completion_tokens")
		}
	} else if hasMaxComp {
		body["max_tokens"] = body["max_completion_tokens"]
		delete(body, "max_completion_tokens")
		warnings = appendWarn(warnings, "renamed max_completion_tokens to max_tokens")
	}

	// 2. Reasoning control translation.
	pr, reqErr := inspectReasoning(body)
	if reqErr != nil {
		return nil, reqErr
	}
	if pr.disableRequested {
		if qwenIsThinkingOnly(m) {
			return nil, cannotDisableThinkingErr(pr)
		}
		changed := !pr.hasEnableBool || pr.enableBool
		body["enable_thinking"] = false
		for _, k := range []string{"reasoning_effort", "reasoning", "thinking", "thinking_budget"} {
			if body[k] != nil {
				delete(body, k)
				changed = true
			}
		}
		if changed {
			warnings = appendWarn(warnings, "rewrote reasoning controls to enable_thinking=false")
		}
		return warnings, nil
	}
	if !pr.enableRequested {
		return warnings, nil
	}

	enChanged := !pr.hasEnableBool || !pr.enableBool
	body["enable_thinking"] = true
	strippedForeign := false
	for _, k := range []string{"reasoning", "thinking"} {
		if body[k] != nil {
			delete(body, k)
			strippedForeign = true
		}
	}

	if pr.hasBudget {
		budgetChanged := pr.budgetSource != "thinking_budget"
		body["thinking_budget"] = pr.budget
		if body["reasoning_effort"] != nil {
			delete(body, "reasoning_effort")
			budgetChanged = true
		}
		if enChanged || budgetChanged || strippedForeign {
			warnings = appendWarn(warnings, fmt.Sprintf("rewrote reasoning controls to enable_thinking=true, thinking_budget=%d", pr.budget))
		}
		return warnings, nil
	}

	if pr.hasEffort {
		if qwenSupportsNativeEffort(m) {
			mapped := qwenMapNativeEffort(pr.effort)
			effChanged := body["reasoning_effort"] != mapped
			body["reasoning_effort"] = mapped
			if enChanged || effChanged || strippedForeign {
				warnings = appendWarn(warnings, fmt.Sprintf("rewrote reasoning_effort=%s to enable_thinking=true, reasoning_effort=%s", pr.effort, mapped))
			}
			return warnings, nil
		}
		budget := qwenEffortBudget(pr.effort)
		delete(body, "reasoning_effort")
		limitVal, hasLimit := positiveInt(body["max_tokens"])
		if !hasLimit {
			limitVal, hasLimit = positiveInt(body["max_completion_tokens"])
		}
		if !hasLimit || limitVal > budget {
			body["thinking_budget"] = budget
			warnings = appendWarn(warnings, fmt.Sprintf("rewrote reasoning_effort=%s to enable_thinking=true, thinking_budget=%d", pr.effort, budget))
		} else {
			warnings = appendWarn(warnings, fmt.Sprintf("rewrote reasoning_effort=%s to enable_thinking=true (omitted thinking_budget=%d >= token limit %d)", pr.effort, budget, limitVal))
		}
		return warnings, nil
	}

	if enChanged || strippedForeign {
		warnings = appendWarn(warnings, "rewrote reasoning controls to enable_thinking=true")
	}
	return warnings, nil
}
