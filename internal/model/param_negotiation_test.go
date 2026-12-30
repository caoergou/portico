package model

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestNegotiateParams_AnthropicThinkingSamplingAutoStrip(t *testing.T) {
	for _, thinkType := range []string{"enabled", "adaptive"} {
		t.Run(thinkType, func(t *testing.T) {
			body := map[string]any{
				"model":       "claude-sonnet-4-5",
				"max_tokens":  4096,
				"thinking":    map[string]any{"type": thinkType, "budget_tokens": 2048},
				"temperature": 0.2,
				"top_p":       0.9,
				"top_k":       40,
			}
			warns := NegotiateParams(body, "anthropic", "anthropic")
			if !slices.Contains(warns, WarnAutoStrippedSamplingParamsForThinking) {
				t.Fatalf("expected %s, got %v", WarnAutoStrippedSamplingParamsForThinking, warns)
			}
			for _, k := range []string{"temperature", "top_p", "top_k"} {
				if _, exists := body[k]; exists {
					t.Fatalf("expected %s stripped when thinking=%s, body=%#v", k, thinkType, body)
				}
			}
		})
	}

	// temperature == 1 without top_p/top_k is valid with thinking and must not be stripped.
	validBody := map[string]any{
		"model":       "claude-sonnet-4-5",
		"max_tokens":  4096,
		"thinking":    map[string]any{"type": "enabled", "budget_tokens": 2048},
		"temperature": float64(1),
	}
	if warns := NegotiateParams(validBody, "anthropic", "anthropic"); len(warns) != 0 || validBody["temperature"] != float64(1) {
		t.Fatalf("temperature=1 should be kept without warning: warns=%v body=%#v", warns, validBody)
	}

	// Disabled thinking keeps temperature / top_p untouched.
	disabledBody := map[string]any{
		"model":       "claude-sonnet-4-5",
		"thinking":    map[string]any{"type": "disabled"},
		"temperature": 0.3,
		"top_p":       0.8,
	}
	if warns := NegotiateParams(disabledBody, "anthropic", "anthropic"); len(warns) != 0 || disabledBody["temperature"] != 0.3 {
		t.Fatalf("disabled thinking should not strip sampling params: warns=%v body=%#v", warns, disabledBody)
	}
}

func TestNegotiateParams_BedrockCacheControlTTLStrip(t *testing.T) {
	body := map[string]any{
		"model": "anthropic.claude-sonnet-4-5-v1:0",
		"tools": []map[string]any{
			{
				"name":          "read_file",
				"input_schema":  map[string]any{"type": "object"},
				"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"},
			},
		},
		"system": []map[string]any{
			{
				"type":          "text",
				"text":          "System prompt",
				"cache_control": map[string]any{"type": "ephemeral", "ttl": "5m"},
			},
		},
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":          "text",
						"text":          "Hello",
						"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"},
					},
				},
			},
		},
	}

	warns := NegotiateParams(body, "anthropic", "bedrock")
	if !slices.Contains(warns, WarnStrippedUnsupportedCacheTTL) {
		t.Fatalf("expected %s, got %v", WarnStrippedUnsupportedCacheTTL, warns)
	}

	ephemeral := map[string]any{"type": "ephemeral"}
	if got := body["tools"].([]map[string]any)[0]["cache_control"]; !reflect.DeepEqual(got, ephemeral) {
		t.Fatalf("tools cache_control = %#v, want %#v", got, ephemeral)
	}
	if got := body["system"].([]map[string]any)[0]["cache_control"]; !reflect.DeepEqual(got, ephemeral) {
		t.Fatalf("system cache_control = %#v, want %#v", got, ephemeral)
	}
	msgBlock := body["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
	if got := msgBlock["cache_control"]; !reflect.DeepEqual(got, ephemeral) {
		t.Fatalf("message cache_control = %#v, want %#v", got, ephemeral)
	}
}

