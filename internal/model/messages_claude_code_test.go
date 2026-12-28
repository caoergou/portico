package model

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// claudeCodeRequest mirrors what Claude Code sends to /v1/messages: beta header,
// output_config.effort, context_management, a system turn and a long user_id.
func claudeCodeRequest(userID string) (map[string]any, http.Header) {
	body := map[string]any{
		"model":              "gpt-6",
		"max_tokens":         float64(4096),
		"system":             "You are a coding agent.",
		"output_config":      map[string]any{"effort": "high"},
		"context_management": map[string]any{"edits": []any{map[string]any{"type": "clear_tool_uses_20250919"}}},
		"metadata":           map[string]any{"user_id": userID},
		"messages": []any{
			map[string]any{"role": "user", "content": "first"},
			map[string]any{"role": "assistant", "content": "ok"},
			map[string]any{"role": "system", "content": "Late reminder."},
			map[string]any{"role": "user", "content": "second"},
		},
	}
	h := http.Header{}
	h.Set("anthropic-beta", "claude-code-20250219,context-management-2025-06-27")
	return body, h
}

func translateMessages(dst Protocol, body map[string]any, h http.Header) (*IREncodedPlan, error) {
	ir, err := DecodeCanonicalRequest(ProtocolMessages, body, h, IRDecodeOptions{})
	if err != nil {
		return nil, err
	}
	codec, _ := LookupProtocolCodec(dst)
	return codec.EncodeRequest(ir, IREncodeOptions{})
}

func TestClaudeCodeMessagesTranslateToOpenAIProtocols(t *testing.T) {
	longID := `{"device_id":"` + strings.Repeat("d", 64) + `","session_id":"5d1b7c3e-0000-4000-8000-000000000000"}`
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, target := range []Protocol{ProtocolResponses, ProtocolChat} {
		t.Run(string(target), func(t *testing.T) {
			body, h := claudeCodeRequest(longID)
			plan, err := translateMessages(target, body, h)
			if err != nil {
				t.Fatalf("Claude Code request refused: %v", err)
			}
			for _, w := range []string{WarnAutoStrippedVendorParamPrefix + "anthropic-beta", WarnAutoStrippedVendorParamPrefix + "context_management"} {
				if !slices.Contains(plan.Warnings, w) {
					t.Fatalf("missing warning %q in %v", w, plan.Warnings)
				}
			}
			for _, k := range []string{"context_management", "output_config", "metadata"} {
				if _, ok := plan.Body[k]; ok {
					t.Fatalf("%s leaked to %s: %#v", k, target, plan.Body[k])
				}
			}
			if plan.Headers.Get("anthropic-beta") != "" {
				t.Fatalf("anthropic-beta header leaked to %s", target)
			}
			user, _ := plan.Body["user"].(string)
			if !hex64.MatchString(user) {
				t.Fatalf("long user_id not shortened to a digest: %q", user)
			}
			again, _ := translateMessages(target, func() map[string]any { b, _ := claudeCodeRequest(longID); return b }(), h)
			if again.Body["user"] != user {
				t.Fatalf("user digest is not stable: %v vs %v", again.Body["user"], user)
			}
			var system string
			switch target {
			case ProtocolResponses:
				system, _ = plan.Body["instructions"].(string)
				if r, _ := plan.Body["reasoning"].(map[string]any); r["effort"] != "high" {
					t.Fatalf("output_config.effort not carried: %#v", plan.Body["reasoning"])
				}
			case ProtocolChat:
				msgs, _ := plan.Body["messages"].([]any)
				for _, m := range msgs {
					if mm, _ := m.(map[string]any); mm["role"] == "system" {
						s, _ := mm["content"].(string)
						system += s + "\n"
					}
				}
				if plan.Body["reasoning_effort"] != "high" {
					t.Fatalf("output_config.effort not carried: %#v", plan.Body["reasoning_effort"])
				}
			}
			if !strings.Contains(system, "You are a coding agent.") || !strings.Contains(system, "Late reminder.") {
				t.Fatalf("system turn not joined into the system prompt: %q", system)
			}
		})
	}
}

