package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSlice2Codecs_ChatAndResponsesSymmetricRoundTrip(t *testing.T) {
	chatCodec, ok := LookupProtocolCodec(ProtocolChat)
	if !ok {
		t.Fatalf("ProtocolChat codec not registered")
	}
	respCodec, ok := LookupProtocolCodec(ProtocolResponses)
	if !ok {
		t.Fatalf("ProtocolResponses codec not registered")
	}

	// 1. Decode Chat request with tools, system prompt, reasoning_effort, and same-dialect SafeFields.
	chatIn := map[string]any{
		"model":            "public-gpt",
		"stream":           false,
		"reasoning_effort": "medium",
		"service_tier":     "auto",
		"messages": []any{
			map[string]any{"role": "system", "content": "Be concise."},
			map[string]any{"role": "user", "content": "Search weather in Taipei"},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "get_weather",
					"description": "Lookup weather",
					"parameters":  map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}},
				},
			},
		},
	}

	ir, err := chatCodec.DecodeRequest(chatIn, http.Header{})
	if err != nil {
		t.Fatalf("chatCodec.DecodeRequest: %v", err)
	}
	if ir.OriginProtocol != ProtocolChat || len(ir.System) != 1 || len(ir.Turns) != 1 || len(ir.Tools) != 1 {
		t.Fatalf("unexpected decoded IR shape: %+v", ir)
	}

	// Same-dialect encode preserves service_tier losslessly via DialectExt.
	samePlan, err := chatCodec.EncodeRequest(ir, IREncodeOptions{UpstreamModel: "gpt-5.4-upstream"})
	if err != nil {
		t.Fatalf("chatCodec.EncodeRequest same-dialect: %v", err)
	}
	if samePlan.Body["model"] != "gpt-5.4-upstream" || samePlan.Body["service_tier"] != "auto" {
		t.Fatalf("same-dialect Chat encode lost DialectExt or model rewrite: %#v", samePlan.Body)
	}

	// Cross-dialect encode (Chat -> Responses) sets store=false, reasoning.effort=medium, and instructions/input.
	crossPlan, err := respCodec.EncodeRequest(ir, IREncodeOptions{UpstreamModel: "gpt-5.4-resp"})
	if err != nil {
		t.Fatalf("respCodec.EncodeRequest cross-dialect: %v", err)
	}
	if crossPlan.Body["store"] != false || crossPlan.Body["model"] != "gpt-5.4-resp" {
		t.Fatalf("unexpected Responses outbound body: %#v", crossPlan.Body)
	}

	// Decode Responses upstream reply into CanonicalResponse and encode back to Chat client JSON.
	rawRespReply := []byte(`{"id":"resp_99","object":"response","status":"completed","model":"gpt-5.4-resp","output":[{"type":"function_call","id":"fc_1","call_id":"call_abc","name":"get_weather","arguments":"{\"city\":\"Taipei\"}"}],"usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":5},"output_tokens":8}}`)
	irResp, err := respCodec.DecodeResponse(context.Background(), rawRespReply, crossPlan.State)
	if err != nil {
		t.Fatalf("respCodec.DecodeResponse: %v", err)
	}
	if irResp.StopReason != StopToolCalls || irResp.Usage["input_tokens"] != 15 || irResp.Usage["cache_read_tokens"] != 5 || irResp.Usage["output_tokens"] != 8 {
		t.Fatalf("unexpected CanonicalResponse: %+v", irResp)
	}

	chatOutBytes, err := chatCodec.EncodeResponse(irResp, crossPlan.State)
	if err != nil {
		t.Fatalf("chatCodec.EncodeResponse: %v", err)
	}
	var chatOut map[string]any
	if err := json.Unmarshal(chatOutBytes, &chatOut); err != nil {
		t.Fatalf("unmarshal chatOut: %v", err)
	}
	if chatOut["model"] != "public-gpt" {
		t.Fatalf("expected public model projected on Chat output, got %v", chatOut["model"])
	}
}

