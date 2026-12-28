package model

import (
	"reflect"
	"strings"
	"testing"
)

func TestResponsesToChatCodexTurn(t *testing.T) {
	body := map[string]any{
		"model": "pool", "instructions": "be brief", "stream": true, "store": false, "max_output_tokens": float64(64),
		"tools": []any{
			map[string]any{"type": "function", "name": "shell", "parameters": map[string]any{"type": "object"}},
			map[string]any{"type": "custom", "name": "apply_patch", "description": "edit files"},
			map[string]any{"type": "web_search"},
		},
		"input": []any{
			map[string]any{"type": "message", "role": "developer", "content": []any{map[string]any{"type": "input_text", "text": "rules"}}},
			map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "list files"}}},
			map[string]any{"type": "reasoning", "encrypted_content": "opaque", "summary": []any{}},
			map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Running"}}},
			map[string]any{"type": "function_call", "call_id": "c1", "name": "shell", "arguments": `{"cmd":"ls"}`},
			map[string]any{"type": "custom_tool_call", "call_id": "c2", "name": "apply_patch", "input": "*** Begin Patch"},
			map[string]any{"type": "function_call_output", "call_id": "c1", "output": "a.txt"},
			map[string]any{"type": "custom_tool_call_output", "call_id": "c2", "output": []any{map[string]any{"type": "input_text", "text": "ok"}}},
		},
	}
	out, err := ResponsesToChat(body)
	if err != nil {
		t.Fatal(err)
	}
	want := []any{
		map[string]any{"role": "system", "content": "be brief"},
		map[string]any{"role": "system", "content": "rules"},
		map[string]any{"role": "user", "content": "list files"},
		map[string]any{"role": "assistant", "content": "Running", "tool_calls": []any{
			map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "shell", "arguments": `{"cmd":"ls"}`}},
			map[string]any{"id": "c2", "type": "function", "function": map[string]any{"name": "apply_patch", "arguments": `{"input":"*** Begin Patch"}`}},
		}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "a.txt"},
		map[string]any{"role": "tool", "tool_call_id": "c2", "content": "ok"},
	}
	if !reflect.DeepEqual(out["messages"], want) {
		t.Fatalf("messages = %#v", out["messages"])
	}
	tools, _ := out["tools"].([]any)
	if len(tools) != 2 || out["max_tokens"] != float64(64) || out["stream"] != true || out["store"] != nil {
		t.Fatalf("translated options: %#v", out)
	}
}

func TestResponsesToChatRejectsUnrepresentableInput(t *testing.T) {
	for _, body := range []map[string]any{
		{"model": "pool", "input": []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_file", "file_id": "f"}}}}},
		{"model": "pool", "input": []any{}},
		{"model": "pool", "input": "hi", "tool_choice": map[string]any{"type": "web_search"}},
	} {
		if _, err := ResponsesToChat(body); err == nil {
			t.Fatalf("accepted %v", body)
		}
	}
}

func TestChatCompletionToResponseMapsCustomToolsAndUsage(t *testing.T) {
	raw := []byte(`{"id":"x","choices":[{"finish_reason":"tool_calls","message":{"content":"ok","tool_calls":[{"id":"c9","function":{"name":"apply_patch","arguments":"{\"input\":\"diff\"}"}}]}}],"usage":{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":80}}}`)
	out, err := chatCompletionToResponse(raw, "pool", map[string]bool{"apply_patch": true})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{`"type":"custom_tool_call"`, `"input":"diff"`, `"cached_tokens":80`, `"input_tokens":100`, `"model":"pool"`, `"status":"completed"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
}
