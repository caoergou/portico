package model

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMessagesToChat_ToolResultIsErrorAndCacheControl(t *testing.T) {
	const input = `{
		"cache_control": {"type": "ephemeral", "ttl": "5m"},
		"system": [
			{"type": "text", "text": "You are a coding agent.", "cache_control": {"type": "ephemeral"}}
		],
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "Run tests", "cache_control": {"type": "ephemeral"}}]},
			{
				"role": "assistant",
				"content": [
					{"type": "text", "text": "Running go test", "cache_control": {"type": "ephemeral"}},
					{"type": "tool_use", "id": "toolu_1", "name": "bash", "input": {"cmd": "go test ./..."}, "cache_control": {"type": "ephemeral"}},
					{"type": "tool_use", "id": "toolu_2", "name": "read_file", "input": {"path": "missing.go"}}
				]
			},
			{
				"role": "user",
				"content": [
					{
						"type": "tool_result",
						"tool_use_id": "toolu_1",
						"is_error": true,
						"cache_control": {"type": "ephemeral"},
						"content": [
							{"type": "text", "text": "FAIL\tpkg/foo [build failed]", "cache_control": {"type": "ephemeral"}}
						]
					},
					{
						"type": "tool_result",
						"tool_use_id": "toolu_2",
						"is_error": true
					},
					{"type": "text", "text": "Fix the build failure."}
				]
			}
		],
		"tools": [
			{
				"name": "bash",
				"description": "Execute shell command",
				"input_schema": {"type": "object"},
				"cache_control": {"type": "ephemeral"}
			}
		],
		"max_tokens": 256
	}`

	var in map[string]any
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		t.Fatal(err)
	}

	got, warns, err := AnthropicToOpenAIWithWarnings(in)
	if err != nil {
		t.Fatalf("AnthropicToOpenAIWithWarnings unexpected error: %v", err)
	}
	if !slices.Contains(warns, WarnStrippedUnsupportedCacheControl) {
		t.Fatalf("expected %q in warnings, got %v", WarnStrippedUnsupportedCacheControl, warns)
	}

	rawOut, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawOut), "cache_control") {
		t.Fatalf("expected all cache_control fields stripped, got %s", rawOut)
	}

	msgs, ok := got["messages"].([]any)
	if !ok || len(msgs) != 6 {
		t.Fatalf("expected 6 translated messages, got %d: %#v", len(msgs), got["messages"])
	}
	tool1 := msgs[3].(map[string]any)
	if tool1["role"] != "tool" || tool1["tool_call_id"] != "toolu_1" || tool1["content"] != "[tool_error]\nFAIL\tpkg/foo [build failed]" {
		t.Fatalf("tool1 = %#v", tool1)
	}
	tool2 := msgs[4].(map[string]any)
	if tool2["role"] != "tool" || tool2["tool_call_id"] != "toolu_2" || tool2["content"] != "[tool_error]" {
		t.Fatalf("tool2 = %#v", tool2)
	}
	followUp := msgs[5].(map[string]any)
	if followUp["role"] != "user" || followUp["content"] != "Fix the build failure." {
		t.Fatalf("followUp = %#v", followUp)
	}
}

