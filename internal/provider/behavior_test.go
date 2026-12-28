package provider

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func mustBehavior(t *testing.T, id string) *Behavior {
	t.Helper()
	b := ResolveBehavior(id, "")
	if b == nil {
		t.Fatalf("expected non-nil Behavior for supplier %q", id)
	}
	return b
}

func assertNoSupplierLeak(t *testing.T, texts ...string) {
	t.Helper()
	forbidden := []string{"deepseek", "moonshot", "kimi", "zhipu", "bigmodel", "qwen", "alibaba", "dashscope", "minimax", "volcengine", "doubao"}
	for _, txt := range texts {
		lower := strings.ToLower(txt)
		for _, word := range forbidden {
			if strings.Contains(lower, word) {
				t.Errorf("warning/error %q leaks supplier brand %q", txt, word)
			}
		}
	}
}

func TestResolveBehaviorByIDAndOfficialURL(t *testing.T) {
	for _, tc := range []struct {
		id, url, wantID string
	}{
		{"openai", "", "openai"},
		{"", "https://api.openai.com/v1", "openai"},
		{"deepseek", "http://127.0.0.1:12345/v1", "deepseek"},
		{"", "https://api.deepseek.com", "deepseek"},
		{"moonshotai-cn", "", "moonshotai-cn"},
		{"", "https://api.moonshot.ai/v1", "moonshotai-cn"},
		{"zhipuai", "", "zhipuai"},
		{"", "https://open.bigmodel.cn/api/paas/v4", "zhipuai"},
		{"qwen", "", "qwen"},
		{"", "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "qwen"},
		{"minimax-cn", "", "minimax-cn"},
		{"", "https://api.minimax.io/v1", "minimax-cn"},
		{"volcengine", "", "volcengine"},
		{"", "https://ark.cn-beijing.volces.com/api/v3", "volcengine"},
	} {
		if got := ResolveSupplierID(tc.id, tc.url); got != tc.wantID {
			t.Errorf("ResolveSupplierID(%q, %q) = %q, want %q", tc.id, tc.url, got, tc.wantID)
		}
		if ResolveBehavior(tc.id, tc.url) == nil {
			t.Errorf("ResolveBehavior(%q, %q) = nil, want behavior", tc.id, tc.url)
		}
	}
	for _, url := range []string{"https://relay.example.com/v1", "https://demo.openai.azure.com/openai/v1"} {
		if ResolveBehavior("openai", url) != nil {
			t.Errorf("openai rules must not apply at %s", url)
		}
	}
	if ResolveBehavior("custom-relay", "https://relay.example.com/v1") != nil {
		t.Fatal("expected nil Behavior for unknown custom relay")
	}
}

func TestOpenAIBehaviorRenamesMaxTokensOnChatOnly(t *testing.T) {
	b := mustBehavior(t, "openai")
	body := map[string]any{"max_tokens": 64}
	warns, err := b.RewriteRequest("openai-chat", "gpt-6.1-sol", body)
	if err != nil || len(warns) != 1 || body["max_completion_tokens"] != 64 || body["max_tokens"] != nil {
		t.Fatalf("chat: body=%v warns=%v err=%v", body, warns, err)
	}
	if warns, err = b.RewriteRequest("openai-chat", "gpt-6.1-sol", body); err != nil || len(warns) != 0 || body["max_completion_tokens"] != 64 {
		t.Fatalf("second pass: body=%v warns=%v err=%v", body, warns, err)
	}
	responses := map[string]any{"max_output_tokens": 64}
	if warns, err = b.RewriteRequest("openai-responses", "gpt-6.1-sol", responses); err != nil || len(warns) != 0 || responses["max_output_tokens"] != 64 {
		t.Fatalf("responses: body=%v warns=%v err=%v", responses, warns, err)
	}
}

func TestQwenBehaviorRewritesReasoningAndMaxTokens(t *testing.T) {
	b := mustBehavior(t, "qwen")

	// 1. Classic qwen-plus: reasoning_effort -> enable_thinking + thinking_budget, max_completion_tokens -> max_tokens.
	body := map[string]any{
		"model":                 "qwen-plus",
		"reasoning_effort":      "medium",
		"max_completion_tokens": float64(8192),
	}
	warns, err := b.RewriteRequest("openai-chat", "qwen-plus", body)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if body["enable_thinking"] != true || body["thinking_budget"] != 4096 || body["reasoning_effort"] != nil {
		t.Fatalf("qwen-plus reasoning rewrite mismatch: %#v", body)
	}
	if body["max_tokens"] != float64(8192) || body["max_completion_tokens"] != nil {
		t.Fatalf("qwen-plus max_tokens rename mismatch: %#v", body)
	}
	if len(warns) < 2 {
		t.Fatalf("expected visible warnings for both rewrites, got %v", warns)
	}
	assertNoSupplierLeak(t, warns...)

	// Idempotency: second pass yields no additional warnings.
	warns2, err := b.RewriteRequest("openai-chat", "qwen-plus", body)
	if err != nil || len(warns2) != 0 {
		t.Fatalf("expected idempotent second pass, got warns=%v err=%v", warns2, err)
	}

	// 2. Modern qwen3.5-plus: max_tokens -> max_completion_tokens; reasoning_effort="none" -> enable_thinking=false.
	modern := map[string]any{
		"model":            "qwen3.5-plus",
		"reasoning_effort": "none",
		"max_tokens":       float64(1024),
	}
	warns, err = b.RewriteRequest("openai-chat", "qwen3.5-plus", modern)
	if err != nil {
		t.Fatalf("qwen3.5-plus unexpected err: %v", err)
	}
	if modern["enable_thinking"] != false || modern["reasoning_effort"] != nil {
		t.Fatalf("qwen3.5-plus disable thinking mismatch: %#v", modern)
	}
	if modern["max_completion_tokens"] != float64(1024) || modern["max_tokens"] != nil {
		t.Fatalf("qwen3.5-plus max_completion_tokens rename mismatch: %#v", modern)
	}
	assertNoSupplierLeak(t, warns...)

	// 3. Modern qwen4-max: reasoning_effort="medium" normalizes to "high" + enable_thinking=true without conflicting thinking_budget.
	qwen4 := map[string]any{"model": "qwen4-max", "reasoning_effort": "medium"}
	warns, err = b.RewriteRequest("openai-chat", "qwen4-max", qwen4)
	if err != nil || qwen4["enable_thinking"] != true || qwen4["reasoning_effort"] != "high" || qwen4["thinking_budget"] != nil || len(warns) == 0 {
		t.Fatalf("qwen4-max rewrite mismatch: body=%#v warns=%v err=%v", qwen4, warns, err)
	}
	assertNoSupplierLeak(t, warns...)

	// 4. Both max_tokens and max_completion_tokens set -> refused cleanly.
	conflict := map[string]any{"max_tokens": float64(100), "max_completion_tokens": float64(200)}
	_, err = b.RewriteRequest("openai-chat", "qwen-plus", conflict)
	var reqErr *RequestError
	if !errors.As(err, &reqErr) || reqErr.Param != "max_completion_tokens" {
		t.Fatalf("expected RequestError on conflicting token limits, got %v", err)
	}
	assertNoSupplierLeak(t, reqErr.Error())

	// 5. Thinking-only qwq-plus with reasoning_effort="none" -> refused cleanly.
	qwq := map[string]any{"reasoning_effort": "none"}
	_, err = b.RewriteRequest("openai-chat", "qwq-plus", qwq)
	if !errors.As(err, &reqErr) || reqErr.Param != "reasoning_effort" {
		t.Fatalf("expected RequestError disabling thinking on qwq-plus, got %v", err)
	}
	assertNoSupplierLeak(t, reqErr.Error())
}

func TestZhipuBehaviorRewritesThinkingAndNormalizesFinishReason(t *testing.T) {
	b := mustBehavior(t, "zhipuai")

	// 1. Always-thinking glm-5.3: normalizes effort to {low, high, max} + thinking.type=enabled; refuses "none".
	glm53 := map[string]any{"reasoning_effort": "medium"}
	warns, err := b.RewriteRequest("openai-chat", "glm-5.3", glm53)
	if err != nil {
		t.Fatalf("glm-5.3 unexpected err: %v", err)
	}
	th, _ := glm53["thinking"].(map[string]any)
	if th["type"] != "enabled" || glm53["reasoning_effort"] != "high" || len(warns) == 0 {
		t.Fatalf("glm-5.3 rewrite mismatch: %#v warns=%v", glm53, warns)
	}
	assertNoSupplierLeak(t, warns...)

	var reqErr *RequestError
	if _, err := b.RewriteRequest("openai-chat", "glm-5.3", map[string]any{"reasoning_effort": "none"}); !errors.As(err, &reqErr) {
		t.Fatalf("expected RequestError disabling thinking on glm-5.3, got %v", err)
	}

	// 2. Hybrid glm-4.7: translates reasoning_effort="high" -> thinking.type=enabled (deletes unsupported reasoning_effort), "none" -> disabled.
	glm47 := map[string]any{"reasoning_effort": "high"}
	warns, err = b.RewriteRequest("openai-chat", "glm-4.7", glm47)
	if err != nil || glm47["reasoning_effort"] != nil || glm47["thinking"].(map[string]any)["type"] != "enabled" || len(warns) == 0 {
		t.Fatalf("glm-4.7 enable mismatch: %#v warns=%v err=%v", glm47, warns, err)
	}
	glm47Off := map[string]any{"reasoning_effort": "none"}
	warns, err = b.RewriteRequest("openai-chat", "glm-4.7", glm47Off)
	if err != nil || glm47Off["reasoning_effort"] != nil || glm47Off["thinking"].(map[string]any)["type"] != "disabled" || len(warns) == 0 {
		t.Fatalf("glm-4.7 disable mismatch: %#v warns=%v err=%v", glm47Off, warns, err)
	}

	// 3. Stream frame & status-200 finish_reason normalization.
	norm, sErr := b.NormalizeStreamFrame("openai-chat", "glm-5.3", []byte(`{"id":"1","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"sensitive"}]}`))
	if sErr != nil || !strings.Contains(string(norm), `"finish_reason":"content_filter"`) {
		t.Fatalf("expected sensitive -> content_filter, got %s err=%v", norm, sErr)
	}
	_, sErr = b.NormalizeStreamFrame("openai-chat", "glm-5.3", []byte(`{"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"network_error"}]}`))
	if sErr == nil || sErr.Code != "network_error" {
		t.Fatalf("expected EmbeddedError on finish_reason=network_error, got %+v", sErr)
	}
	norm200, eErr := b.DetectStatus200Error("openai-chat", "glm-5.3", []byte(`{"id":"1","choices":[{"index":0,"finish_reason":"model_context_window_exceeded","message":{"role":"assistant","content":"hi"}}]}`))
	if eErr != nil || !strings.Contains(string(norm200), `"finish_reason":"length"`) {
		t.Fatalf("expected model_context_window_exceeded -> length, got %s err=%v", norm200, eErr)
	}
}

func TestMiniMaxBehaviorRewritesReasoningSplitAndDetectsBaseRespError(t *testing.T) {
	b := mustBehavior(t, "minimax-cn")

	// 1. MiniMax-M3.1-Flash: sets reasoning_split=true and maps minimal -> low; refuses none.
	m31 := map[string]any{"reasoning_effort": "minimal"}
	warns, err := b.RewriteRequest("openai-chat", "MiniMax-M3.1-Flash", m31)
	if err != nil || m31["reasoning_split"] != true || m31["reasoning_effort"] != "low" || len(warns) == 0 {
		t.Fatalf("MiniMax-M3.1-Flash rewrite mismatch: %#v warns=%v err=%v", m31, warns, err)
	}
	assertNoSupplierLeak(t, warns...)

	var reqErr *RequestError
	if _, err := b.RewriteRequest("openai-chat", "MiniMax-M3.1-Flash", map[string]any{"reasoning_effort": "none"}); !errors.As(err, &reqErr) {
		t.Fatalf("expected RequestError disabling thinking on MiniMax-M3.1-Flash, got %v", err)
	}

	// 2. MiniMax-M2.5: sets reasoning_split=true and strips unsupported reasoning_effort with warning.
	m25 := map[string]any{"reasoning_effort": "high"}
	warns, err = b.RewriteRequest("openai-chat", "MiniMax-M2.5", m25)
	if err != nil || m25["reasoning_split"] != true || m25["reasoning_effort"] != nil || len(warns) == 0 {
		t.Fatalf("MiniMax-M2.5 rewrite mismatch: %#v warns=%v err=%v", m25, warns, err)
	}

	// 3. DetectStatus200Error is intentionally nil on MiniMax so #338's unified
	// ProviderError + FailureClass pipeline is the single source of truth.
	if b.DetectStatus200Error != nil {
		t.Fatalf("expected nil DetectStatus200Error on MiniMax to avoid duplicating #338 pipeline")
	}
}

func TestDeepSeekBehaviorRewritesAndReasoningHistoryRule(t *testing.T) {
	b := mustBehavior(t, "deepseek")
	if b.ReasoningHistory == nil {
		t.Fatal("expected DeepSeek ReasoningHistory rule")
	}

	// 1. deepseek-reasoner refuses none, strips positive effort & budget with visible warning.
	var reqErr *RequestError
	if _, err := b.RewriteRequest("openai-chat", "deepseek-reasoner", map[string]any{"reasoning_effort": "none"}); !errors.As(err, &reqErr) {
		t.Fatalf("expected RequestError for reasoning_effort=none on deepseek-reasoner, got %v", err)
	}
	dsReasoner := map[string]any{"reasoning_effort": "high", "thinking_budget": 4096}
	warns, err := b.RewriteRequest("openai-chat", "deepseek-reasoner", dsReasoner)
	if err != nil || dsReasoner["reasoning_effort"] != nil || dsReasoner["thinking_budget"] != nil || len(warns) == 0 {
		t.Fatalf("deepseek-reasoner strip mismatch: %#v warns=%v err=%v", dsReasoner, warns, err)
	}
	assertNoSupplierLeak(t, warns...)

	// 2. deepseek-chat translates effort -> thinking.type=enabled/disabled.
	dsChat := map[string]any{"reasoning_effort": "medium"}
	warns, err = b.RewriteRequest("openai-chat", "deepseek-chat", dsChat)
	if err != nil || dsChat["reasoning_effort"] != nil || dsChat["thinking"].(map[string]any)["type"] != "enabled" || len(warns) == 0 {
		t.Fatalf("deepseek-chat rewrite mismatch: %#v warns=%v err=%v", dsChat, warns, err)
	}

	// 3. deepseek-v4-pro normalizes effort to {low, high, max} + thinking.type=enabled.
	dsV4 := map[string]any{"reasoning_effort": "xhigh"}
	warns, err = b.RewriteRequest("openai-chat", "deepseek-v4-pro", dsV4)
	if err != nil || dsV4["reasoning_effort"] != "max" || dsV4["thinking"].(map[string]any)["type"] != "enabled" || len(warns) == 0 {
		t.Fatalf("deepseek-v4-pro rewrite mismatch: %#v warns=%v err=%v", dsV4, warns, err)
	}

	// 4. ReasoningHistory: deepseek-reasoner requires and cannot disable; deepseek-chat can disable for turn.
	if !b.ReasoningHistory.RequireOnToolCalls("openai-chat", "deepseek-reasoner", map[string]any{}) {
		t.Fatal("deepseek-reasoner must require reasoning_content on tool calls")
	}
	if _, ok := b.ReasoningHistory.DisableThinkingForTurn("openai-chat", "deepseek-reasoner", map[string]any{}); ok {
		t.Fatal("deepseek-reasoner must not allow disabling thinking")
	}
	hybrid := map[string]any{"thinking": map[string]any{"type": "enabled"}}
	if !b.ReasoningHistory.RequireOnToolCalls("openai-chat", "deepseek-chat", hybrid) {
		t.Fatal("deepseek-chat with thinking enabled must require reasoning_content")
	}
	w, ok := b.ReasoningHistory.DisableThinkingForTurn("openai-chat", "deepseek-chat", hybrid)
	if !ok || w == "" || hybrid["thinking"].(map[string]any)["type"] != "disabled" {
		t.Fatalf("deepseek-chat DisableThinkingForTurn failed: ok=%v w=%q body=%#v", ok, w, hybrid)
	}
	assertNoSupplierLeak(t, w)
}

func TestMoonshotBehaviorRewritesAndReasoningHistoryRule(t *testing.T) {
	b := mustBehavior(t, "moonshotai-cn")
	if b.ReasoningHistory == nil {
		t.Fatal("expected Moonshot ReasoningHistory rule")
	}

	// 1. kimi-k2.5 translates effort -> thinking.type=enabled/disabled.
	k25 := map[string]any{"reasoning_effort": "high"}
	warns, err := b.RewriteRequest("openai-chat", "kimi-k2.5", k25)
	if err != nil || k25["reasoning_effort"] != nil || k25["thinking"].(map[string]any)["type"] != "enabled" || len(warns) == 0 {
		t.Fatalf("kimi-k2.5 rewrite mismatch: %#v warns=%v err=%v", k25, warns, err)
	}
	assertNoSupplierLeak(t, warns...)

	// 2. kimi-k2-thinking refuses none, strips positive effort with warning, and cannot disable thinking.
	var reqErr *RequestError
	if _, err := b.RewriteRequest("openai-chat", "kimi-k2-thinking", map[string]any{"reasoning_effort": "none"}); !errors.As(err, &reqErr) {
		t.Fatalf("expected RequestError for none on kimi-k2-thinking, got %v", err)
	}
	if _, ok := b.ReasoningHistory.DisableThinkingForTurn("openai-chat", "kimi-k2-thinking", map[string]any{}); ok {
		t.Fatal("kimi-k2-thinking must not allow disabling thinking")
	}

	// 3. kimi-k3.1-pro normalizes reasoning_effort to {low, high, max} and strips non-1.0 temperature with warning.
	k31 := map[string]any{"reasoning_effort": "medium", "temperature": 0.3}
	warns, err = b.RewriteRequest("openai-chat", "kimi-k3.1-pro", k31)
	if err != nil || k31["reasoning_effort"] != "high" || k31["temperature"] != nil || len(warns) < 2 {
		t.Fatalf("kimi-k3.1-pro rewrite mismatch: %#v warns=%v err=%v", k31, warns, err)
	}
	assertNoSupplierLeak(t, warns...)
}

func TestVolcengineBehaviorResponsesToolControls(t *testing.T) {
	b := mustBehavior(t, "volcengine")

	// Redundant default values are stripped with a visible warning.
	defaults := map[string]any{"tool_choice": "auto", "parallel_tool_calls": true}
	warns, err := b.RewriteRequest("openai-responses", "doubao-seed-2-1-pro-260915", defaults)
	if err != nil || defaults["tool_choice"] != nil || defaults["parallel_tool_calls"] != nil || len(warns) < 2 {
		t.Fatalf("volcengine defaults strip mismatch: %#v warns=%v err=%v", defaults, warns, err)
	}
	assertNoSupplierLeak(t, warns...)

	// parallel_tool_calls=false is stripped with a warning rather than hard-400ing valid tool calls.
	ptcFalse := map[string]any{"parallel_tool_calls": false}
	warns, err = b.RewriteRequest("openai-responses", "doubao-seed-2-1-pro-260915", ptcFalse)
	if err != nil || ptcFalse["parallel_tool_calls"] != nil || len(warns) == 0 {
		t.Fatalf("expected parallel_tool_calls=false stripped with warning, got body=%#v warns=%v err=%v", ptcFalse, warns, err)
	}
	assertNoSupplierLeak(t, warns...)

	// Non-default tool_choice="required" is refused before egress.
	var reqErr *RequestError
	if _, err := b.RewriteRequest("openai-responses", "doubao-seed-2-1-pro-260915", map[string]any{"tool_choice": "required"}); !errors.As(err, &reqErr) || reqErr.Param != "tool_choice" {
		t.Fatalf("expected RequestError on tool_choice=required, got %v", err)
	}
	assertNoSupplierLeak(t, reqErr.Error())

	// Chat protocol leaves tool_choice and parallel_tool_calls untouched.
	chatBody := map[string]any{"tool_choice": "required", "parallel_tool_calls": false}
	bJSON, _ := json.Marshal(chatBody)
	warns, err = b.RewriteRequest("openai-chat", "doubao-seed-2-1-pro-260915", chatBody)
	afterJSON, _ := json.Marshal(chatBody)
	if err != nil || len(warns) != 0 || string(bJSON) != string(afterJSON) {
		t.Fatalf("volcengine chat should not touch tool_choice/parallel_tool_calls: warns=%v err=%v body=%s", warns, err, afterJSON)
	}
}