func TestResponsesToMessages_WiresNegotiateParamsWarnings(t *testing.T) {
	var warnings []string
	req := map[string]any{
		"model":             "claude-sonnet-4-5",
		"max_output_tokens": float64(4096),
		"reasoning":         map[string]any{"effort": "medium"},
		"temperature":       0.2,
		"top_p":             0.9,
		"input":             "solve this",
	}
	out, _, err := TranslateResponsesToMessagesRequest(req, "claude-sonnet-4-5", ResponsesToMessagesOptions{
		UpstreamVendor: "bedrock",
		Warnings:       &warnings,
	})
	if err != nil {
		t.Fatalf("TranslateResponsesToMessagesRequest failed: %v", err)
	}
	if out["temperature"] != nil || out["top_p"] != nil {
		t.Fatalf("expected temperature and top_p stripped when reasoning->thinking active: %#v", out)
	}
	if !slices.Contains(warnings, WarnAutoStrippedSamplingParamsForThinking) {
		t.Fatalf("expected %s in warnings, got %v", WarnAutoStrippedSamplingParamsForThinking, warnings)
	}
}

func TestStreamFSM_GeminiSingleChunkThinkingAndFunctionCallsToMessagesAndResponses(t *testing.T) {
	// Single Gemini SSE chunk containing thought + text + 2 functionCalls + thoughtsTokenCount!
	singleChunk := `data: {"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"First think carefully","thought":true},{"text":"Let me check both."},{"functionCall":{"id":"call_a","name":"read_a","args":{"k":1}}},{"functionCall":{"id":"call_b","name":"read_b","args":{"k":2}}}]}}],"usageMetadata":{"promptTokenCount":50,"cachedContentTokenCount":10,"candidatesTokenCount":25,"thoughtsTokenCount":15}}` + "\n\n"

	// 1. Gemini -> Anthropic Messages streaming FSM invariants.
	upMsg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, singleChunk)
	}))
	defer upMsg.Close()

	origMsg := map[string]any{
		"model":      "pool",
		"max_tokens": float64(256),
		"stream":     true,
		"messages":   []any{map[string]any{"role": "user", "content": "check"}},
	}
	gemBody, err := MessagesToGemini(origMsg)
	if err != nil {
		t.Fatal(err)
	}
	recMsg := httptest.NewRecorder()
	uMsg, status, err := ProxyMessagesViaGemini(context.Background(), geminiManifest(upMsg.URL, "k"), "gemini-2.5-pro", gemBody, origMsg, recMsg)
	if err != nil || status != 200 {
		t.Fatalf("ProxyMessagesViaGemini failed: status=%d err=%v body=%s", status, err, recMsg.Body.String())
	}
	if uMsg["output_tokens"] != 40 {
		t.Fatalf("expected metered output_tokens=40 (25+15), got %#v", uMsg)
	}

	msgEvents := parseAnthropicSSE(t, recMsg.Body.String())
	// Verify strict block start -> delta -> stop pairing and monotonic 0..3 indices (thinking=0, text=1, tool_a=2, tool_b=3).
	var seqSummary []string
	for _, ev := range msgEvents {
		switch ev.Event {
		case "content_block_start":
			idx := int(ev.Data["index"].(float64))
			bType := ev.Data["content_block"].(map[string]any)["type"].(string)
			seqSummary = append(seqSummary, fmt.Sprintf("start:%d:%s", idx, bType))
		case "content_block_delta":
			idx := int(ev.Data["index"].(float64))
			dType := ev.Data["delta"].(map[string]any)["type"].(string)
			seqSummary = append(seqSummary, fmt.Sprintf("delta:%d:%s", idx, dType))
		case "content_block_stop":
			idx := int(ev.Data["index"].(float64))
			seqSummary = append(seqSummary, fmt.Sprintf("stop:%d", idx))
		}
	}
	wantMsgSeq := []string{
		"start:0:thinking", "delta:0:thinking_delta", "stop:0",
		"start:1:text", "delta:1:text_delta", "stop:1",
		"start:2:tool_use", "delta:2:input_json_delta", "stop:2",
		"start:3:tool_use", "delta:3:input_json_delta", "stop:3",
	}
	if !reflect.DeepEqual(seqSummary, wantMsgSeq) {
		t.Fatalf("Messages FSM sequence = %v, want %v", seqSummary, wantMsgSeq)
	}

	// 2. Gemini -> OpenAI Responses streaming FSM invariants + thoughtsTokenCount alignment!
	upResp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, singleChunk)
	}))
	defer upResp.Close()

	origResp := map[string]any{"model": "pool", "stream": true, "input": "check"}
	gemRespBody, err := ResponsesToGemini(origResp)
	if err != nil {
		t.Fatal(err)
	}
	recResp := httptest.NewRecorder()
	uResp, status, err := ProxyResponsesViaGemini(context.Background(), geminiManifest(upResp.URL, "k"), "gemini-2.5-pro", gemRespBody, origResp, recResp)
	if err != nil || status != 200 {
		t.Fatalf("ProxyResponsesViaGemini failed: status=%d err=%v body=%s", status, err, recResp.Body.String())
	}
	if uResp["output_tokens"] != 40 {
		t.Fatalf("expected metered output_tokens=40, got %#v", uResp)
	}
	respEvents := parseResponsesSSE(t, recResp.Body.String())

	// Verify sequential start -> delta -> done per item and terminal thoughtsTokenCount in output_tokens_details.reasoning_tokens!
	var fcSeq []string
	var terminalUsage map[string]any
	for _, ev := range respEvents {
		switch ev.Event {
		case "response.output_item.added":
			it := ev.Data["item"].(map[string]any)
			if it["type"] == "function_call" {
				fcSeq = append(fcSeq, "added:"+it["name"].(string))
			}
		case "response.function_call_arguments.delta":
			fcSeq = append(fcSeq, fmt.Sprintf("delta:%.0f", ev.Data["output_index"].(float64)))
		case "response.function_call_arguments.done":
			fcSeq = append(fcSeq, fmt.Sprintf("args_done:%.0f", ev.Data["output_index"].(float64)))
		case "response.output_item.done":
			it := ev.Data["item"].(map[string]any)
			if it["type"] == "function_call" {
				fcSeq = append(fcSeq, "done:"+it["name"].(string))
			}
		case "response.completed":
			terminalUsage = ev.Data["response"].(map[string]any)["usage"].(map[string]any)
		}
	}
	wantFCSeq := []string{
		"added:read_a", "delta:2", "args_done:2", "done:read_a",
		"added:read_b", "delta:3", "args_done:3", "done:read_b",
	}
	if !reflect.DeepEqual(fcSeq, wantFCSeq) {
		t.Fatalf("Responses function_call FSM sequence = %v, want %v", fcSeq, wantFCSeq)
	}
	if terminalUsage["output_tokens"] != float64(40) {
		t.Fatalf("expected terminal output_tokens=40 (25+15), got %#v", terminalUsage)
	}
	outDetails := terminalUsage["output_tokens_details"].(map[string]any)
	if outDetails["reasoning_tokens"] != float64(15) {
		t.Fatalf("expected terminal reasoning_tokens=15 from thoughtsTokenCount, got %#v", outDetails)
	}
}

