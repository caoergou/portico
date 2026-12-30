package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
)

// https://api-docs.deepseek.com/
// https://api-docs.deepseek.com/guides/thinking_mode/
const deepseekBase = "https://api.deepseek.com"

var deepseek = Definition{
	ID: "deepseek", Name: "DeepSeek",
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_DEEPSEEK",
	ModelCatalog:  true, CatalogURL: deepseekBase + "/models", CatalogAuth: "bearer",
	balance:   &accountBalance{host: "api.deepseek.com", check: deepseekBalance},
	endpoints: map[string]string{"openai-responses": deepseekBase, "anthropic": deepseekBase + "/anthropic", "openai-chat": deepseekBase},
	behavior: &Behavior{
		RewriteRequest: deepseekRewriteRequest,
		ReasoningHistory: &ReasoningHistoryRule{
			RequireOnToolCalls:     deepseekRequireReasoningHistory,
			DisableThinkingForTurn: deepseekDisableThinkingForTurn,
		},
	},
	Deployments: []Deployment{
		suggested("deepseek", "deepseek-flash", "DeepSeek Flash", "openai-responses", deepseekBase),
		suggested("deepseek", "deepseek-flash", "DeepSeek Flash", "anthropic", deepseekBase+"/anthropic"),
		suggested("deepseek", "deepseek-flash", "DeepSeek Flash", "openai-chat", deepseekBase),
		suggested("deepseek", "deepseek-v4-pro", "DeepSeek V4 Pro", "openai-responses", deepseekBase),
		suggested("deepseek", "deepseek-v4-pro", "DeepSeek V4 Pro", "anthropic", deepseekBase+"/anthropic"),
	},
}

func deepseekIsDedicatedReasoner(m string) bool {
	return strings.HasPrefix(m, "deepseek-reasoner") ||
		strings.HasPrefix(m, "deepseek-r1") ||
		strings.Contains(m, "-speciale")
}

func deepseekIsV4Hybrid(m string) bool {
	return strings.HasPrefix(m, "deepseek-flash") || strings.HasPrefix(m, "deepseek-v4")
}

func deepseekRewriteRequest(protocol, upstreamModel string, body map[string]any) ([]string, error) {
	if protocol != "openai-chat" || body == nil {
		return nil, nil
	}
	pr, reqErr := inspectReasoning(body)
	if reqErr != nil {
		return nil, reqErr
	}
	var warnings []string
	m := normalizedModelName(upstreamModel)

	if deepseekIsDedicatedReasoner(m) {
		if pr.disableRequested {
			return nil, cannotDisableThinkingErr(pr)
		}
		var stripped []string
		for _, k := range []string{"reasoning_effort", "reasoning", "thinking", "enable_thinking", "thinking_budget"} {
			if body[k] != nil {
				delete(body, k)
				stripped = append(stripped, k)
			}
		}
		if len(stripped) > 0 {
			warnings = appendWarn(warnings, fmt.Sprintf("stripped unsupported %s (model always thinks without effort or token budget controls)", strings.Join(stripped, ", ")))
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
	hadBudget := pr.hasBudget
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

	if deepseekIsV4Hybrid(m) && pr.hasEffort {
		mapped := mapEffortToLowHighMax(pr.effort)
		if body["reasoning_effort"] != mapped {
			body["reasoning_effort"] = mapped
			changed = true
		}
		if changed {
			warnings = appendWarn(warnings, fmt.Sprintf("rewrote reasoning_effort=%s to thinking.type=enabled, reasoning_effort=%s", pr.effort, mapped))
		}
	} else {
		if body["reasoning_effort"] != nil {
			delete(body, "reasoning_effort")
			changed = true
		}
		if changed {
			warnings = appendWarn(warnings, "rewrote reasoning controls to thinking.type=enabled")
		}
	}
	if hadBudget {
		warnings = appendWarn(warnings, strippedBudgetNote)
	}
	return warnings, nil
}

func deepseekRequireReasoningHistory(protocol, upstreamModel string, body map[string]any) bool {
	if protocol != "openai-chat" {
		return false
	}
	m := normalizedModelName(upstreamModel)
	if deepseekIsDedicatedReasoner(m) {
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
	return deepseekIsV4Hybrid(m)
}

func deepseekDisableThinkingForTurn(protocol, upstreamModel string, body map[string]any) (string, bool) {
	if protocol != "openai-chat" || body == nil {
		return "", false
	}
	m := normalizedModelName(upstreamModel)
	if deepseekIsDedicatedReasoner(m) {
		return "", false
	}
	delete(body, "reasoning_effort")
	body["thinking"] = map[string]any{"type": "disabled"}
	return "disabled thinking because prior assistant reasoning_content could not be restored", true
}

func deepseekBalance(ctx context.Context, channel *manifest.Manifest, do Transport, result BalanceResult) BalanceResult {

	secret := channel.Secret("api_key")
	if secret == "" {
		result.Reason = "The channel credential is not configured."
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.deepseek.com/user/balance", nil)
	if err != nil {
		result.Reason = "Could not prepare the balance request."
		return result
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	request.Header.Set("Accept", "application/json")
	resp, err := do(channel, request)
	if err != nil {
		result.Reason = "Could not reach the provider balance API."
		return result
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		result.Reason = "The provider did not return account balance data."
		return result
	}
	var payload struct {
		Available *bool `json:"is_available"`
		Entries   []struct {
			Currency string `json:"currency"`
			Total    string `json:"total_balance"`
		} `json:"balance_infos"`
	}
	const limit = 16 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &payload) != nil || payload.Available == nil || len(payload.Entries) == 0 {
		result.Reason = "The provider returned incomplete balance data."
		return result
	}
	entries := make([]BalanceEntry, 0, len(payload.Entries))
	for _, entry := range payload.Entries {
		if (entry.Currency != "CNY" && entry.Currency != "USD") || !decimalBalance.MatchString(entry.Total) {
			result.Reason = "The provider returned an invalid balance value."
			return result
		}
		entries = append(entries, BalanceEntry{Currency: entry.Currency, Balance: entry.Total})
	}
	result.Status, result.Available, result.Balances = "known", payload.Available, entries
	return result
}

var decimalBalance = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
