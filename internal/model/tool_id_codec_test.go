package model

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestToolIDCodec_DeterministicBijection(t *testing.T) {
	validRe := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	codec := NewToolIDCodec()

	// 1. Valid ID passes through unchanged.
	if got := codec.Encode("toolu_01AbC-xyz_99"); got != "toolu_01AbC-xyz_99" {
		t.Fatalf("valid ID should stay unchanged, got %q", got)
	}

	// 2. Invalid IDs (>64 chars, colons, dots, slashes, empty) sanitize deterministically to ptc_<hash> and restore cleanly.
	badIDs := []string{
		"call:openai.responses/item.0123456789:with:illegal:colons",
		strings.Repeat("long_tool_call_id_", 6),
		"id with spaces & symbols!@#",
		"",
	}
	for _, orig := range badIDs {
		san1 := codec.Encode(orig)
		san2 := SanitizeToolCallID(orig)
		if san1 != san2 {
			t.Fatalf("non-deterministic sanitization for %q: %q != %q", orig, san1, san2)
		}
		if !strings.HasPrefix(san1, "ptc_") || !validRe.MatchString(san1) {
			t.Fatalf("sanitized ID %q does not match ptc_ + ^[a-zA-Z0-9_-]{1,64}$", san1)
		}
		if restored := codec.Decode(san1); restored != orig {
			t.Fatalf("Decode(%q) = %q, want %q", san1, restored, orig)
		}
	}
}