func parseAnthropicSSE(t *testing.T, raw string) []parsedSSEEvent {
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
			t.Fatalf("invalid Anthropic SSE JSON (%s): %v", dataStr, err)
		}
		events = append(events, parsedSSEEvent{Event: evName, Data: payload})
	}
	return events
}

func TestExtractCompatWarningsAllLines(t *testing.T) {
	const key = "X-Tollarch-Compat-Warnings"
	hdr := http.Header{key: {"", " alpha , ,Beta, alpha ", "beta, Beta ,gamma"}}
	if got := ExtractCompatWarnings(hdr); !slices.Equal(got, []string{"alpha", "Beta", "beta", "gamma"}) {
		t.Errorf("warnings = %q", got)
	}
	if ExtractCompatWarnings(nil) != nil || ExtractCompatWarnings(http.Header{key: {" , ", ""}}) != nil {
		t.Error("expected no warnings for missing or empty tokens")
	}
}

func TestAddCompatWarnings(t *testing.T) {
	AddCompatWarnings(nil, "ignored")
	hdr := http.Header{}
	AddCompatWarnings(hdr, " , ", "")
	if len(hdr) != 0 {
		t.Errorf("empty tokens created a header: %v", hdr)
	}
	AddCompatWarnings(hdr, " one, Two ", "one,two")
	AddCompatWarnings(hdr, "Two,three")
	if got := hdr.Values("X-Tollarch-Compat-Warnings"); !slices.Equal(got, []string{"one,Two,two,three"}) {
		t.Errorf("merged warnings = %q", got)
	}
}
