package model

import (
	"reflect"
	"slices"
	"testing"
)

func TestBedrockCacheTTLOnlyAtBreakpoints(t *testing.T) {
	// Message encoders produce typed lists as well as decoded JSON arrays.
	marker := func() map[string]any {
		return map[string]any{"type": "ephemeral", "ttl": "1h", "scope": "org"}
	}
	data := map[string]any{"cache_control": map[string]any{"ttl": "2m"}}
	schema := map[string]any{"type": "object", "default": DeepCopyBody(data)}
	tool := map[string]any{"name": "configure", "input_schema": schema, "cache_control": marker()}
	system := map[string]any{"type": "text", "text": "Help", "cache_control": marker()}
	call := map[string]any{"type": "tool_use", "id": "call", "name": "configure", "input": DeepCopyBody(data), "cache_control": marker()}
	text := map[string]any{"type": "text", "text": "Done", "cache_control": marker()}
	result := map[string]any{"type": "tool_result", "tool_use_id": "call", "content": []map[string]any{text}, "cache_control": marker()}
	msg := map[string]any{"role": "user", "content": []any{result}, "cache_control": marker()}
	body := map[string]any{
		"cache_control": marker(), "tools": []any{tool}, "system": []map[string]any{system},
		"messages":      []any{map[string]any{"role": "assistant", "content": []any{call}}, msg},
		"output_config": map[string]any{"format": map[string]any{"type": "json_schema", "schema": DeepCopyBody(schema)}},
		"metadata":      DeepCopyBody(data),
	}
	want := DeepCopyBody(body)
	warnings := NegotiateOutbound(body, NegotiationSpec{TargetProtocol: "anthropic", UpstreamVendor: "aws-bedrock"})
	if !slices.Equal(warnings, []string{WarnStrippedUnsupportedCacheTTL}) {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	for _, block := range []map[string]any{body, system, tool, msg, call, result, text} {
		hint := block["cache_control"].(map[string]any)
		if _, ok := hint["ttl"]; ok {
			t.Fatal("kept TTL on a Bedrock breakpoint")
		}
		hint["ttl"] = "1h"
	}
	if !reflect.DeepEqual(body, want) {
		t.Error("Bedrock negotiation changed fields other than the TTLs of real breakpoints")
	}
}

func TestBedrockCacheTTLInResponsesToolArguments(t *testing.T) {
	body := map[string]any{
		"max_output_tokens": float64(256),
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "Configure"},
			map[string]any{"type": "function_call", "call_id": "call", "name": "configure", "arguments": `{"cache_control":{"type":"ephemeral","ttl":"1h"}}`},
			map[string]any{"type": "function_call_output", "call_id": "call", "output": "Done"},
		},
	}
	var warnings []string
	out, _, err := TranslateResponsesToMessagesRequest(body, "model", ResponsesToMessagesOptions{UpstreamVendor: "bedrock", Warnings: &warnings})
	if err != nil {
		t.Fatal(err)
	}
	call := out["messages"].([]map[string]any)[1]["content"].([]map[string]any)[0]
	want := map[string]any{"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}
	if !reflect.DeepEqual(call["input"], want) || slices.Contains(warnings, WarnStrippedUnsupportedCacheTTL) {
		t.Fatalf("Bedrock rewrote a tool argument or reported it as a breakpoint: input=%v warnings=%v", call["input"], warnings)
	}
}