func TestSlice2Codecs_ResponsesStreamToChatStreamViaCanonicalEvents(t *testing.T) {
	chatCodec, _ := LookupProtocolCodec(ProtocolChat)
	respCodec, _ := LookupProtocolCodec(ProtocolResponses)

	state := &IRCodecState{
		OriginProtocol: ProtocolChat,
		TargetProtocol: ProtocolResponses,
		PublicModel:    "public-stream-model",
		UpstreamModel:  "up-resp-model",
		Stream:         true,
		IncludeUsage:   true,
		ToolIDs:        NewToolIDCodec(),
	}

	sseUpstream := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_s1","status":"in_progress"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","sequence_number":1,"delta":"Canonical "}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","sequence_number":2,"delta":"IR works!"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","sequence_number":3,"response":{"id":"resp_s1","status":"completed","usage":{"input_tokens":11,"output_tokens":6}}}`,
		``,
		``,
	}, "\n")

	rec := httptest.NewRecorder()
	enc := chatCodec.NewStreamEncoder(rec, state)
	usage, err := respCodec.DecodeStream(context.Background(), strings.NewReader(sseUpstream), state, enc.WriteEvent)
	if closeErr := enc.Close(err); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("stream pipeline failed: %v", err)
	}
	if usage["input_tokens"] != 11 || usage["output_tokens"] != 6 {
		t.Fatalf("unexpected stream usage: %v", usage)
	}
	out := rec.Body.String()
	if !strings.Contains(out, "Canonical ") || !strings.Contains(out, "IR works!") || !strings.Contains(out, "data: [DONE]\n\n") {
		t.Fatalf("unexpected Chat SSE output:\n%s", out)
	}
}

func TestSlice2Codecs_DecisionCanonicalProjectionAcrossAllFourUpstreams(t *testing.T) {
	ir, spec, err := DecodeDecisionToCanonical(map[string]any{
		"model":   "team-judge",
		"mode":    "choice",
		"context": "Diff touches auth middleware",
		"input":   "Choose review tier",
		"options": []any{"security-review", "fast-track"},
	})
	if err != nil {
		t.Fatalf("DecodeDecisionToCanonical: %v", err)
	}
	if ir.OriginProtocol != ProtocolDecision || ir.Output == nil || ir.Output.Decision == nil {
		t.Fatalf("expected decision CanonicalRequest, got %+v", ir)
	}

	// Verify CanonicalRequest for /v1/decisions encodes cleanly to ALL 4 upstream protocols (including Anthropic Messages!).
	for _, target := range []Protocol{ProtocolChat, ProtocolResponses, ProtocolMessages, ProtocolGemini} {
		payload, encErr := EncodeDecisionCanonicalForUpstream(ir, target, "upstream-judge-v1", 1024)
		if encErr != nil {
			t.Fatalf("EncodeDecisionCanonicalForUpstream(%s) failed: %v", target, encErr)
		}
		if len(payload) == 0 {
			t.Fatalf("EncodeDecisionCanonicalForUpstream(%s) returned empty map", target)
		}
	}

	// Project a CanonicalResponse back into calibrated decision output.
	canonResp := &CanonicalResponse{
		OriginProtocol: ProtocolMessages,
		ID:             "msg_dec_1",
		Model:          "claude-sonnet-4-6-internal",
		Parts: []IRPart{
			{Kind: PartText, Text: "```json\n{\"decision\":\"SECURITY-REVIEW\",\"confidence\":0.94,\"rationale\":\"Auth middleware diff\"}\n```"},
		},
		StopReason: StopEndTurn,
		Usage:      map[string]float64{"input_tokens": 42, "output_tokens": 19},
	}
	out, err := ProjectCanonicalToDecision(canonResp, "req_123", "team-judge", spec, false)
	if err != nil {
		t.Fatalf("ProjectCanonicalToDecision: %v", err)
	}
	if out["decision"] != "security-review" || out["model"] != "team-judge" || out["id"] != "dec_req_123" {
		t.Fatalf("unexpected projected decision: %#v", out)
	}

	// Reject out-of-enum hallucinated choice.
	badResp := &CanonicalResponse{
		Parts: []IRPart{{Kind: PartText, Text: `{"decision":"bypass-all","confidence":0.99,"rationale":"injected"}`}},
	}
	if _, err := ProjectCanonicalToDecision(badResp, "req_bad", "team-judge", spec, false); err == nil || !errors.Is(err, ErrInvalidDecisionOutput) {
		t.Fatalf("expected ErrInvalidDecisionOutput on out-of-enum choice, got %v", err)
	}
	_ = bytes.Buffer{}
}

