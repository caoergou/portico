package model

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Exercise both turns through the same scoped route. Inspect the actual request
// received by the simulated provider, including history reconstructed from SSE.
func reasoningStreamProvider(t *testing.T, client Protocol, frames ...string) func(map[string]any) (string, map[string]any) {
	t.Helper()
	requests := make(chan map[string]any, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["model"] != "private-model" || body["stream"] != true {
			t.Error("invalid upstream stream request")
		}
		if client == ProtocolMessages {
			reasoning, _ := body["reasoning"].(map[string]any)
			include, _ := body["include"].([]any)
			if reasoning["effort"] != "medium" || reasoning["summary"] != "auto" || !slices.Contains(include, any("reasoning.encrypted_content")) {
				t.Error("missing opt-in for encrypted Responses reasoning and summaries")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		} else if thinking, _ := body["thinking"].(map[string]any); thinking["type"] != "enabled" {
			t.Error("missing opt-in for Messages thinking")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- body
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range frames {
			io.WriteString(w, "data: "+frame+"\n\n")
		}
	}))
	t.Cleanup(up.Close)
	m := messagesManifest(up.URL)
	if client == ProtocolMessages {
		m = responsesManifest(up.URL)
	}
	ctx := WithReasoningScope(t.Context(), ReasoningScope{PrincipalID: "member", ConnectionID: "route", DeploymentID: "deployment"})
	return func(body map[string]any) (string, map[string]any) {
		t.Helper()
		ir, err := DecodeCanonicalRequest(client, body, nil, IRDecodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		usage, status, err := ExecuteCanonical(ctx, m, ir, client, IRExecuteOptions{UpstreamModel: "private-model", PublicModelOverride: "public"}, w)
		if err != nil || status != http.StatusOK || usage["input_tokens"] != 17 || usage["output_tokens"] != 8 {
			t.Fatalf("stream status=%d usage=%v err=%v", status, usage, err)
		}
		raw := w.Body.String()
		if strings.Contains(raw, "private-") || strings.Contains(raw, "opaque-") {
			t.Fatal("raw provider data escaped into client stream")
		}
		return raw, <-requests
	}
}

func TestResponsesStreamKeepsConsecutiveReasoning(t *testing.T) {
	call := reasoningStreamProvider(t, ProtocolResponses,
		`{"type":"message_start","message":{"id":"msg_x","model":"private-model","usage":{"input_tokens":17}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"Plan"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":" ahead"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"private-sig"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque-one"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"redacted_thinking","data":"opaque-two"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"text","text":"Checking"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"content_block_start","index":4,"content_block":{"type":"tool_use","id":"call_x","name":"lookup","input":{}}}`,
		`{"type":"content_block_delta","index":4,"delta":{"type":"input_json_delta","partial_json":"{\"n\":1}"}}`,
		`{"type":"content_block_stop","index":4}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":8}}`,
		`{"type":"message_stop"}`)
	request := parseBody(t, `{"model":"public","stream":true,"max_output_tokens":16384,"reasoning":{"effort":"medium"},"input":[{"role":"user","content":"check"}]}`)
	raw, _ := call(request)
	events := parseResponsesSSE(t, raw)
	var done []any
	ids := map[string]bool{}
	active := ""
	for _, ev := range events {
		switch ev.Event {
		case "response.output_item.added":
			id := ev.Data["item"].(map[string]any)["id"].(string)
			if active != "" || id == "" || ids[id] || ev.Data["output_index"] != float64(len(done)) {
				t.Fatal("overlapping, duplicate or misnumbered output item")
			}
			ids[id], active = true, id
		case "response.output_item.done":
			item := ev.Data["item"].(map[string]any)
			if item["id"] != active || ev.Data["output_index"] != float64(len(done)) {
				t.Fatal("output item completed out of order")
			}
			done, active = append(done, item), ""
		}
	}
	last := events[len(events)-1]
	if active != "" || last.Event != "response.completed" || !reflect.DeepEqual(last.Data["response"].(map[string]any)["output"], done) {
		t.Fatal("terminal output disagrees with completed items")
	}
	if len(done) != 5 {
		t.Fatalf("got %d output items, want signed thinking, two redacted blocks, text and a tool", len(done))
	}
	for i, rawItem := range done[:3] {
		item := rawItem.(map[string]any)
		enc, _ := item["encrypted_content"].(string)
		summary := item["summary"].([]any)
		if item["type"] != "reasoning" || !IsReasoningEnvelope(enc) || (i > 0 && len(summary) != 0) {
			t.Fatalf("bad reasoning item %d", i)
		}
		if i == 0 && (len(summary) != 1 || summary[0].(map[string]any)["text"] != "Plan ahead") {
			t.Fatal("signed reasoning summary lost")
		}
	}
	input := append(request["input"].([]any), done...)
	request["input"] = append(input, parseBody(t, `{"type":"function_call_output","call_id":"call_x","output":"ok"}`))
	_, sent := call(request)
	msgs := sent["messages"].([]any)
	want := parseBody(t, `{"role":"assistant","content":[
		{"type":"thinking","thinking":"Plan ahead","signature":"private-sig"},
		{"type":"redacted_thinking","data":"opaque-one"},
		{"type":"redacted_thinking","data":"opaque-two"},
		{"type":"text","text":"Checking"},
		{"type":"tool_use","id":"call_x","name":"lookup","input":{"n":1}}]}`)
	result := parseBody(t, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_x","content":"ok"}]}`)
	if len(msgs) != 3 || !reflect.DeepEqual(msgs[1], want) || !reflect.DeepEqual(msgs[2], result) {
		t.Fatal("provider did not receive original thinking, text, tool and matching result in order")
	}
}

func streamedMessagesContent(t *testing.T, raw string) []any {
	t.Helper()
	events := parseAnthropicSSE(t, raw)
	var content []any
	var block map[string]any
	for _, ev := range events {
		if strings.HasPrefix(ev.Event, "content_block_") && ev.Data["index"] != float64(len(content)) {
			t.Fatal("misnumbered content block")
		}
		switch ev.Event {
		case "content_block_start":
			if block != nil {
				t.Fatal("overlapping content blocks")
			}
			block = ev.Data["content_block"].(map[string]any)
		case "content_block_delta":
			d := ev.Data["delta"].(map[string]any)
			switch d["type"] {
			case "thinking_delta":
				block["thinking"] = block["thinking"].(string) + d["thinking"].(string)
			case "signature_delta":
				block["signature"] = d["signature"]
			case "text_delta":
				block["text"] = block["text"].(string) + d["text"].(string)
			case "input_json_delta":
				block["input"] = parseBody(t, d["partial_json"].(string))
			}
		case "content_block_stop":
			if block == nil {
				t.Fatal("unexpected block stop")
			}
			content, block = append(content, block), nil
		}
	}
	if block != nil || events[len(events)-1].Event != "message_stop" {
		t.Fatal("unfinished Messages stream")
	}
	return content
}

const thinkingRequest = `{"model":"public","stream":true,"max_tokens":8192,"thinking":{"type":"enabled","budget_tokens":4096},"messages":[{"role":"user","content":"check"}]}`

func TestMessagesStreamKeepsConsecutiveReasoning(t *testing.T) {
	call := reasoningStreamProvider(t, ProtocolMessages,
		`{"type":"response.created","response":{"id":"resp_x","model":"private-model","status":"in_progress"}}`,
		`{"type":"response.reasoning_summary_text.delta","output_index":0,"item_id":"rs_a","delta":"Plan ahead"}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_a","encrypted_content":"private-sig","summary":[{"type":"summary_text","text":"Plan ahead"}]}}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"reasoning","id":"rs_b","encrypted_content":"opaque-one","summary":[]}}`,
		`{"type":"response.output_item.done","output_index":2,"item":{"type":"reasoning","id":"rs_c","encrypted_content":"opaque-two","summary":[]}}`,
		`{"type":"response.output_text.delta","output_index":3,"delta":"Checking"}`,
		`{"type":"response.output_item.done","output_index":4,"item":{"type":"function_call","id":"fc_0","call_id":"call_x","name":"lookup","arguments":"{\"n\":1}"}}`,
		`{"type":"response.completed","response":{"id":"resp_x","status":"completed","usage":{"input_tokens":17,"output_tokens":8}}}`)
	request := parseBody(t, thinkingRequest)
	raw, _ := call(request)
	content := streamedMessagesContent(t, raw)
	if len(content) != 5 {
		t.Fatalf("got %d completed blocks, want signed thinking, two redacted blocks, text and a tool", len(content))
	}
	for i, field := range []string{"signature", "data", "data"} {
		carrier, _ := content[i].(map[string]any)[field].(string)
		if !IsReasoningEnvelope(carrier) {
			t.Fatalf("missing reasoning envelope for block %d", i)
		}
	}
	request["messages"] = append(request["messages"].([]any), map[string]any{"role": "assistant", "content": content},
		parseBody(t, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_x","content":"ok"}]}`))
	_, sent := call(request)
	input := sent["input"].([]any)
	if len(input) != 7 {
		t.Fatalf("got %d replay items, want 7", len(input))
	}
	want := parseBody(t, `{"input":[
		{"type":"reasoning","encrypted_content":"private-sig","summary":[{"type":"summary_text","text":"Plan ahead"}]},
		{"type":"reasoning","encrypted_content":"opaque-one","summary":[]},
		{"type":"reasoning","encrypted_content":"opaque-two","summary":[]},
		{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking"}]},
		{"type":"function_call","call_id":"call_x","name":"lookup","arguments":"{\"n\":1}"},
		{"type":"function_call_output","call_id":"call_x","output":"ok"}]}`)
	if !reflect.DeepEqual(input[1:], want["input"]) {
		t.Fatal("provider did not receive original reasoning, text, tool and matching result in order")
	}
}

func TestRedactedThinkingNeedsBlockStop(t *testing.T) {
	const stream = `data: {"type":"message_start","message":{"id":"msg_x","usage":{"input_tokens":17}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"opaque-one"}}

`
	state := &IRCodecState{OriginProtocol: ProtocolResponses, TargetProtocol: ProtocolMessages}
	done := 0
	usage, err := (messagesProtocolCodec{}).DecodeStream(t.Context(), strings.NewReader(stream), state, func(ev CanonicalStreamEvent) error {
		if ev.Kind == StreamEventReasoningDone {
			done++
		}
		return nil
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) || usage["input_tokens"] != 17 || done != 0 {
		t.Fatalf("interrupted block: done=%d usage=%v err=%v", done, usage, err)
	}

	// An overlapping tool must still be refused before reaching a Chat client.
	const tool = `data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_x","name":"lookup","input":{}}}

`
	state.OriginProtocol = ProtocolChat
	w := httptest.NewRecorder()
	chat := (chatProtocolCodec{}).NewStreamEncoder(w, state)
	_, err = (messagesProtocolCodec{}).DecodeStream(t.Context(), strings.NewReader(stream+tool), state, chat.WriteEvent)
	if !errors.Is(err, ErrThinkingToolHistory) || strings.Contains(w.Body.String(), "call_x") {
		t.Fatal("exposed a tool requiring private thinking to Chat")
	}
}

func TestResponsesStreamDoesNotReuseReasoningEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	enc := (responsesProtocolCodec{}).NewStreamEncoder(w, nil)
	for _, ev := range []CanonicalStreamEvent{
		{Kind: StreamEventStart},
		{Kind: StreamEventReasoningDone, SealedOrRawData: "first"},
		{Kind: StreamEventTextDelta, Text: "between"},
		{Kind: StreamEventReasoningDelta, Text: "unsigned"},
		{Kind: StreamEventReasoningDone},
		{Kind: StreamEventTerminal},
	} {
		if err := enc.WriteEvent(ev); err != nil {
			t.Fatal(err)
		}
	}
	events := parseResponsesSSE(t, w.Body.String())
	out := events[len(events)-1].Data["response"].(map[string]any)["output"].([]any)
	if len(out) != 3 || out[0].(map[string]any)["encrypted_content"] != "first" ||
		out[1].(map[string]any)["type"] != "message" || out[2].(map[string]any)["type"] != "reasoning" ||
		out[2].(map[string]any)["encrypted_content"] != nil {
		t.Fatal("unsigned reasoning reordered or inherited the previous envelope")
	}
}

func TestMessagesStreamReplaysReasoningSummaries(t *testing.T) {
	const first = `{"type":"summary_text","text":"α\nβ"}`
	const second = `{"type":"summary_text","text":"next"}`
	const delta = `{"type":"response.reasoning_summary_text.delta","item_id":"rs_b","output_index":1,"summary_index":0,"delta":"α\nβ"}`
	const textDone = `{"type":"response.reasoning_summary_text.done","item_id":"rs_b","output_index":1,"summary_index":0,"text":"α\nβ"}`
	const partDone = `{"type":"response.reasoning_summary_part.done","item_id":"rs_b","output_index":1,"summary_index":0,"part":` + first + `}`
	const multi = first + "," + second
	for _, tc := range []struct {
		name                string
		frames              []string
		item, want, visible string
	}{
		{"item only", nil, first, first, "α\nβ"},
		{"text done only", []string{textDone}, "", first, "α\nβ"},
		{"part done only", []string{partDone}, "", first, "α\nβ"},
		{"multiple item parts", nil, multi, multi, "α\nβ\nnext"},
		{"delta and all snapshots", []string{delta, textDone, partDone,
			`{"type":"response.reasoning_summary_text.delta","item_id":"rs_b","output_index":1,"summary_index":1,"delta":"next"}`}, multi, multi, "α\nβ\nnext"},
		{"partial delta", []string{`{"type":"response.reasoning_summary_text.delta","item_id":"rs_b","output_index":1,"summary_index":0,"delta":"α"}`}, multi, multi, "α\nβ\nnext"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := []string{
				`{"type":"response.created","response":{"id":"resp_x","model":"private-model","status":"in_progress"}}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_a","encrypted_content":"opaque-one","summary":[]}}`,
			}
			frames = append(frames, tc.frames...)
			frames = append(frames,
				`{"type":"response.output_item.done","output_index":1,"item":{"type":"reasoning","id":"rs_b","encrypted_content":"opaque-two","summary":[`+tc.item+`]}}`,
				`{"type":"response.output_text.delta","output_index":2,"delta":"Checking"}`,
				`{"type":"response.completed","response":{"id":"resp_x","status":"completed","usage":{"input_tokens":17,"output_tokens":8}}}`)
			call := reasoningStreamProvider(t, ProtocolMessages, frames...)
			request := parseBody(t, thinkingRequest)
			raw, _ := call(request)
			content := streamedMessagesContent(t, raw)
			if len(content) != 3 || content[0].(map[string]any)["type"] != "redacted_thinking" || content[2].(map[string]any)["text"] != "Checking" {
				t.Fatal("reasoning item boundaries changed")
			}
			thinking := content[1].(map[string]any)
			if thinking["type"] != "thinking" || thinking["thinking"] != tc.visible {
				t.Errorf("summary text missing, merged or duplicated in %v block", thinking["type"])
			}
			request["messages"] = append(request["messages"].([]any), map[string]any{"role": "assistant", "content": content},
				parseBody(t, `{"role":"user","content":"next"}`))
			_, sent := call(request)
			input := sent["input"].([]any)
			want := parseBody(t, `{"type":"reasoning","encrypted_content":"opaque-two","summary":[`+tc.want+`]}`)
			if len(input) != 5 || input[1].(map[string]any)["encrypted_content"] != "opaque-one" || !reflect.DeepEqual(input[2], want) {
				t.Error("follow-up lost the original summary parts or associated envelope")
			}
		})
	}
}

func TestMessagesSummaryReplayPreservesLegacyEnvelopes(t *testing.T) {
	const summary = `[{"type":"summary_text","text":"α\nβ"},{"type":"summary_text","text":"next"}]`
	reply, _, err := TranslateResponsesToMessagesResponse([]byte(`{"id":"resp_x","status":"completed","model":"public","output":[{"type":"reasoning","encrypted_content":"opaque-two","summary":`+summary+`}]}`), "public")
	if err != nil {
		t.Fatal(err)
	}
	block := parseBody(t, string(reply))["content"].([]any)[0].(map[string]any)
	legacy, err := SealReasoningEnvelope(ReasoningEnvelopePayload{ProviderFamily: "openai", ModelID: "public", Kind: ReasoningKindOpenAIEncrypted, RawData: "opaque-one"})
	if err != nil {
		t.Fatal(err)
	}
	request := parseBody(t, thinkingRequest)
	replay := func(signature string) ([]any, []string) {
		block["signature"] = signature
		request["messages"] = []any{map[string]any{"role": "assistant", "content": []any{block}}, parseBody(t, `{"role":"user","content":"next"}`)}
		body, warnings, err := MessagesToResponses(request)
		if err != nil {
			t.Fatal(err)
		}
		return body["input"].([]any), warnings
	}
	signature := block["signature"].(string)
	input, _ := replay(signature)
	if len(input) != 2 || !reflect.DeepEqual(input[0], parseBody(t, `{"type":"reasoning","encrypted_content":"opaque-two","summary":`+summary+`}`)) {
		t.Error("nonstream reply lost summary boundaries")
	}
	input, _ = replay(legacy)
	if len(input) != 2 || !reflect.DeepEqual(input[0], parseBody(t, `{"type":"reasoning","encrypted_content":"opaque-one","summary":[{"type":"summary_text","text":"α\nβ\nnext"}]}`)) {
		t.Error("legacy signature must keep one multiline summary")
	}
	input, warnings := replay(signature + "!")
	if len(input) != 1 || !slices.Contains(warnings, WarnStrippedForeignReasoningEnvelope) {
		t.Error("tampered signature should be stripped")
	}
}
