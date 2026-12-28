package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type parsedSSEEvent struct {
	Event string
	Data  map[string]any
}

func parseResponsesSSE(t *testing.T, raw string) []parsedSSEEvent {
	t.Helper()
	var events []parsedSSEEvent
	blocks := strings.Split(strings.TrimSpace(raw), "\n\n")
	for _, blk := range blocks {
		blk = strings.TrimSpace(blk)
		if blk == "" {
			continue
		}
		var evName, dataStr string
		for _, line := range strings.Split(blk, "\n") {
			if after, ok := strings.CutPrefix(line, "event:"); ok {
				evName = strings.TrimSpace(after)
			} else if after, ok := strings.CutPrefix(line, "data:"); ok {
				dataStr = strings.TrimSpace(after)
			}
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(dataStr), &payload); err != nil {
			t.Fatalf("invalid SSE JSON for event %q: %v (%s)", evName, err, dataStr)
		}
		if payload["type"] != evName {
			t.Fatalf("SSE event name %q != payload type %v", evName, payload["type"])
		}
		events = append(events, parsedSSEEvent{Event: evName, Data: payload})
	}
	return events
}

// Check key: thinking_signature_roundtrip
func TestProto1d_ThinkingSignatureRoundtrip(t *testing.T) {
	const origThinking = "Let me check the files first using shell."
	const origSignature = "EqoBCkYIARgCKkD/sig+exact/base64+value=="
	const origRedacted = "redacted_opaque_payload_123"

	// Turn 1: Anthropic Messages response with thinking + signature + redacted_thinking + tool_use.
	anthropicResp := []byte(`{
		"id": "msg_turn1",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4-5",
		"content": [
			{"type": "thinking", "thinking": "` + origThinking + `", "signature": "` + origSignature + `"},
			{"type": "redacted_thinking", "data": "` + origRedacted + `"},
			{"type": "tool_use", "id": "toolu_01", "name": "shell", "input": {"cmd": "ls -la"}}
		],
		"stop_reason": "tool_use",
		"usage": {"input_tokens": 50, "output_tokens": 40}
	}`)

	respJSON, _, err := TranslateMessagesToResponsesResponse(anthropicResp, "claude-sonnet-4-5", nil)
	if err != nil {
		t.Fatalf("TranslateMessagesToResponsesResponse failed: %v", err)
	}

	var respObj map[string]any
	if err := json.Unmarshal(respJSON, &respObj); err != nil {
		t.Fatalf("unmarshal responses output: %v", err)
	}
	output, _ := respObj["output"].([]any)
	if len(output) != 3 {
		t.Fatalf("expected 3 output items, got %d: %#v", len(output), output)
	}

	reasoningItem1 := output[0].(map[string]any)
	if reasoningItem1["type"] != "reasoning" {
		t.Fatalf("expected reasoning item, got %#v", reasoningItem1)
	}
	enc1, _ := reasoningItem1["encrypted_content"].(string)
	if enc1 == "" {
		t.Fatalf("expected non-empty encrypted_content on thinking reasoning item")
	}

	reasoningItem2 := output[1].(map[string]any)
	enc2, _ := reasoningItem2["encrypted_content"].(string)
	if enc2 == "" {
		t.Fatalf("expected non-empty encrypted_content on redacted_thinking reasoning item")
	}

	fcItem := output[2].(map[string]any)
	if fcItem["type"] != "function_call" || fcItem["call_id"] != "toolu_01" {
		t.Fatalf("unexpected function_call item: %#v", fcItem)
	}

	// Turn 2: Codex sends back the reasoning items + function_call + function_call_output.
	turn2Req := map[string]any{
		"model":             "claude-sonnet-4-5",
		"max_output_tokens": float64(4096),
		"instructions":      "You are a coding assistant.",
		"tools": []any{
			map[string]any{"type": "function", "name": "shell", "parameters": map[string]any{"type": "object"}},
		},
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "list files"},
			reasoningItem1,
			reasoningItem2,
			fcItem,
			map[string]any{"type": "function_call_output", "call_id": "toolu_01", "output": "main.go\nREADME.md"},
		},
	}

	translated, _, err := TranslateResponsesToMessagesRequest(turn2Req, "claude-sonnet-4-5", ResponsesToMessagesOptions{})
	if err != nil {
		t.Fatalf("Turn 2 TranslateResponsesToMessagesRequest failed: %v", err)
	}

	msgs := translated["messages"].([]map[string]any)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 merged messages (user, assistant, user), got %d: %#v", len(msgs), msgs)
	}
	if msgs[1]["role"] != "assistant" {
		t.Fatalf("expected assistant at index 1, got %v", msgs[1]["role"])
	}
	assistantBlocks := msgs[1]["content"].([]map[string]any)
	if len(assistantBlocks) != 3 {
		t.Fatalf("expected 3 blocks in assistant turn, got %d: %#v", len(assistantBlocks), assistantBlocks)
	}
	if assistantBlocks[0]["type"] != "thinking" || assistantBlocks[0]["thinking"] != origThinking || assistantBlocks[0]["signature"] != origSignature {
		t.Fatalf("thinking block mismatch after roundtrip: %#v", assistantBlocks[0])
	}
	if assistantBlocks[1]["type"] != "redacted_thinking" || assistantBlocks[1]["data"] != origRedacted {
		t.Fatalf("redacted_thinking block mismatch after roundtrip: %#v", assistantBlocks[1])
	}
	if assistantBlocks[2]["type"] != "tool_use" || assistantBlocks[2]["id"] != "toolu_01" {
		t.Fatalf("tool_use block mismatch: %#v", assistantBlocks[2])
	}
}