func TestMessagesToChat_ImageBlocksAndValidation(t *testing.T) {
	const input = `{
		"messages": [
			{
				"role": "user",
				"content": [
					{"type": "text", "text": "Compare these two screenshots:"},
					{
						"type": "image",
						"cache_control": {"type": "ephemeral"},
						"source": {
							"type": "base64",
							"media_type": "image/png",
							"data": "iVBORw0KGgo="
						}
					},
					{
						"type": "image",
						"source": {
							"type": "url",
							"url": "https://example.com/ui.webp"
						}
					}
				]
			}
		],
		"max_tokens": 128
	}`

	var in map[string]any
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		t.Fatal(err)
	}
	got, warns, err := AnthropicToOpenAIWithWarnings(in)
	if err != nil {
		t.Fatalf("AnthropicToOpenAIWithWarnings failed: %v", err)
	}
	if !slices.Contains(warns, WarnStrippedUnsupportedCacheControl) {
		t.Fatalf("expected %q in warnings, got %v", WarnStrippedUnsupportedCacheControl, warns)
	}
	msgs := got["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	wantParts := []any{
		map[string]any{"type": "text", "text": "Compare these two screenshots:"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,iVBORw0KGgo="}},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/ui.webp"}},
	}
	userMsg := msgs[0].(map[string]any)
	if userMsg["role"] != "user" || !reflect.DeepEqual(userMsg["content"], wantParts) {
		t.Fatalf("translated user image message = %#v, want parts %#v", userMsg, wantParts)
	}

	// Malformed or disallowed image blocks must fail closed with specific messages.
	for _, tc := range []struct {
		name string
		json string
		want string
	}{
		{
			name: "base64_missing_media_type",
			json: `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"iVBORw0KGgo="}}]}]}`,
			want: "invalid image source",
		},
		{
			name: "base64_non_image_media_type",
			json: `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}`,
			want: "invalid image source",
		},
		{
			name: "base64_empty_data",
			json: `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"   "}}]}]}`,
			want: "invalid image source",
		},
		{
			name: "url_non_http_scheme",
			json: `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"file:///etc/passwd"}}]}]}`,
			want: "invalid image source",
		},
		{
			name: "assistant_image_rejected",
			json: `{"messages":[{"role":"assistant","content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]}`,
			want: "assistant image content",
		},
		{
			name: "tool_result_image_rejected",
			json: `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}]}]}`,
			want: "tool_result image content",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bad map[string]any
			if err := json.Unmarshal([]byte(tc.json), &bad); err != nil {
				t.Fatal(err)
			}
			_, _, err := AnthropicToOpenAIWithWarnings(bad)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestMessagesToChat_ThinkingEnvelopeVsBoundRefusal(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)
	if err := SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x42}, 32)); err != nil {
		t.Fatal(err)
	}
	portableThinkingSig, err := SealReasoningEnvelope(ReasoningEnvelopePayload{
		ProviderFamily: "openai",
		ModelID:        "gpt-5",
		Kind:           ReasoningKindOpenAIEncrypted,
		RawData:        "enc_turn1",
		Thinking:       "checked repo layout",
	})
	if err != nil {
		t.Fatal(err)
	}
	portableRedactedData, err := SealReasoningEnvelope(ReasoningEnvelopePayload{
		ProviderFamily: "anthropic",
		ModelID:        "claude-sonnet-4-5",
		Kind:           ReasoningKindAnthropicRedacted,
		RawData:        "redacted_turn1",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Portable tollarch:rs1 thinking + redacted_thinking in prior assistant turn are stripped with warning.
	portableReq := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "check repo"},
			map[string]any{
				"role": "assistant",
				"content": []any{
					EmbedReasoningInMessages("checked repo layout", portableThinkingSig, false),
					EmbedReasoningInMessages("", portableRedactedData, true),
					map[string]any{"type": "tool_use", "id": "call_1", "name": "ls", "input": map[string]any{}},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": "go.mod"},
				},
			},
		},
	}
	got, warns, err := AnthropicToOpenAIWithWarnings(portableReq)
	if err != nil {
		t.Fatalf("portable reasoning envelope turn failed: %v", err)
	}
	if !slices.Contains(warns, WarnStrippedForeignReasoningEnvelope) {
		t.Fatalf("expected %q in warnings, got %v", WarnStrippedForeignReasoningEnvelope, warns)
	}
	rawGot, _ := json.Marshal(got)
	if strings.Contains(string(rawGot), "checked repo layout") || strings.Contains(string(rawGot), "enc_turn1") || strings.Contains(string(rawGot), "redacted_turn1") {
		t.Fatalf("private reasoning leaked into Chat payload: %s", rawGot)
	}

	// Raw provider-bound thinking and redacted_thinking replay only on Anthropic: they are dropped with a warning.
	for name, raw := range map[string]string{
		"raw_bound_thinking_block":          `{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"secret","signature":"raw-anthropic-sig"},{"type":"text","text":"hi"}]},{"role":"user","content":"next"}]}`,
		"raw_bound_redacted_thinking_block": `{"messages":[{"role":"assistant","content":[{"type":"redacted_thinking","data":"raw-anthropic-blob"},{"type":"text","text":"hi"}]},{"role":"user","content":"next"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var req map[string]any
			if err := json.Unmarshal([]byte(raw), &req); err != nil {
				t.Fatal(err)
			}
			got, warns, err := AnthropicToOpenAIWithWarnings(req)
			if err != nil {
				t.Fatalf("raw thinking history refused: %v", err)
			}
			if !slices.Contains(warns, WarnStrippedForeignReasoningEnvelope) {
				t.Fatalf("expected %q in warnings, got %v", WarnStrippedForeignReasoningEnvelope, warns)
			}
			out, _ := json.Marshal(got)
			for _, private := range []string{"secret", "raw-anthropic-sig", "raw-anthropic-blob"} {
				if strings.Contains(string(out), private) {
					t.Fatalf("thinking history %q leaked into Chat payload: %s", private, out)
				}
			}
		})
	}

	// Document, server tool and malformed fields are refused specifically.
	for _, tc := range []struct {
		name string
		json string
		want string
	}{
		{
			name: "document_pdf_block",
			json: `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]}`,
			want: "cannot translate document content to OpenAI Chat Completions",
		},
		{
			name: "server_tool_use_block",
			json: `{"messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"go"}}]}]}`,
			want: "cannot translate server_tool_use content to OpenAI Chat Completions",
		},
		{
			name: "malformed_cache_control",
			json: `{"cache_control":"ephemeral","messages":[{"role":"user","content":"hi"}]}`,
			want: "cache_control",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bad map[string]any
			if err := json.Unmarshal([]byte(tc.json), &bad); err != nil {
				t.Fatal(err)
			}
			_, _, err := AnthropicToOpenAIWithWarnings(bad)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}