func TestClaudeCodeMessagesSameDialectKeepsEverything(t *testing.T) {
	longID := strings.Repeat("u", 100)
	body, h := claudeCodeRequest(longID)
	plan, err := translateMessages(ProtocolMessages, body, h)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warnings) != 0 {
		t.Fatalf("same-dialect call must not warn: %v", plan.Warnings)
	}
	if plan.Headers.Get("anthropic-beta") == "" || plan.Body["context_management"] == nil {
		t.Fatalf("same-dialect call dropped Anthropic extensions: %#v %v", plan.Body, plan.Headers)
	}
	if oc, _ := plan.Body["output_config"].(map[string]any); oc["effort"] != "high" {
		t.Fatalf("output_config not preserved: %#v", plan.Body["output_config"])
	}
	if meta, _ := plan.Body["metadata"].(map[string]any); meta["user_id"] != longID {
		t.Fatalf("Anthropic metadata.user_id must stay unchanged: %#v", plan.Body["metadata"])
	}
}

func TestMessagesOutputConfigBoundaries(t *testing.T) {
	base := func(oc map[string]any) map[string]any {
		return map[string]any{"model": "m", "max_tokens": float64(16), "output_config": oc,
			"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	}
	if _, err := translateMessages(ProtocolResponses, base(map[string]any{"format": map[string]any{"type": "json_schema"}}), nil); err == nil {
		t.Fatal("output_config.format must stay refused across protocols")
	}
	if _, err := translateMessages(ProtocolResponses, base(map[string]any{"effort": "extreme"}), nil); err == nil {
		t.Fatal("unknown output_config.effort must be refused across protocols")
	}
	if plan, err := translateMessages(ProtocolMessages, base(map[string]any{"effort": "extreme"}), nil); err != nil || plan.Body["output_config"] == nil {
		t.Fatalf("same-dialect output_config must pass through untouched: %v", err)
	}
	plan, err := translateMessages(ProtocolResponses, base(map[string]any{"effort": "max"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := plan.Body["reasoning"].(map[string]any); r["effort"] != "xhigh" {
		t.Fatalf("effort max must map to xhigh: %#v", plan.Body["reasoning"])
	}
	short, err := translateMessages(ProtocolResponses, map[string]any{"model": "m", "max_tokens": float64(16),
		"metadata": map[string]any{"user_id": "alice"}, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, nil)
	if err != nil || short.Body["user"] != "alice" {
		t.Fatalf("short user_id must pass unchanged: %v %#v", err, short.Body["user"])
	}
}

func TestClaudeCodeMessagesWithoutEffortTranslateToChat(t *testing.T) {
	body, h := claudeCodeRequest("alice")
	delete(body, "output_config")
	plan, err := translateMessages(ProtocolChat, body, h)
	if err != nil {
		t.Fatalf("Claude Code request refused on Chat: %v", err)
	}
	if plan.Headers.Get("anthropic-beta") != "" || plan.Body["context_management"] != nil {
		t.Fatalf("Anthropic extensions leaked to Chat: %#v", plan.Body)
	}
	var sys []string
	msgs, _ := plan.Body["messages"].([]any)
	for _, m := range msgs {
		if mm, _ := m.(map[string]any); mm["role"] == "system" {
			s, _ := mm["content"].(string)
			sys = append(sys, s)
		}
	}
	if got := strings.Join(sys, "\n"); !strings.Contains(got, "You are a coding agent.") || !strings.Contains(got, "Late reminder.") {
		t.Fatalf("system turn not joined into the system prompt: %q", got)
	}
}

func TestMessagesThinkingMapsToChatReasoningEffort(t *testing.T) {
	req := func(thinking map[string]any, extra map[string]any) map[string]any {
		b := map[string]any{"model": "m", "max_tokens": float64(32000), "thinking": thinking,
			"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	for name, tc := range map[string]struct {
		body map[string]any
		want any
	}{
		"small budget":        {req(map[string]any{"type": "enabled", "budget_tokens": float64(2048)}, nil), "low"},
		"large budget":        {req(map[string]any{"type": "enabled", "budget_tokens": float64(20000)}, nil), "high"},
		"adaptive":            {req(map[string]any{"type": "adaptive"}, nil), "medium"},
		"effort beats budget": {req(map[string]any{"type": "enabled", "budget_tokens": float64(2048)}, map[string]any{"output_config": map[string]any{"effort": "max"}}), "xhigh"},
		"disabled":            {req(map[string]any{"type": "disabled"}, map[string]any{"output_config": map[string]any{"effort": "high"}}), nil},
	} {
		t.Run(name, func(t *testing.T) {
			plan, err := translateMessages(ProtocolChat, tc.body, nil)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if plan.Body["reasoning_effort"] != tc.want {
				t.Fatalf("reasoning_effort = %#v, want %#v", plan.Body["reasoning_effort"], tc.want)
			}
		})
	}

	plan, err := translateMessages(ProtocolChat, req(map[string]any{"type": "enabled", "budget_tokens": float64(4096)},
		map[string]any{"temperature": 0.2, "top_p": 0.9}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plan.Body["temperature"]; ok {
		t.Fatalf("temperature must be stripped when thinking is on: %#v", plan.Body)
	}
	if _, ok := plan.Body["top_p"]; ok {
		t.Fatalf("top_p must be stripped when thinking is on: %#v", plan.Body)
	}
	if !slices.Contains(plan.Warnings, WarnAutoStrippedSamplingParamsForThinking) {
		t.Fatalf("missing %q in %v", WarnAutoStrippedSamplingParamsForThinking, plan.Warnings)
	}
}

func TestMessagesOutputFormatMapsToStructuredOutput(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}, "required": []any{"ok"}}
	body := func() map[string]any {
		return map[string]any{"model": "m", "max_tokens": float64(64),
			"output_config": map[string]any{"format": map[string]any{"type": "json_schema", "schema": schema}},
			"messages":      []any{map[string]any{"role": "user", "content": "hi"}}}
	}
	chat, err := translateMessages(ProtocolChat, body(), nil)
	if err != nil {
		t.Fatalf("Chat refused output_config.format: %v", err)
	}
	rf, _ := chat.Body["response_format"].(map[string]any)
	js, _ := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["name"] == "" || js["schema"] == nil {
		t.Fatalf("Chat response_format not set: %#v", chat.Body["response_format"])
	}
	resp, err := translateMessages(ProtocolResponses, body(), nil)
	if err != nil {
		t.Fatalf("Responses refused output_config.format: %v", err)
	}
	text, _ := resp.Body["text"].(map[string]any)
	if f, _ := text["format"].(map[string]any); f["type"] != "json_schema" || f["schema"] == nil {
		t.Fatalf("Responses text.format not set: %#v", resp.Body["text"])
	}
	same, err := translateMessages(ProtocolMessages, body(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if oc, _ := same.Body["output_config"].(map[string]any); oc["format"] == nil {
		t.Fatalf("same-dialect output_config.format must pass through: %#v", same.Body)
	}
	for name, f := range map[string]any{
		"no schema":     map[string]any{"type": "json_schema"},
		"unknown type":  map[string]any{"type": "regex", "pattern": "a+"},
		"unknown field": map[string]any{"type": "json_schema", "schema": schema, "name": "x"},
	} {
		b := body()
		b["output_config"] = map[string]any{"format": f}
		if _, err := translateMessages(ProtocolChat, b, nil); err == nil {
			t.Errorf("%s: output_config.format must be refused", name)
		}
	}
}
