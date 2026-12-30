package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestProto1e_MessagesToResponsesRequestRoundtripAndFailover(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)

	// Turn 1: Claude Code style Messages request with cache_control, thinking, tools, tool_choice.
	turn1 := map[string]any{
		"model":       "gpt-5",
		"max_tokens":  float64(8192),
		"thinking":    map[string]any{"type": "enabled", "budget_tokens": float64(4096)},
		"temperature": 0.2, // conflicting with thinking -> auto-stripped with warning!
		"system": []any{
			map[string]any{
				"type":          "text",
				"text":          "You are Claude Code.",
				"cache_control": map[string]any{"type": "ephemeral"},
			},
		},
		"tools": []any{
			map[string]any{
				"name":          "bash",
				"description":   "Run shell command",
				"input_schema":  map[string]any{"type": "object", "properties": map[string]any{"cmd": map[string]any{"type": "string"}}},
				"cache_control": map[string]any{"type": "ephemeral"},
			},
			map[string]any{
				"name":         "read_file",
				"description":  "Read file",
				"input_schema": map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
			},
		},
		"tool_choice": map[string]any{"type": "auto", "disable_parallel_tool_use": false},
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":          "text",
						"text":          "Inspect go.mod and README.md in parallel.",
						"cache_control": map[string]any{"type": "ephemeral"},
					},
				},
			},
		},
	}

	respReq, warns, err := MessagesToResponses(turn1)
	if err != nil {
		t.Fatalf("MessagesToResponses failed: %v", err)
	}
	if !slices.Contains(warns, WarnAutoStrippedSamplingParamsForThinking) {
		t.Fatalf("expected %s, got %v", WarnAutoStrippedSamplingParamsForThinking, warns)
	}
	if respReq["temperature"] != nil {
		t.Fatalf("expected conflicting temperature stripped: %#v", respReq)
	}
	if respReq["instructions"] != "You are Claude Code." || respReq["max_output_tokens"] != 8192 || respReq["store"] != false {
		t.Fatalf("unexpected translated request: %#v", respReq)
	}
	if respReq["parallel_tool_calls"] != true {
		t.Fatalf("expected parallel_tool_calls=true, got %#v", respReq["parallel_tool_calls"])
	}
	reasoningCfg, _ := respReq["reasoning"].(map[string]any)
	if reasoningCfg["effort"] != "medium" {
		t.Fatalf("expected budget_tokens=4096 -> reasoning.effort=medium, got %#v", reasoningCfg)
	}

	// Simulate Responses upstream non-streaming reply with reasoning + text + 2 parallel tool calls (one with colon ID!).
	upstreamResp := []byte(`{
		"id": "resp_p1e_1",
		"object": "response",
		"status": "completed",
		"model": "gpt-5",
		"output": [
			{
				"type": "reasoning",
				"id": "rs_0",
				"summary": [{"type": "summary_text", "text": "Reading both files concurrently."}],
				"encrypted_content": "oai_encrypted_rs_turn1"
			},
			{
				"type": "message",
				"id": "msg_0",
				"role": "assistant",
				"content": [{"type": "output_text", "text": "Let me read both files."}]
			},
			{
				"type": "function_call",
				"id": "fc_0",
				"call_id": "call:illegal:colon:1",
				"name": "read_file",
				"arguments": "{\"path\":\"go.mod\"}"
			},
			{
				"type": "function_call",
				"id": "fc_1",
				"call_id": "call_valid_2",
				"name": "read_file",
				"arguments": "{\"path\":\"README.md\"}"
			}
		],
		"usage": {
			"input_tokens": 200,
			"input_tokens_details": {"cached_tokens": 150},
			"output_tokens": 60,
			"output_tokens_details": {"reasoning_tokens": 25}
		}
	}`)

	msgJSON, metered, err := TranslateResponsesToMessagesResponse(upstreamResp, "gpt-5")
	if err != nil {
		t.Fatalf("TranslateResponsesToMessagesResponse failed: %v", err)
	}
	if metered["input_tokens"] != 50 || metered["cache_read_tokens"] != 150 || metered["output_tokens"] != 60 {
		t.Fatalf("unexpected metered usage: %#v", metered)
	}

	var msgReply map[string]any
	if err := json.Unmarshal(msgJSON, &msgReply); err != nil {
		t.Fatalf("unmarshal Messages reply: %v", err)
	}
	if msgReply["stop_reason"] != "tool_use" || msgReply["role"] != "assistant" {
		t.Fatalf("unexpected Messages reply header: %#v", msgReply)
	}
	content := msgReply["content"].([]any)
	if len(content) != 4 {
		t.Fatalf("expected 4 content blocks (thinking, text, 2 tool_use), got %d: %#v", len(content), content)
	}
	thinkBlk := content[0].(map[string]any)
	if thinkBlk["type"] != "thinking" || !IsReasoningEnvelope(thinkBlk["signature"].(string)) {
		t.Fatalf("expected thinking block with tollarch:rs1: signature, got %#v", thinkBlk)
	}
	tu0 := content[2].(map[string]any)
	tu1 := content[3].(map[string]any)
	if !IsValidToolCallID(tu0["id"].(string)) || !strings.HasPrefix(tu0["id"].(string), "tla_") {
		t.Fatalf("expected sanitized Anthropic-valid tool_use.id for illegal colon ID, got %q", tu0["id"])
	}
	if tu1["id"] != "call_valid_2" {
		t.Fatalf("expected valid ID preserved, got %q", tu1["id"])
	}
	uMap := msgReply["usage"].(map[string]any)
	if uMap["input_tokens"] != float64(50) || uMap["cache_read_input_tokens"] != float64(150) || uMap["output_tokens"] != float64(60) {
		t.Fatalf("unexpected Anthropic usage mapping: %#v", uMap)
	}

	// Turn 2 (same model gpt-5): client replays assistant content (thinking + tool_use) + tool_result blocks.
	turn2 := map[string]any{
		"model":      "gpt-5",
		"max_tokens": float64(4096),
		"messages": []any{
			map[string]any{"role": "user", "content": "Inspect go.mod and README.md in parallel."},
			map[string]any{"role": "assistant", "content": content},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": tu0["id"], "content": "module tollarch"},
					map[string]any{"type": "tool_result", "tool_use_id": tu1["id"], "is_error": true, "content": "permission denied"},
				},
			},
		},
	}
	turn2Resp, warns2, err := MessagesToResponses(turn2)
	if err != nil {
		t.Fatalf("Turn 2 MessagesToResponses failed: %v", err)
	}
	if len(warns2) != 0 {
		t.Fatalf("expected 0 warnings on same-model Turn 2, got %v", warns2)
	}
	var sawRestoredCipher bool
	var toolOutputs int
	for _, rawIt := range turn2Resp["input"].([]any) {
		it := rawIt.(map[string]any)
		if it["type"] == "reasoning" && it["encrypted_content"] == "oai_encrypted_rs_turn1" {
			sawRestoredCipher = true
		}
		if it["type"] == "function_call_output" {
			toolOutputs++
		}
	}
	if !sawRestoredCipher || toolOutputs != 2 {
		t.Fatalf("expected restored reasoning encrypted_content and 2 tool outputs: %#v", turn2Resp["input"])
	}

	// Turn 2 with foreign Anthropic signature / switched model (o3): strips foreign thinking cleanly with warning!
	turn2Switched := map[string]any{
		"model":      "o3",
		"max_tokens": float64(4096),
		"messages":   turn2["messages"],
	}
	turn2SwitchedResp, warnsSwitched, err := MessagesToResponses(turn2Switched)
	if err != nil {
		t.Fatalf("Turn 2 switched model failed: %v", err)
	}
	if !slices.Contains(warnsSwitched, WarnStrippedForeignReasoningEnvelope) {
		t.Fatalf("expected %s on switched model, got %v", WarnStrippedForeignReasoningEnvelope, warnsSwitched)
	}
	for _, rawIt := range turn2SwitchedResp["input"].([]any) {
		it := rawIt.(map[string]any)
		if it["type"] == "reasoning" {
			t.Fatalf("foreign reasoning item must not leak to switched Responses model: %#v", it)
		}
	}
}