func TestNamespaceTools_FlattenRestoreAnd8MiBCap(t *testing.T) {
	rawTools := []any{
		map[string]any{
			"type":        "namespace",
			"name":        "github",
			"description": "GitHub repository management tools.",
			"tools": []any{
				map[string]any{
					"type":        "function",
					"name":        "create_issue",
					"description": "Open an issue.",
					"parameters":  map[string]any{"type": "object"},
				},
				map[string]any{
					"type":        "function",
					"name":        "merge_pr",
					"description": "Merge pull request.",
					"parameters":  map[string]any{"type": "object"},
				},
			},
		},
		map[string]any{
			"type":       "function",
			"name":       "ping",
			"parameters": map[string]any{"type": "object"},
		},
	}

	// Verify Responses -> Messages request flattening + non-streaming & streaming restoration.
	reqBody := map[string]any{
		"model":             "claude-sonnet-4-5",
		"max_output_tokens": float64(1024),
		"tools":             rawTools,
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "open bug"},
			map[string]any{"type": "function_call", "call_id": "c1", "namespace": "github", "name": "create_issue", "arguments": `{}`},
			map[string]any{"type": "function_call_output", "call_id": "c1", "output": "ok"},
		},
	}
	var nsCodec *NamespaceToolCodec
	msgReq, _, err := TranslateResponsesToMessagesRequest(reqBody, "claude-sonnet-4-5", ResponsesToMessagesOptions{NamespaceCodec: &nsCodec})
	if err != nil {
		t.Fatalf("TranslateResponsesToMessagesRequest with namespace tools failed: %v", err)
	}
	msgTools := msgReq["tools"].([]map[string]any)
	if len(msgTools) != 3 {
		t.Fatalf("expected 3 flattened tools, got %d: %#v", len(msgTools), msgTools)
	}
	if msgTools[0]["name"] != "github__create_issue" || msgTools[1]["name"] != "github__merge_pr" || msgTools[2]["name"] != "ping" {
		t.Fatalf("unexpected flattened tool names: %#v", msgTools)
	}
	if desc, _ := msgTools[0]["description"].(string); desc != "GitHub repository management tools.\nOpen an issue." {
		t.Fatalf("expected namespace description propagated, got %q", desc)
	}

	ns, fn, ok := nsCodec.Restore("github__create_issue")
	if !ok || ns != "github" || fn != "create_issue" {
		t.Fatalf("Restore failed: ok=%v ns=%q fn=%q", ok, ns, fn)
	}

	assistantTurn := msgReq["messages"].([]map[string]any)[1]["content"].([]map[string]any)[0]
	if assistantTurn["name"] != "github__create_issue" {
		t.Fatalf("expected historical function_call flattened to github__create_issue, got %#v", assistantTurn)
	}

	// Non-streaming restoration with the request encoder's namespace mapping.
	anthReply := []byte(`{"id":"msg_ns1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"tool_use","id":"c2","name":"github__merge_pr","input":{"pr":7}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`)
	respBytes, _, err := TranslateMessagesToResponsesResponseWithCodec(anthReply, "claude-sonnet-4-5", nil, nsCodec, nil)
	if err != nil {
		t.Fatalf("TranslateMessagesToResponsesResponseWithCodec failed: %v", err)
	}
	var respObj map[string]any
	_ = json.Unmarshal(respBytes, &respObj)
	outItem := respObj["output"].([]any)[0].(map[string]any)
	if outItem["namespace"] != "github" || outItem["name"] != "merge_pr" {
		t.Fatalf("expected restored namespace=github name=merge_pr, got %#v", outItem)
	}

	// Streaming restoration via MessagesToResponsesStream.
	sse := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_ns2","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c3","name":"github__create_issue","input":{}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"title\":\"bug\"}"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":8}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
		``,
	}, "\n")
	rec := httptest.NewRecorder()
	st := NewMessagesToResponsesStream(rec, "claude-sonnet-4-5", nil)
	st.SetNamespaceCodec(nsCodec)
	if _, err := st.Consume(strings.NewReader(sse)); err != nil {
		t.Fatalf("stream consume failed: %v", err)
	}
	events := parseResponsesSSE(t, rec.Body.String())
	var sawAddedNS, sawDoneNS bool
	for _, ev := range events {
		if ev.Event == "response.output_item.added" {
			it := ev.Data["item"].(map[string]any)
			if it["namespace"] == "github" && it["name"] == "create_issue" {
				sawAddedNS = true
			}
		}
		if ev.Event == "response.output_item.done" {
			it := ev.Data["item"].(map[string]any)
			if it["namespace"] == "github" && it["name"] == "create_issue" {
				sawDoneNS = true
			}
		}
	}
	if !sawAddedNS || !sawDoneNS {
		t.Fatalf("expected namespace restored in both added and done SSE events: added=%v done=%v\n%s", sawAddedNS, sawDoneNS, rec.Body.String())
	}

	// The encoder accepts exactly 8 MiB of copied descriptions and rejects the ninth copy.
	hugeDesc := strings.Repeat("D", 1<<20) // 1 MiB namespace description
	var subTools []any
	for i := range 9 {
		subTools = append(subTools, map[string]any{
			"type":       "function",
			"name":       "fn_" + string(rune('a'+i)),
			"parameters": map[string]any{"type": "object"},
		})
	}
	namespace := map[string]any{
		"type":        "namespace",
		"name":        "large",
		"description": hugeDesc,
		"tools":       subTools[:8],
	}
	limitRequest := map[string]any{
		"model":             "claude-sonnet-4-5",
		"max_output_tokens": float64(1024),
		"input":             "test",
		"tools":             []any{namespace},
	}
	opts := IREncodeOptions{UpstreamModel: "claude-sonnet-4-5"}
	plan, err := translateRequestViaIR(ProtocolResponses, ProtocolMessages, limitRequest, nil, opts)
	if err != nil {
		t.Fatalf("expected exactly 8 MiB to be accepted: %v", err)
	}
	atLimit := plan.Body["tools"].([]map[string]any)
	if len(atLimit) != 8 {
		t.Fatalf("expected all 8 tools at the limit, got %d", len(atLimit))
	}
	for i, tool := range atLimit {
		if tool["description"] != hugeDesc {
			t.Fatalf("missing description on tool %d at the limit", i)
		}
	}
	namespace["tools"] = subTools
	_, err = translateRequestViaIR(ProtocolResponses, ProtocolMessages, limitRequest, nil, opts)
	if !errors.Is(err, ErrNamespaceToolsTooLarge) {
		t.Fatalf("expected errors.Is(err, ErrNamespaceToolsTooLarge), got %T: %v", err, err)
	}
	var nsErr *NamespaceToolsTooLargeError
	if !errors.As(err, &nsErr) || nsErr.HTTPStatusCode() != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected *NamespaceToolsTooLargeError with 413 status, got %T: %v", err, err)
	}
}