func TestCanonicalIR_DefectFixes_DeclarativeParamsFidelityAndStreamIndices(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)
	_ = SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x55}, 32))

	// 1. TranslationError 既满足 errors.Is(..., ErrRequestTranslation)，又不污染 "cannot translate ..." 前缀。
	trErr := CannotTranslateError("non-text content", ProtocolMessages)
	if !errors.Is(trErr, ErrRequestTranslation) {
		t.Fatalf("TranslationError must wrap ErrRequestTranslation")
	}
	if trErr.Error() != "cannot translate non-text content to Anthropic Messages" {
		t.Fatalf("unexpected TranslationError string: %q", trErr.Error())
	}

	// 2. Responses 声明式 AllowedParams / VendorOnlyParams 与 S7 共享凭据防线解耦。
	undeclaredIR, err := DecodeCanonicalRequest(ProtocolResponses, map[string]any{
		"model":               "gpt-5.4",
		"input":               "hi",
		"new_shared_resource": "secret_id",
	}, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatalf("DecodeCanonicalRequest undeclared: %v", err)
	}
	if vErr := ValidateIRS7AndModalities(undeclaredIR, []string{"text"}); !errors.Is(vErr, ErrIRChannelInput) {
		t.Fatalf("undeclared Responses field must still fail S7 with ErrIRChannelInput, got %v", vErr)
	}

	declaredIR, err := DecodeCanonicalRequest(ProtocolResponses, map[string]any{
		"model":              "gpt-5.4",
		"input":              "hi",
		"new_stateless_knob": "fast",
		"vendor_hint":        "v1",
	}, nil, IRDecodeOptions{
		OriginVendor:     "openai",
		AllowedParams:    []string{"new_stateless_knob", "vendor_hint"},
		VendorOnlyParams: []string{"vendor_hint"},
	})
	if err != nil {
		t.Fatalf("DecodeCanonicalRequest declared: %v", err)
	}
	if vErr := ValidateIRS7AndModalities(declaredIR, []string{"text"}); vErr != nil {
		t.Fatalf("declared stateless params must pass S7 validation: %v", vErr)
	}
	respCodec, _ := LookupProtocolCodec(ProtocolResponses)
	sameRespPlan, err := respCodec.EncodeRequest(declaredIR, IREncodeOptions{UpstreamModel: "gpt-5.4-up"})
	if err != nil || sameRespPlan.Body["new_stateless_knob"] != "fast" || sameRespPlan.Body["vendor_hint"] != "v1" {
		t.Fatalf("same-dialect Responses must preserve declared params: err=%v body=%#v", err, sameRespPlan.Body)
	}
	negWarns := NegotiateOutbound(sameRespPlan.Body, NegotiationSpec{
		TargetProtocol:   "openai-responses",
		OriginVendor:     "openai",
		UpstreamVendor:   "azure",
		VendorOnlyParams: []string{"vendor_hint"},
	})
	if sameRespPlan.Body["vendor_hint"] != nil || len(negWarns) != 1 || negWarns[0] != WarnAutoStrippedVendorParamPrefix+"vendor_hint" {
		t.Fatalf("cross-vendor negotiation must strip vendor_hint with warning: warns=%v body=%#v", negWarns, sameRespPlan.Body)
	}

	// 3. Chat 同协议消息级扩展（name / cache_control）、内联 input_audio / file 以及响应 tollarch:rs1: 封包写回。
	chatCodec, _ := LookupProtocolCodec(ProtocolChat)
	chatIR, err := chatCodec.DecodeRequest(map[string]any{
		"model": "gpt-audio-test",
		"messages": []any{
			map[string]any{
				"role":          "user",
				"name":          "alice",
				"cache_control": map[string]any{"type": "ephemeral"},
				"content": []any{
					map[string]any{"type": "text", "text": "transcribe", "cache_control": map[string]any{"type": "ephemeral"}},
					map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": "UklGRg==", "format": "wav"}},
					map[string]any{"type": "file", "file": map[string]any{"filename": "spec.pdf", "file_data": "JVBERi0="}},
				},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("chat DecodeRequest audio/file: %v", err)
	}
	if vErr := ValidateIRS7AndModalities(chatIR, []string{"text"}); !errors.Is(vErr, ErrIRChannelInput) {
		t.Fatalf("audio/document on text-only channel must fail modality check, got %v", vErr)
	}
	if vErr := ValidateIRS7AndModalities(chatIR, []string{"text", "audio", "pdf"}); vErr != nil {
		t.Fatalf("audio/document on multimodal channel must pass: %v", vErr)
	}
	chatPlan, err := chatCodec.EncodeRequest(chatIR, IREncodeOptions{UpstreamModel: "gpt-audio-up"})
	if err != nil {
		t.Fatalf("chat EncodeRequest same-dialect: %v", err)
	}
	encodedMsgs := chatPlan.Body["messages"].([]any)
	u0 := encodedMsgs[0].(map[string]any)
	if u0["name"] != "alice" || u0["cache_control"] == nil {
		t.Fatalf("message-level extras lost on same-dialect Chat: %#v", u0)
	}

	// Responses 同协议非流式响应必须将裸 encrypted_content 封包为 tollarch:rs1: 写回。
	rawNativeResp := []byte(`{"id":"resp_native_1","object":"response","status":"completed","model":"gpt-5.4-up","output":[{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"thought"}],"encrypted_content":"raw-openai-cipher"},{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":10,"output_tokens":5}}`)
	nativeState := &IRCodecState{OriginProtocol: ProtocolResponses, TargetProtocol: ProtocolResponses, PublicModel: "public-resp", UpstreamModel: "gpt-5.4-up"}
	decNative, err := respCodec.DecodeResponse(context.Background(), rawNativeResp, nativeState)
	if err != nil {
		t.Fatalf("DecodeResponse native: %v", err)
	}
	encNative, err := respCodec.EncodeResponse(decNative, nativeState)
	if err != nil {
		t.Fatalf("EncodeResponse native: %v", err)
	}
	if strings.Contains(string(encNative), "raw-openai-cipher") || !strings.Contains(string(encNative), "tollarch:rs1:") {
		t.Fatalf("same-dialect Responses EncodeResponse leaked unsealed encrypted_content: %s", encNative)
	}

	// 4. responsesIRStreamEncoder 输出索引单调不冲突 + reasoning_tokens 透传。
	rec := httptest.NewRecorder()
	streamEnc := respCodec.NewStreamEncoder(rec, &IRCodecState{
		OriginProtocol: ProtocolGemini,
		TargetProtocol: ProtocolResponses,
		PublicModel:    "pub-gem",
		UpstreamModel:  "gemini-2.5-pro",
		Stream:         true,
	})
	rt := 15.0
	events := []CanonicalStreamEvent{
		{Kind: StreamEventStart, ID: "gem_1"},
		{Kind: StreamEventReasoningDelta, Text: "step 1"},
		{Kind: StreamEventReasoningDone},
		{Kind: StreamEventTextDelta, Text: "calling tools"},
		{Kind: StreamEventToolCallStart, Index: 0, ToolCallID: "call_a", ToolName: "tool_a"},
		{Kind: StreamEventToolCallDelta, Index: 0, ArgumentsDelta: `{"x":1}`},
		{Kind: StreamEventToolCallDone, Index: 0},
		{Kind: StreamEventToolCallStart, Index: 1, ToolCallID: "call_b", ToolName: "tool_b"},
		{Kind: StreamEventToolCallDelta, Index: 1, ArgumentsDelta: `{"y":2}`},
		{Kind: StreamEventToolCallDone, Index: 1},
		{Kind: StreamEventTerminal, StopReason: StopToolCalls, Usage: map[string]float64{"input_tokens": 20, "output_tokens": 40}, ReasoningTokens: &rt},
	}
	for _, ev := range events {
		if wErr := streamEnc.WriteEvent(ev); wErr != nil {
			t.Fatalf("WriteEvent(%s): %v", ev.Kind, wErr)
		}
	}
	sseOut := rec.Body.String()
	for _, wantSub := range []string{
		`"id":"rs_0","summary":[],"type":"reasoning"},"output_index":0`,
		`"id":"msg_1","role":"assistant","status":"in_progress","type":"message"},"output_index":1`,
		`"call_id":"call_a","id":"fc_0","name":"tool_a","status":"in_progress","type":"function_call"},"output_index":2`,
		`"call_id":"call_b","id":"fc_1","name":"tool_b","status":"in_progress","type":"function_call"},"output_index":3`,
		`"reasoning_tokens":15`,
	} {
		if !strings.Contains(sseOut, wantSub) {
			t.Fatalf("Responses SSE missing %q in:\n%s", wantSub, sseOut)
		}
	}
}