func TestProto1e_StreamingParallelToolCallsAndThinkingFSM(t *testing.T) {
	// Interleaved parallel function_call argument deltas from Responses SSE!
	sse := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_s1","status":"in_progress","model":"gpt-5"}}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"reasoning","id":"rs_0","summary":[]}}`,
		``,
		`event: response.reasoning_summary_text.delta`,
		`data: {"type":"response.reasoning_summary_text.delta","sequence_number":2,"item_id":"rs_0","output_index":0,"delta":"Plan: run 2 tools."}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"type":"reasoning","id":"rs_0","summary":[{"type":"summary_text","text":"Plan: run 2 tools."}],"encrypted_content":"enc_s1"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_1","output_index":1,"delta":"Running tools..."}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","sequence_number":5,"output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"Running tools..."}]}}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","sequence_number":6,"output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_a","arguments":""}}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","sequence_number":7,"output_index":3,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"tool_b","arguments":""}}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","sequence_number":8,"item_id":"fc_1","output_index":2,"delta":"{\"a\":"}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","sequence_number":9,"item_id":"fc_2","output_index":3,"delta":"{\"b\":2}"}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","sequence_number":10,"item_id":"fc_1","output_index":2,"delta":"1}"}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","sequence_number":11,"output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_a","arguments":"{\"a\":1}"}}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","sequence_number":12,"output_index":3,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"tool_b","arguments":"{\"b\":2}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","sequence_number":13,"response":{"id":"resp_s1","status":"completed","usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":40},"output_tokens":35}}}`,
		``,
		``,
	}, "\n")

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	defer up.Close()

	reqBody := map[string]any{
		"model":      "gpt-5",
		"max_tokens": float64(1024),
		"stream":     true,
		"messages":   []any{map[string]any{"role": "user", "content": "go"}},
	}
	rec := httptest.NewRecorder()
	u, status, err := ProxyMessagesViaResponses(context.Background(), responsesManifest(up.URL), "gpt-5", reqBody, http.Header{}, rec)
	if err != nil || status != 200 {
		t.Fatalf("ProxyMessagesViaResponses stream failed: status=%d err=%v body=%s", status, err, rec.Body.String())
	}
	if u["input_tokens"] != 60 || u["cache_read_tokens"] != 40 || u["output_tokens"] != 35 {
		t.Fatalf("unexpected metered usage: %#v", u)
	}

	events := parseAnthropicSSE(t, rec.Body.String())
	if events[0].Event != "message_start" || events[len(events)-1].Event != "message_stop" {
		t.Fatalf("expected message_start ... message_stop, got %s ... %s", events[0].Event, events[len(events)-1].Event)
	}

	// Verify strict non-overlapping block FSM: start(0) -> delta*(0) -> stop(0) -> start(1) -> ... -> start(3) -> stop(3).
	openBlock := -1
	nextExpectedIndex := 0
	var blockTypes []string
	var sawSigEnvelope bool
	toolJSON := map[string]string{}
	toolNameByIdx := map[int]string{}
	var stopReason string

	for _, ev := range events {
		switch ev.Event {
		case "content_block_start":
			if openBlock != -1 {
				t.Fatalf("overlapping content_block_start while block %d still open!", openBlock)
			}
			idx := int(ev.Data["index"].(float64))
			if idx != nextExpectedIndex {
				t.Fatalf("non-monotonic block index %d, want %d", idx, nextExpectedIndex)
			}
			openBlock = idx
			cb := ev.Data["content_block"].(map[string]any)
			bType := cb["type"].(string)
			blockTypes = append(blockTypes, bType)
			if bType == "tool_use" {
				toolNameByIdx[idx] = cb["name"].(string)
			}
		case "content_block_delta":
			idx := int(ev.Data["index"].(float64))
			if idx != openBlock {
				t.Fatalf("delta for index %d while openBlock=%d", idx, openBlock)
			}
			d := ev.Data["delta"].(map[string]any)
			if d["type"] == "signature_delta" && IsReasoningEnvelope(d["signature"].(string)) {
				sawSigEnvelope = true
			}
			if d["type"] == "input_json_delta" {
				toolJSON[toolNameByIdx[idx]] += d["partial_json"].(string)
			}
		case "content_block_stop":
			idx := int(ev.Data["index"].(float64))
			if idx != openBlock {
				t.Fatalf("stop for index %d while openBlock=%d", idx, openBlock)
			}
			openBlock = -1
			nextExpectedIndex++
		case "message_delta":
			stopReason, _ = ev.Data["delta"].(map[string]any)["stop_reason"].(string)
		}
	}

	if openBlock != -1 {
		t.Fatalf("unclosed content block %d at end of stream", openBlock)
	}
	if !reflect.DeepEqual(blockTypes, []string{"thinking", "text", "tool_use", "tool_use"}) {
		t.Fatalf("blockTypes = %v, want [thinking text tool_use tool_use]", blockTypes)
	}
	if !sawSigEnvelope || stopReason != "tool_use" {
		t.Fatalf("sawSigEnvelope=%v stopReason=%q", sawSigEnvelope, stopReason)
	}
	if toolJSON["tool_a"] != `{"a":1}` || toolJSON["tool_b"] != `{"b":2}` {
		t.Fatalf("reconstructed parallel tool JSON = %v", toolJSON)
	}
}