// Check key: prompt_cache_hit_on_turn2
func TestProto1d_PromptCacheHitOnTurn2(t *testing.T) {
	tools := []any{
		map[string]any{"type": "function", "name": "read_file", "parameters": map[string]any{"type": "object"}},
		map[string]any{"type": "function", "name": "write_file", "parameters": map[string]any{"type": "object"}},
	}

	turn1 := map[string]any{
		"model":             "claude-sonnet-4-5",
		"max_output_tokens": float64(2048),
		"instructions":      "Always check a < b && c > d.",
		"tools":             tools,
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "Inspect repo"},
		},
	}

	turn2 := map[string]any{
		"model":             "claude-sonnet-4-5",
		"max_output_tokens": float64(2048),
		"instructions":      "Always check a < b && c > d.",
		"tools":             tools,
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "Inspect repo"},
			map[string]any{"type": "message", "role": "assistant", "content": "I inspected the repo."},
			map[string]any{"type": "message", "role": "user", "content": "Now run tests"},
		},
	}

	out1, bytes1, err := TranslateResponsesToMessagesRequest(turn1, "claude-sonnet-4-5", ResponsesToMessagesOptions{})
	if err != nil {
		t.Fatalf("turn1 translate failed: %v", err)
	}
	out2, bytes2, err := TranslateResponsesToMessagesRequest(turn2, "claude-sonnet-4-5", ResponsesToMessagesOptions{})
	if err != nil {
		t.Fatalf("turn2 translate failed: %v", err)
	}

	// Deterministic JSON without HTML escaping.
	if !strings.Contains(string(bytes1), "a < b && c > d") {
		t.Fatalf("expected unescaped HTML characters in deterministic JSON, got: %s", string(bytes1))
	}
	_, bytes1Again, err := TranslateResponsesToMessagesRequest(turn1, "claude-sonnet-4-5", ResponsesToMessagesOptions{})
	if err != nil || !bytes.Equal(bytes1, bytes1Again) {
		t.Fatalf("expected byte-identical deterministic JSON across calls")
	}

	ephemeral := map[string]any{"type": "ephemeral"}

	// Verify breakpoints on Turn 2: tools[-1], system[-1], and last stable historical user message (msgs[0]).
	out2Tools := out2["tools"].([]map[string]any)
	if out2Tools[0]["cache_control"] != nil {
		t.Fatalf("did not expect cache_control on first tool")
	}
	if !reflect.DeepEqual(out2Tools[1]["cache_control"], ephemeral) {
		t.Fatalf("expected cache_control on last tool, got %#v", out2Tools[1]["cache_control"])
	}
	out2Sys := out2["system"].([]map[string]any)
	if !reflect.DeepEqual(out2Sys[len(out2Sys)-1]["cache_control"], ephemeral) {
		t.Fatalf("expected cache_control on last system block, got %#v", out2Sys)
	}
	out2Msgs := out2["messages"].([]map[string]any)
	histUserBlocks := out2Msgs[0]["content"].([]map[string]any)
	if !reflect.DeepEqual(histUserBlocks[len(histUserBlocks)-1]["cache_control"], ephemeral) {
		t.Fatalf("expected cache_control on last historical user message, got %#v", histUserBlocks)
	}
	latestUserBlocks := out2Msgs[2]["content"].([]map[string]any)
	if latestUserBlocks[len(latestUserBlocks)-1]["cache_control"] != nil {
		t.Fatalf("did not expect cache_control on current uncached user turn, got %#v", latestUserBlocks)
	}

	// Verify Turn 1 and Turn 2 share identical tools, system, and user_1 blocks (prefix stability).
	out1ToolsJSON, _ := CanonicalMarshal(out1["tools"])
	out2ToolsJSON, _ := CanonicalMarshal(out2["tools"])
	if !bytes.Equal(out1ToolsJSON, out2ToolsJSON) {
		t.Fatalf("tools prefix drifted between turn 1 and turn 2")
	}
	out1SysJSON, _ := CanonicalMarshal(out1["system"])
	out2SysJSON, _ := CanonicalMarshal(out2["system"])
	if !bytes.Equal(out1SysJSON, out2SysJSON) {
		t.Fatalf("system prefix drifted between turn 1 and turn 2")
	}
	out1User1JSON, _ := CanonicalMarshal(out1["messages"].([]map[string]any)[0])
	out2User1JSON, _ := CanonicalMarshal(out2Msgs[0])
	if !bytes.Equal(out1User1JSON, out2User1JSON) {
		t.Fatalf("user_1 prefix drifted between turn 1 and turn 2:\n%s\nvs\n%s", out1User1JSON, out2User1JSON)
	}
	_ = bytes2

	// Verify AutoCacheBreakpoints = false disables all cache_control breakpoints.
	disable := false
	outNoCache, _, err := TranslateResponsesToMessagesRequest(turn2, "claude-sonnet-4-5", ResponsesToMessagesOptions{
		AutoCacheBreakpoints: &disable,
	})
	if err != nil {
		t.Fatalf("translate with disabled cache failed: %v", err)
	}
	noCacheBytes, _ := CanonicalMarshal(outNoCache)
	if strings.Contains(string(noCacheBytes), "cache_control") {
		t.Fatalf("expected no cache_control when AutoCacheBreakpoints=false, got: %s", string(noCacheBytes))
	}

	// Verify Turn 2 Anthropic usage -> Responses usage mapping (cache_read_input_tokens -> cached_tokens).
	turn2AnthropicResp := []byte(`{
		"id": "msg_turn2",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4-5",
		"content": [{"type": "text", "text": "All tests passed."}],
		"stop_reason": "end_turn",
		"usage": {
			"input_tokens": 120,
			"cache_creation_input_tokens": 300,
			"cache_read_input_tokens": 1500,
			"output_tokens": 80
		}
	}`)
	respBytes, metered, err := TranslateMessagesToResponsesResponse(turn2AnthropicResp, "claude-sonnet-4-5", nil)
	if err != nil {
		t.Fatalf("TranslateMessagesToResponsesResponse failed: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	usage := resp["usage"].(map[string]any)
	if usage["input_tokens"] != float64(1920) {
		t.Fatalf("expected input_tokens=1920 (120+300+1500), got %v", usage["input_tokens"])
	}
	if usage["output_tokens"] != float64(80) {
		t.Fatalf("expected output_tokens=80, got %v", usage["output_tokens"])
	}
	if usage["total_tokens"] != float64(2000) {
		t.Fatalf("expected total_tokens=2000, got %v", usage["total_tokens"])
	}
	details := usage["input_tokens_details"].(map[string]any)
	if details["cached_tokens"] != float64(1500) {
		t.Fatalf("expected cached_tokens=1500, got %v", details["cached_tokens"])
	}
	if metered["cache_read_tokens"] != 1500 || metered["output_tokens"] != 80 {
		t.Fatalf("unexpected metered pricing.Usage: %#v", metered)
	}
}

// Check key: custom_tool_apply_patch_roundtrip
func TestProto1d_CustomToolApplyPatchRoundtrip(t *testing.T) {
	patchText := "*** Begin Patch\n*** Update File: main.go\n@@\n-if x < 1\n+if x < 2 && y > 0\n*** End Patch"

	// 1. Request translation: custom tool definition + custom_tool_call + custom_tool_call_output.
	reqBody := map[string]any{
		"model":             "claude-sonnet-4-5",
		"max_output_tokens": float64(4096),
		"tools": []any{
			map[string]any{"type": "custom", "name": "apply_patch", "description": "Apply unified patch"},
		},
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "Fix condition"},
			map[string]any{"type": "custom_tool_call", "call_id": "call_p1", "name": "apply_patch", "input": patchText},
			map[string]any{"type": "custom_tool_call_output", "call_id": "call_p1", "output": "Patch applied cleanly."},
		},
	}

	translated, _, err := TranslateResponsesToMessagesRequest(reqBody, "claude-sonnet-4-5", ResponsesToMessagesOptions{})
	if err != nil {
		t.Fatalf("TranslateResponsesToMessagesRequest failed: %v", err)
	}
	tools := translated["tools"].([]map[string]any)
	if len(tools) != 1 || tools[0]["name"] != "apply_patch" {
		t.Fatalf("unexpected translated tools: %#v", tools)
	}
	schema := tools[0]["input_schema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	if props["input"] == nil {
		t.Fatalf("expected single string input property on custom tool schema: %#v", schema)
	}

	msgs := translated["messages"].([]map[string]any)
	assistantBlocks := msgs[1]["content"].([]map[string]any)
	if assistantBlocks[0]["type"] != "tool_use" || assistantBlocks[0]["name"] != "apply_patch" {
		t.Fatalf("expected tool_use for custom_tool_call: %#v", assistantBlocks[0])
	}
	if assistantBlocks[0]["input"].(map[string]any)["input"] != patchText {
		t.Fatalf("custom_tool_call input mismatch: %#v", assistantBlocks[0]["input"])
	}
	toolResultBlocks := msgs[2]["content"].([]map[string]any)
	if toolResultBlocks[0]["type"] != "tool_result" || toolResultBlocks[0]["tool_use_id"] != "call_p1" || toolResultBlocks[0]["content"] != "Patch applied cleanly." {
		t.Fatalf("custom_tool_call_output mismatch: %#v", toolResultBlocks[0])
	}

	// 2. Non-streaming response translation: Anthropic tool_use -> Responses custom_tool_call.
	patchJSONBytes, _ := json.Marshal(map[string]any{"input": patchText})
	anthropicNonStream := []byte(`{
		"id": "msg_patch_1",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4-5",
		"content": [
			{"type": "tool_use", "id": "toolu_patch", "name": "apply_patch", "input": ` + string(patchJSONBytes) + `}
		],
		"stop_reason": "tool_use",
		"usage": {"input_tokens": 100, "output_tokens": 50}
	}`)

	customSet := map[string]bool{"apply_patch": true}
	respBytes, _, err := TranslateMessagesToResponsesResponse(anthropicNonStream, "claude-sonnet-4-5", customSet)
	if err != nil {
		t.Fatalf("non-stream custom tool translation failed: %v", err)
	}
	var respObj map[string]any
	if err := json.Unmarshal(respBytes, &respObj); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	item := respObj["output"].([]any)[0].(map[string]any)
	if item["type"] != "custom_tool_call" || item["call_id"] != "toolu_patch" || item["name"] != "apply_patch" || item["input"] != patchText {
		t.Fatalf("unexpected non-stream custom_tool_call: %#v", item)
	}

	// 3. Streaming response translation: Anthropic SSE -> Responses custom_tool_call events.
	part1, _ := json.Marshal(string(patchJSONBytes[:15]))
	part2, _ := json.Marshal(string(patchJSONBytes[15:]))
	sseInput := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_patch_s","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":100,"output_tokens":0}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_patch_s","name":"apply_patch","input":{}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + string(part1) + `}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":` + string(part2) + `}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":35}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
		``,
	}, "\n")

	rec := httptest.NewRecorder()
	stream := NewMessagesToResponsesStream(rec, "claude-sonnet-4-5", customSet)
	if _, err := stream.Consume(strings.NewReader(sseInput)); err != nil {
		t.Fatalf("stream Consume failed: %v", err)
	}
	events := parseResponsesSSE(t, rec.Body.String())

	var sawDelta, sawDone, sawCompleted bool
	for _, ev := range events {
		switch ev.Event {
		case "response.custom_tool_call_input.delta":
			if ev.Data["delta"] == patchText {
				sawDelta = true
			}
		case "response.output_item.done":
			doneItem := ev.Data["item"].(map[string]any)
			if doneItem["type"] == "custom_tool_call" && doneItem["input"] == patchText && doneItem["call_id"] == "toolu_patch_s" {
				sawDone = true
			}
		case "response.completed":
			sawCompleted = true
		}
	}
	if !sawDelta || !sawDone || !sawCompleted {
		t.Fatalf("missing custom_tool_call SSE events: sawDelta=%v sawDone=%v sawCompleted=%v\nraw:\n%s", sawDelta, sawDone, sawCompleted, rec.Body.String())
	}
}

// Check key: max_tokens_required
func TestProto1d_MaxTokensRequired(t *testing.T) {
	base := map[string]any{
		"model": "claude-sonnet-4-5",
		"input": "hello",
	}

	// 1. Missing both max_output_tokens and FallbackMaxTokens -> 400 max_tokens_required.
	_, _, err := TranslateResponsesToMessagesRequest(base, "claude-sonnet-4-5", ResponsesToMessagesOptions{})
	if err == nil {
		t.Fatalf("expected 400 error when both max_output_tokens and FallbackMaxTokens are missing")
	}
	var trErr *ResponsesTranslationError
	if !errors.As(err, &trErr) {
		t.Fatalf("expected *ResponsesTranslationError, got %T: %v", err, err)
	}
	if !errors.Is(err, ErrRequestTranslation) {
		t.Fatalf("expected error to wrap ErrRequestTranslation")
	}
	if trErr.StatusCode != http.StatusBadRequest || trErr.Code != "max_tokens_required" || trErr.Field != "max_output_tokens" {
		t.Fatalf("unexpected translation error: %+v", trErr)
	}

	// 2. FallbackMaxTokens used when max_output_tokens is omitted.
	out, _, err := TranslateResponsesToMessagesRequest(base, "claude-sonnet-4-5", ResponsesToMessagesOptions{FallbackMaxTokens: 8192})
	if err != nil {
		t.Fatalf("expected fallback max_tokens to succeed, got %v", err)
	}
	if out["max_tokens"] != 8192 {
		t.Fatalf("expected max_tokens=8192, got %v", out["max_tokens"])
	}

	// 3. Explicit max_output_tokens overrides FallbackMaxTokens.
	explicit := map[string]any{
		"model":             "claude-sonnet-4-5",
		"input":             "hello",
		"max_output_tokens": float64(512),
	}
	outExplicit, _, err := TranslateResponsesToMessagesRequest(explicit, "claude-sonnet-4-5", ResponsesToMessagesOptions{FallbackMaxTokens: 8192})
	if err != nil {
		t.Fatalf("expected explicit max_output_tokens to succeed, got %v", err)
	}
	if outExplicit["max_tokens"] != 512 {
		t.Fatalf("expected max_tokens=512, got %v", outExplicit["max_tokens"])
	}
}

// Check key: stream_and_error_format
func TestProto1d_StreamAndErrorFormat(t *testing.T) {
	// 1. Full SSE stream: thinking + signature + text + function_call + usage + completed.
	sse := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_stream_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":80,"cache_creation_input_tokens":20,"cache_read_input_tokens":200,"output_tokens":0}}}`,
		``,
		`event: ping`,
		`data: {"type":"ping"}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Step 1: inspect."}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_part_1"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"_part_2"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Checking "}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"files."}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":1}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_99","name":"shell","input":{}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"cmd\":"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"pwd\"}"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":2}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":45}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
		``,
	}, "\n")

	rec := httptest.NewRecorder()
	stream := NewMessagesToResponsesStream(rec, "claude-sonnet-4-5", nil)
	usage, err := stream.Consume(strings.NewReader(sse))
	if err != nil {
		t.Fatalf("stream Consume failed: %v", err)
	}
	if usage["cache_read_tokens"] != 200 || usage["output_tokens"] != 45 {
		t.Fatalf("unexpected metered usage: %#v", usage)
	}

	events := parseResponsesSSE(t, rec.Body.String())
	if len(events) == 0 {
		t.Fatalf("expected SSE events")
	}
	for i, ev := range events {
		if int(ev.Data["sequence_number"].(float64)) != i {
			t.Fatalf("expected sequence_number %d at event %d (%s), got %v", i, i, ev.Event, ev.Data["sequence_number"])
		}
	}
	if events[0].Event != "response.created" {
		t.Fatalf("expected first event response.created, got %s", events[0].Event)
	}
	last := events[len(events)-1]
	if last.Event != "response.completed" {
		t.Fatalf("expected terminal event response.completed, got %s", last.Event)
	}
	resp := last.Data["response"].(map[string]any)
	respUsage := resp["usage"].(map[string]any)
	if respUsage["input_tokens"] != float64(300) || respUsage["output_tokens"] != float64(45) {
		t.Fatalf("unexpected terminal usage: %#v", respUsage)
	}
	if respUsage["input_tokens_details"].(map[string]any)["cached_tokens"] != float64(200) {
		t.Fatalf("unexpected cached_tokens: %#v", respUsage)
	}

	// Verify thinking signature from streaming roundtrips cleanly.
	outItems := resp["output"].([]any)
	if len(outItems) != 3 {
		t.Fatalf("expected 3 output items in completed response, got %d", len(outItems))
	}
	rsItem := outItems[0].(map[string]any)
	env, ok := decodeThinkingEnvelope(rsItem["encrypted_content"].(string))
	if !ok || env.Thinking != "Step 1: inspect." || env.Signature != "sig_part_1_part_2" {
		t.Fatalf("stream thinking signature envelope mismatch: %+v", env)
	}

	// 2. max_tokens stop_reason -> response.incomplete.
	maxTokSSE := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_inc_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":16}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
		``,
	}, "\n")
	incRec := httptest.NewRecorder()
	incStream := NewMessagesToResponsesStream(incRec, "claude-sonnet-4-5", nil)
	if _, err := incStream.Consume(strings.NewReader(maxTokSSE)); err != nil {
		t.Fatalf("incomplete stream Consume failed: %v", err)
	}
	incEvents := parseResponsesSSE(t, incRec.Body.String())
	incLast := incEvents[len(incEvents)-1]
	if incLast.Event != "response.incomplete" {
		t.Fatalf("expected response.incomplete, got %s", incLast.Event)
	}
	incResp := incLast.Data["response"].(map[string]any)
	if incResp["incomplete_details"].(map[string]any)["reason"] != "max_output_tokens" {
		t.Fatalf("expected max_output_tokens reason, got %#v", incResp["incomplete_details"])
	}

	// 3. Stream error event -> response.failed.
	errSSE := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_err_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`,
		``,
		`event: error`,
		`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		``,
		``,
	}, "\n")
	errRec := httptest.NewRecorder()
	errStream := NewMessagesToResponsesStream(errRec, "claude-sonnet-4-5", nil)
	if _, err := errStream.Consume(strings.NewReader(errSSE)); err == nil {
		t.Fatalf("expected non-nil error on Anthropic SSE error event")
	}
	errEvents := parseResponsesSSE(t, errRec.Body.String())
	lastErr := errEvents[len(errEvents)-1]
	if lastErr.Event != "response.failed" {
		t.Fatalf("expected response.failed, got %s", lastErr.Event)
	}
	failedResp := lastErr.Data["response"].(map[string]any)
	failedErr := failedResp["error"].(map[string]any)
	if failedErr["code"] != "server_overloaded" || failedErr["message"] != "Overloaded" {
		t.Fatalf("unexpected response.failed error object: %#v", failedErr)
	}

	// 4. Non-streaming 4xx / 5xx Anthropic error payloads -> Responses error format.
	for _, tc := range []struct {
		status   int
		body     string
		wantType string
		wantCode string
	}{
		{
			status:   http.StatusBadRequest,
			body:     `{"type":"error","error":{"type":"invalid_request_error","message":"bad field"}}`,
			wantType: "invalid_request_error",
			wantCode: "invalid_request_error",
		},
		{
			status:   http.StatusTooManyRequests,
			body:     `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`,
			wantType: "rate_limit_error",
			wantCode: "rate_limit_exceeded",
		},
		{
			status:   http.StatusServiceUnavailable,
			body:     `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`,
			wantType: "server_error",
			wantCode: "server_overloaded",
		},
	} {
		out := TranslateAnthropicErrorToResponsesError(tc.status, []byte(tc.body))
		var parsed map[string]any
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal error output: %v", err)
		}
		errObj := parsed["error"].(map[string]any)
		if errObj["type"] != tc.wantType || errObj["code"] != tc.wantCode {
			t.Fatalf("status %d: got type=%v code=%v, want type=%s code=%s", tc.status, errObj["type"], errObj["code"], tc.wantType, tc.wantCode)
		}
	}
}

// Check key: unsupported_features
func TestProto1d_UnsupportedFeatures(t *testing.T) {
	cases := []struct {
		name      string
		body      map[string]any
		wantField string
	}{
		{
			name: "previous_response_id",
			body: map[string]any{
				"model":                "claude-sonnet-4-5",
				"max_output_tokens":    float64(1024),
				"previous_response_id": "resp_123",
				"input":                "continue",
			},
			wantField: "previous_response_id",
		},
		{
			name: "conversation",
			body: map[string]any{
				"model":             "claude-sonnet-4-5",
				"max_output_tokens": float64(1024),
				"conversation":      "conv_123",
				"input":             "continue",
			},
			wantField: "conversation",
		},
		{
			name: "background_true",
			body: map[string]any{
				"model":             "claude-sonnet-4-5",
				"max_output_tokens": float64(1024),
				"background":        true,
				"input":             "run async",
			},
			wantField: "background",
		},
		{
			name: "tool_web_search",
			body: map[string]any{
				"model":             "claude-sonnet-4-5",
				"max_output_tokens": float64(1024),
				"tools":             []any{map[string]any{"type": "web_search"}},
				"input":             "search",
			},
			wantField: "tools.web_search",
		},
		{
			name: "tool_web_search_preview",
			body: map[string]any{
				"model":             "claude-sonnet-4-5",
				"max_output_tokens": float64(1024),
				"tools":             []any{map[string]any{"type": "web_search_preview"}},
				"input":             "search",
			},
			wantField: "tools.web_search_preview",
		},
		{
			name: "tool_file_search",
			body: map[string]any{
				"model":             "claude-sonnet-4-5",
				"max_output_tokens": float64(1024),
				"tools":             []any{map[string]any{"type": "file_search"}},
				"input":             "search files",
			},
			wantField: "tools.file_search",
		},
		{
			name: "tool_code_interpreter",
			body: map[string]any{
				"model":             "claude-sonnet-4-5",
				"max_output_tokens": float64(1024),
				"tools":             []any{map[string]any{"type": "code_interpreter"}},
				"input":             "run python",
			},
			wantField: "tools.code_interpreter",
		},
		{
			name: "tool_computer_use_preview",
			body: map[string]any{
				"model":             "claude-sonnet-4-5",
				"max_output_tokens": float64(1024),
				"tools":             []any{map[string]any{"type": "computer_use_preview"}},
				"input":             "click button",
			},
			wantField: "tools.computer_use_preview",
		},
		{
			name: "compaction_item",
			body: map[string]any{
				"model":             "claude-sonnet-4-5",
				"max_output_tokens": float64(1024),
				"input": []any{
					map[string]any{"type": "compaction", "encrypted_content": "opaque"},
					map[string]any{"type": "message", "role": "user", "content": "hi"},
				},
			},
			wantField: "compaction",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := TranslateResponsesToMessagesRequest(tc.body, "claude-sonnet-4-5", ResponsesToMessagesOptions{})
			if err == nil {
				t.Fatalf("expected 400 error for %s", tc.name)
			}
			var trErr *ResponsesTranslationError
			if !errors.As(err, &trErr) {
				t.Fatalf("expected *ResponsesTranslationError, got %T: %v", err, err)
			}
			if trErr.StatusCode != http.StatusBadRequest {
				t.Fatalf("expected status 400, got %d", trErr.StatusCode)
			}
			if trErr.Field != tc.wantField {
				t.Fatalf("expected field %q, got %q (err: %v)", tc.wantField, trErr.Field, err)
			}
			if tc.name == "compaction_item" && !strings.Contains(strings.ToLower(trErr.Message), "local compaction") {
				t.Fatalf("expected compaction error to advise local compaction, got: %s", trErr.Message)
			}
			// Verify structured Responses error JSON body includes param.
			var errResp map[string]any
			if err := json.Unmarshal(trErr.ToResponsesErrorBody(), &errResp); err != nil {
				t.Fatalf("invalid ToResponsesErrorBody: %v", err)
			}
			if errResp["error"].(map[string]any)["param"] != tc.wantField {
				t.Fatalf("expected error.param=%q, got %#v", tc.wantField, errResp)
			}
		})
	}

	// Sanity: background: false is allowed.
	if _, _, err := TranslateResponsesToMessagesRequest(map[string]any{
		"model":             "claude-sonnet-4-5",
		"max_output_tokens": float64(1024),
		"background":        false,
		"input":             "hello",
	}, "claude-sonnet-4-5", ResponsesToMessagesOptions{}); err != nil {
		t.Fatalf("expected background=false to be allowed, got: %v", err)
	}
}

func TestProto1d_CorruptedEncryptedContentSafeFallback(t *testing.T) {
	t.Parallel()

	corruptCases := []string{
		"not-valid-base64!!!",
		"e30=", // {} missing v/provider/signature
		"eyJ2IjoyLCJwcm92aWRlciI6ImFudGhyb3BpYyJ9",                                                                         // wrong version v=2
		"eyJ2IjoxLCJwcm92aWRlciI6Im9wZW5haSIsInRoaW5raW5nIjoiYSJ9",                                                         // wrong provider
		"eyJ2IjoxLCJwcm92aWRlciI6ImFudGhyb3BpYyIsInR5cGUiOiJ0aGlua2luZyIsInRoaW5raW5nIjoieCIsInNpZ25hdHVyZSI6ImZvcmdlZCJ9", // unsigned legacy base64 envelope must be rejected
	}
	for i, bad := range corruptCases {
		req := map[string]any{
			"model":             "claude-sonnet-4-5",
			"max_output_tokens": 512,
			"input": []any{
				map[string]any{"type": "reasoning", "encrypted_content": bad},
				map[string]any{"role": "user", "content": "hello"},
			},
		}
		translated, _, err := TranslateResponsesToMessagesRequest(req, "claude-sonnet-4-5", ResponsesToMessagesOptions{})
		if err != nil {
			t.Fatalf("case %d: corrupted encrypted_content must degrade safely without error, got %v", i, err)
		}
		msgs, _ := translated["messages"].([]map[string]any)
		if len(msgs) != 1 {
			t.Fatalf("case %d: expected corrupted reasoning item to be skipped leaving 1 user msg, got %d", i, len(msgs))
		}
	}
}

func TestProto1d_StreamEdgeCasesWriteAndEOF(t *testing.T) {
	t.Parallel()

	t.Run("malformed JSON short-circuits Write", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s := NewMessagesToResponsesStream(rec, "claude-sonnet-4-5", nil)
		_, err := s.Write([]byte("data: {malformed-json\n\n"))
		if err == nil {
			t.Fatalf("expected error on malformed SSE JSON")
		}
		// Subsequent Write must immediately return the existing streamErr.
		if _, err2 := s.Write([]byte("data: {\"type\":\"ping\"}\n\n")); err2 == nil {
			t.Fatalf("expected subsequent Write to short-circuit with streamErr")
		}
	})

	t.Run("premature EOF without message_stop emits response.failed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s := NewMessagesToResponsesStream(rec, "claude-sonnet-4-5", nil)
		stream := "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_\",\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":10}}}\n\n"
		_, err := s.Consume(strings.NewReader(stream))
		if err == nil {
			t.Fatalf("expected error on premature EOF without message_stop")
		}
		if !strings.Contains(rec.Body.String(), "event: response.failed") {
			t.Fatalf("expected response.failed event on premature EOF, got: %s", rec.Body.String())
		}
	})

	t.Run("oversized SSE line rejected by Write", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s := NewMessagesToResponsesStream(rec, "claude-sonnet-4-5", nil)
		oversized := bytes.Repeat([]byte("a"), maxMessagesSSEFrameBytes+1)
		if _, err := s.Write(oversized); err == nil {
			t.Fatalf("expected error when SSE write exceeds maxMessagesSSEFrameBytes")
		}
	})
}
