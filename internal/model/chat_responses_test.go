package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestProto1b_ChatToResponsesToolsReasoningAndRoundtrip(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)

	// Turn 1: Chat request with system, user, image_url, function tools, strict downgrade check, and reasoning_effort.
	turn1Chat := map[string]any{
		"model":                 "gpt-5",
		"reasoning_effort":      "high",
		"max_completion_tokens": float64(2048),
		"temperature":           0.5,
		"parallel_tool_calls":   true,
		"response_format": map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "answer_box",
				"strict": true,
				"schema": map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}, "required": []any{"ok"}, "additionalProperties": false},
			},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "lookup_repo",
					"description": "Look up repo info",
					"strict":      true,
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{"repo": map[string]any{"type": "string"}, "optional_branch": map[string]any{"type": "string"}},
						"required":   []any{"repo"}, // incomplete required -> auto-downgrade strict: false + warning!
					},
				},
			},
		},
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "lookup_repo"}},
		"messages": []any{
			map[string]any{"role": "system", "content": "Be concise."},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "Inspect caoergou/tollarch"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/arch.png", "detail": "high"}},
				},
			},
		},
	}

	respReq, warns, err := ChatToResponses(turn1Chat)
	if err != nil {
		t.Fatalf("ChatToResponses failed: %v", err)
	}
	if !slices.Contains(warns, WarnDowngradedIncompatibleStrictSchema) {
		t.Fatalf("expected %s warning, got %v", WarnDowngradedIncompatibleStrictSchema, warns)
	}
	if respReq["instructions"] != "Be concise." {
		t.Fatalf("instructions = %#v", respReq["instructions"])
	}
	if respReq["max_output_tokens"] != 2048 || respReq["store"] != false {
		t.Fatalf("unexpected top-level options: %#v", respReq)
	}
	reasoningCfg, _ := respReq["reasoning"].(map[string]any)
	if reasoningCfg["effort"] != "high" {
		t.Fatalf("expected reasoning.effort=high, got %#v", reasoningCfg)
	}
	tools := respReq["tools"].([]any)
	tool0 := tools[0].(map[string]any)
	if tool0["type"] != "function" || tool0["name"] != "lookup_repo" || tool0["strict"] != false {
		t.Fatalf("unexpected translated tool0: %#v", tool0)
	}
	tc := respReq["tool_choice"].(map[string]any)
	if tc["type"] != "function" || tc["name"] != "lookup_repo" {
		t.Fatalf("unexpected tool_choice: %#v", tc)
	}

	// Simulate Responses upstream non-streaming reply with reasoning (summary + encrypted_content) + text + parallel tool_calls.
	upstreamResp := []byte(`{
		"id": "resp_abc123",
		"object": "response",
		"status": "completed",
		"model": "gpt-5",
		"output": [
			{
				"type": "reasoning",
				"id": "rs_1",
				"summary": [{"type": "summary_text", "text": "Checking repo metadata."}],
				"encrypted_content": "openai_native_cipher_v1"
			},
			{
				"type": "message",
				"id": "msg_1",
				"role": "assistant",
				"content": [{"type": "output_text", "text": "Calling lookup_repo now."}]
			},
			{
				"type": "function_call",
				"id": "fc_1",
				"call_id": "call_repo_1",
				"name": "lookup_repo",
				"arguments": "{\"repo\":\"caoergou/tollarch\"}"
			}
		],
		"usage": {
			"input_tokens": 120,
			"input_tokens_details": {"cached_tokens": 40},
			"output_tokens": 55,
			"output_tokens_details": {"reasoning_tokens": 20}
		}
	}`)

	chatJSON, metered, err := TranslateResponsesToChatResponse(upstreamResp, "gpt-5")
	if err != nil {
		t.Fatalf("TranslateResponsesToChatResponse failed: %v", err)
	}
	if metered["input_tokens"] != 80 || metered["cache_read_tokens"] != 40 || metered["output_tokens"] != 55 {
		t.Fatalf("unexpected metered usage: %#v", metered)
	}

	var chatReply map[string]any
	if err := json.Unmarshal(chatJSON, &chatReply); err != nil {
		t.Fatalf("unmarshal chat completion: %v", err)
	}
	choice := chatReply["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "tool_calls" {
		t.Fatalf("expected finish_reason=tool_calls, got %v", choice["finish_reason"])
	}
	assistantMsg := choice["message"].(map[string]any)
	if assistantMsg["content"] != "Calling lookup_repo now." || assistantMsg["reasoning_content"] != "Checking repo metadata." {
		t.Fatalf("unexpected assistant message: %#v", assistantMsg)
	}
	calls := assistantMsg["tool_calls"].([]any)
	if len(calls) != 1 || calls[0].(map[string]any)["id"] != "call_repo_1" {
		t.Fatalf("unexpected tool_calls: %#v", calls)
	}
	usageMap := chatReply["usage"].(map[string]any)
	if usageMap["prompt_tokens"] != float64(120) || usageMap["completion_tokens"] != float64(55) || usageMap["total_tokens"] != float64(175) {
		t.Fatalf("unexpected chat usage: %#v", usageMap)
	}
	if usageMap["prompt_tokens_details"].(map[string]any)["cached_tokens"] != float64(40) {
		t.Fatalf("missing cached_tokens: %#v", usageMap)
	}
	if usageMap["completion_tokens_details"].(map[string]any)["reasoning_tokens"] != float64(20) {
		t.Fatalf("missing reasoning_tokens: %#v", usageMap)
	}

	// Turn 2 (same model gpt-5): assistant message + tool result -> unwraps encrypted_content losslessly!
	turn2SameModel := map[string]any{
		"model": "gpt-5",
		"messages": []any{
			map[string]any{"role": "user", "content": "Inspect caoergou/tollarch"},
			assistantMsg,
			map[string]any{"role": "tool", "tool_call_id": "call_repo_1", "content": `{"stars":100}`},
		},
	}
	turn2RespReq, warns2, err := ChatToResponses(turn2SameModel)
	if err != nil {
		t.Fatalf("Turn 2 ChatToResponses failed: %v", err)
	}
	if len(warns2) != 0 {
		t.Fatalf("expected 0 warnings on same-model Turn 2, got %v", warns2)
	}
	input2 := turn2RespReq["input"].([]any)
	var foundRestoredCipher bool
	var foundToolOutput bool
	for _, rawItem := range input2 {
		it := rawItem.(map[string]any)
		if it["type"] == "reasoning" && it["encrypted_content"] == "openai_native_cipher_v1" {
			foundRestoredCipher = true
		}
		if it["type"] == "function_call_output" && it["call_id"] == "call_repo_1" && it["output"] == `{"stars":100}` {
			foundToolOutput = true
		}
	}
	if !foundRestoredCipher || !foundToolOutput {
		t.Fatalf("Turn 2 missing restored encrypted_content or function_call_output: %#v", input2)
	}

	// Turn 2 failover to a different model (o3): strips foreign encrypted_content cleanly with warning!
	turn2Switched := map[string]any{
		"model": "o3",
		"messages": []any{
			map[string]any{"role": "user", "content": "Inspect caoergou/tollarch"},
			assistantMsg,
			map[string]any{"role": "tool", "tool_call_id": "call_repo_1", "content": `{"stars":100}`},
		},
	}
	turn2SwitchedReq, warnsSwitched, err := ChatToResponses(turn2Switched)
	if err != nil {
		t.Fatalf("Turn 2 model-switched ChatToResponses failed: %v", err)
	}
	if !slices.Contains(warnsSwitched, WarnStrippedForeignReasoningEnvelope) {
		t.Fatalf("expected %s on model switch, got %v", WarnStrippedForeignReasoningEnvelope, warnsSwitched)
	}
	for _, rawItem := range turn2SwitchedReq["input"].([]any) {
		it := rawItem.(map[string]any)
		if it["type"] == "reasoning" && it["encrypted_content"] != nil {
			t.Fatalf("leaked foreign encrypted_content to switched model: %#v", it)
		}
	}
}