func TestProto1e_UntranslatableFailsClosed(t *testing.T) {
	badCases := []struct {
		name      string
		body      map[string]any
		wantField string
	}{
		{
			name:      "stop_sequences",
			body:      map[string]any{"model": "gpt-5", "max_tokens": 100, "stop_sequences": []any{"END"}, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "stop_sequences",
		},
		{
			name:      "top_k",
			body:      map[string]any{"model": "gpt-5", "max_tokens": 100, "top_k": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "top_k",
		},
		{
			name: "server_web_search_tool",
			body: map[string]any{
				"model":      "gpt-5",
				"max_tokens": 100,
				"tools":      []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}},
				"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
			},
			wantField: "tools.web_search_20250305",
		},
		{
			name:      "mcp_servers",
			body:      map[string]any{"model": "gpt-5", "max_tokens": 100, "mcp_servers": []any{}, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "mcp_servers",
		},
		{
			name:      "unknown_top_level",
			body:      map[string]any{"model": "gpt-5", "max_tokens": 100, "anthropic_magic": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "anthropic_magic",
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := MessagesToResponses(tc.body)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if !errors.Is(err, ErrRequestTranslation) {
				t.Fatalf("expected error wrapping ErrRequestTranslation, got %v", err)
			}
			var rte *ResponsesTranslationError
			if !errors.As(err, &rte) || rte.StatusCode != http.StatusBadRequest || rte.Field != tc.wantField {
				t.Fatalf("expected *ResponsesTranslationError with field=%q, got %T: %+v", tc.wantField, err, rte)
			}
		})
	}
}