func TestProto1b_StreamDeltasToolCallsReasoningAndUsage(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_stream_1","status":"in_progress"}}`,
		``,
		`event: response.reasoning_summary_text.delta`,
		`data: {"type":"response.reasoning_summary_text.delta","sequence_number":1,"item_id":"rs_0","output_index":0,"delta":"Thinking..."}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","sequence_number":2,"output_index":0,"item":{"type":"reasoning","id":"rs_0","summary":[{"type":"summary_text","text":"Thinking..."}],"encrypted_content":"enc_stream_blob"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","output_index":1,"delta":"Hello "}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_1","output_index":1,"delta":"world!"}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","sequence_number":5,"output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_a","name":"get_weather","arguments":""}}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","sequence_number":6,"output_index":3,"item":{"type":"function_call","id":"fc_2","call_id":"call_b","name":"get_time","arguments":""}}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","sequence_number":7,"item_id":"fc_1","output_index":2,"delta":"{\"city\":"}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","sequence_number":8,"item_id":"fc_2","output_index":3,"delta":"{\"tz\":\"UTC\"}"}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","sequence_number":9,"item_id":"fc_1","output_index":2,"delta":"\"SG\"}"}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","sequence_number":10,"output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"call_a","name":"get_weather","arguments":"{\"city\":\"SG\"}"}}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","sequence_number":11,"output_index":3,"item":{"type":"function_call","id":"fc_2","call_id":"call_b","name":"get_time","arguments":"{\"tz\":\"UTC\"}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","sequence_number":12,"response":{"id":"resp_stream_1","status":"completed","usage":{"input_tokens":60,"input_tokens_details":{"cached_tokens":10},"output_tokens":30,"output_tokens_details":{"reasoning_tokens":12}}}}`,
		``,
		``,
	}, "\n")

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	defer up.Close()

	chatBody := map[string]any{
		"model":          "gpt-5",
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
		"messages":       []any{map[string]any{"role": "user", "content": "weather and time"}},
	}
	rec := httptest.NewRecorder()
	u, status, err := ProxyChatViaResponses(context.Background(), responsesManifest(up.URL), "gpt-5", chatBody, http.Header{}, rec)
	if err != nil || status != 200 {
		t.Fatalf("ProxyChatViaResponses failed: status=%d err=%v body=%s", status, err, rec.Body.String())
	}
	if u["input_tokens"] != 50 || u["cache_read_tokens"] != 10 || u["output_tokens"] != 30 {
		t.Fatalf("unexpected metered usage: %#v", u)
	}

	raw := rec.Body.String()
	if !strings.HasSuffix(raw, "data: [DONE]\n\n") {
		t.Fatalf("expected stream to end with data: [DONE], got:\n%s", raw)
	}

	var textBuf, reasonBuf strings.Builder
	toolArgs := map[int]string{}
	toolIDs := map[int]string{}
	var finishReason string
	var sawEncryptedEnvelope, sawUsageChunk bool

	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk); err != nil {
			t.Fatalf("invalid chat chunk JSON (%s): %v", line, err)
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 0 {
			if usage, ok := chunk["usage"].(map[string]any); ok {
				sawUsageChunk = true
				if usage["prompt_tokens"] != float64(60) || usage["completion_tokens"] != float64(30) {
					t.Fatalf("unexpected stream usage chunk: %#v", usage)
				}
				if usage["completion_tokens_details"].(map[string]any)["reasoning_tokens"] != float64(12) {
					t.Fatalf("missing reasoning_tokens in stream usage chunk: %#v", usage)
				}
			}
			continue
		}
		c0 := choices[0].(map[string]any)
		if fr, ok := c0["finish_reason"].(string); ok && fr != "" {
			finishReason = fr
		}
		delta, _ := c0["delta"].(map[string]any)
		if s, ok := delta["content"].(string); ok {
			textBuf.WriteString(s)
		}
		if s, ok := delta["reasoning_content"].(string); ok {
			reasonBuf.WriteString(s)
		}
		if details, ok := delta["reasoning_details"].([]any); ok {
			for _, d := range details {
				dm := d.(map[string]any)
				if dm["type"] == "reasoning.encrypted" && IsReasoningEnvelope(dm["data"].(string)) {
					sawEncryptedEnvelope = true
				}
			}
		}
		if tcs, ok := delta["tool_calls"].([]any); ok {
			for _, rawTC := range tcs {
				tc := rawTC.(map[string]any)
				idx := int(tc["index"].(float64))
				if id, ok := tc["id"].(string); ok && id != "" {
					toolIDs[idx] = id
				}
				if fn, ok := tc["function"].(map[string]any); ok {
					if a, ok := fn["arguments"].(string); ok {
						toolArgs[idx] += a
					}
				}
			}
		}
	}

	if textBuf.String() != "Hello world!" || reasonBuf.String() != "Thinking..." {
		t.Fatalf("reconstructed text=%q reasoning=%q", textBuf.String(), reasonBuf.String())
	}
	if toolIDs[0] != "call_a" || toolArgs[0] != `{"city":"SG"}` || toolIDs[1] != "call_b" || toolArgs[1] != `{"tz":"UTC"}` {
		t.Fatalf("reconstructed tools: ids=%v args=%v", toolIDs, toolArgs)
	}
	if finishReason != "tool_calls" || !sawEncryptedEnvelope || !sawUsageChunk {
		t.Fatalf("finish=%q sawEnvelope=%v sawUsage=%v", finishReason, sawEncryptedEnvelope, sawUsageChunk)
	}
}

func TestProto1b_UntranslatableFailsClosed(t *testing.T) {
	badCases := []struct {
		name      string
		body      map[string]any
		wantField string
	}{
		{
			name:      "logprobs",
			body:      map[string]any{"model": "gpt-5", "logprobs": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "logprobs",
		},
		{
			name:      "n_greater_than_1",
			body:      map[string]any{"model": "gpt-5", "n": float64(2), "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "n",
		},
		{
			name:      "stop_sequences",
			body:      map[string]any{"model": "gpt-5", "stop": []any{"STOP"}, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "stop",
		},
		{
			name:      "logit_bias",
			body:      map[string]any{"model": "gpt-5", "logit_bias": map[string]any{"10": 1}, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "logit_bias",
		},
		{
			name:      "audio_modality",
			body:      map[string]any{"model": "gpt-5", "modalities": []any{"text", "audio"}, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "modalities",
		},
		{
			name:      "unknown_field",
			body:      map[string]any{"model": "gpt-5", "custom_vendor_knob": 123, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			wantField: "custom_vendor_knob",
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ChatToResponses(tc.body)
			if err == nil {
				t.Fatalf("expected error for untranslatable field %s", tc.wantField)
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
