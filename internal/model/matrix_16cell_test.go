package model

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestMatrix16Cell_AllClientToUpstreamCombinations(t *testing.T) {
	protocols := []string{"openai-chat", "anthropic", "openai-responses", "gemini"}

	for _, clientProto := range protocols {
		for _, upstreamProto := range protocols {
			for _, stream := range []bool{false, true} {
				cellName := fmt.Sprintf("%s_to_%s_stream_%t", clientProto, upstreamProto, stream)
				t.Run(cellName, func(t *testing.T) {
					srv := newMatrixMockUpstream(t, upstreamProto)
					defer srv.Close()

					m := &manifest.Manifest{
						Upstream:   manifest.Upstream{Protocol: upstreamProto, URL: srv.URL},
						SecretFunc: func(string) string { return "matrix-secret-key" },
					}
					rec := httptest.NewRecorder()
					usage, status, err := executeMatrixCell(context.Background(), clientProto, upstreamProto, m, stream, rec)
					if err != nil {
						t.Fatalf("cell %s failed: status=%d err=%v body=%s", cellName, status, err, rec.Body.String())
					}
					if status != http.StatusOK {
						t.Fatalf("cell %s status=%d, want 200; body=%s", cellName, status, rec.Body.String())
					}
					if usage["input_tokens"] != 15 || usage["output_tokens"] != 9 {
						t.Fatalf("cell %s metered usage=%#v, want input=15 output=9", cellName, usage)
					}
					assertMatrixClientOutput(t, clientProto, stream, rec.Body.String())
				})
			}
		}
	}
}

func newMatrixMockUpstream(t *testing.T, upstreamProto string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch upstreamProto {
		case "openai-chat":
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				t.Errorf("expected /chat/completions, got %s", r.URL.Path)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, `data: {"id":"chatcmpl-m1","object":"chat.completion.chunk","model":"up-model","choices":[{"index":0,"delta":{"role":"assistant","content":"matrix "}}]}`+"\n\n")
				fmt.Fprint(w, `data: {"id":"chatcmpl-m1","object":"chat.completion.chunk","model":"up-model","choices":[{"index":0,"delta":{"content":"ok"}}]}`+"\n\n")
				fmt.Fprint(w, `data: {"id":"chatcmpl-m1","object":"chat.completion.chunk","model":"up-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
				fmt.Fprint(w, `data: {"id":"chatcmpl-m1","object":"chat.completion.chunk","model":"up-model","choices":[],"usage":{"prompt_tokens":15,"completion_tokens":9,"total_tokens":24}}`+"\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"chatcmpl-m1","object":"chat.completion","model":"up-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"matrix ok"}}],"usage":{"prompt_tokens":15,"completion_tokens":9,"total_tokens":24}}`)

		case "anthropic":
			if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
				t.Errorf("expected /v1/messages, got %s", r.URL.Path)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"up-model\",\"content\":[],\"usage\":{\"input_tokens\":15,\"output_tokens\":0}}}\n\n")
				fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
				fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"matrix ok\"}}\n\n")
				fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
				fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":9}}\n\n")
				fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"msg_m1","type":"message","role":"assistant","model":"up-model","content":[{"type":"text","text":"matrix ok"}],"stop_reason":"end_turn","usage":{"input_tokens":15,"output_tokens":9}}`)

		case "openai-responses":
			if !strings.HasSuffix(r.URL.Path, "/responses") {
				t.Errorf("expected /responses, got %s", r.URL.Path)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["stream"] == true {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_m1\",\"status\":\"in_progress\"}}\n\n")
				fmt.Fprint(w, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"sequence_number\":1,\"output_index\":0,\"item\":{\"type\":\"message\",\"id\":\"msg_0\",\"role\":\"assistant\",\"content\":[]}}\n\n")
				fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":2,\"item_id\":\"msg_0\",\"output_index\":0,\"delta\":\"matrix ok\"}\n\n")
				fmt.Fprint(w, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"sequence_number\":3,\"output_index\":0,\"item\":{\"type\":\"message\",\"id\":\"msg_0\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"matrix ok\"}]}}\n\n")
				fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":4,\"response\":{\"id\":\"resp_m1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":15,\"output_tokens\":9}}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"resp_m1","object":"response","status":"completed","model":"up-model","output":[{"type":"message","id":"msg_0","role":"assistant","content":[{"type":"output_text","text":"matrix ok"}]}],"usage":{"input_tokens":15,"output_tokens":9}}`)

		case "gemini":
			if strings.Contains(r.URL.Path, ":streamGenerateContent") {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"matrix ok\"}]}}]}\n\n")
				fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[]}}],\"usageMetadata\":{\"promptTokenCount\":15,\"candidatesTokenCount\":9,\"totalTokenCount\":24}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"matrix ok"}]}}],"usageMetadata":{"promptTokenCount":15,"candidatesTokenCount":9,"totalTokenCount":24}}`)
		}
	}))
}

func executeMatrixCell(ctx context.Context, clientProto, upstreamProto string, m *manifest.Manifest, stream bool, w http.ResponseWriter) (pricing.Usage, int, error) {
	switch clientProto {
	case "openai-chat":
		body := map[string]any{
			"model":    "public-pool",
			"stream":   stream,
			"messages": []any{map[string]any{"role": "user", "content": "ping"}},
		}
		if stream {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
		switch upstreamProto {
		case "openai-chat":
			return Proxy(ctx, m, "up-model", body, w, true)
		case "anthropic":
			req, err := ChatToMessages(body, "up-model")
			if err != nil {
				return nil, 400, err
			}
			return ProxyChatViaMessages(ctx, m, req, body, w)
		case "openai-responses":
			return ProxyChatViaResponses(ctx, m, "up-model", body, http.Header{}, w)
		case "gemini":
			gem, err := ChatToGemini(body)
			if err != nil {
				return nil, 400, err
			}
			return ProxyChatViaGemini(ctx, m, "up-model", gem, body, w)
		}

	case "anthropic":
		body := map[string]any{
			"model":      "public-pool",
			"max_tokens": float64(128),
			"stream":     stream,
			"messages":   []any{map[string]any{"role": "user", "content": "ping"}},
		}
		switch upstreamProto {
		case "anthropic":
			return ProxyAnthropic(ctx, m, "up-model", body, http.Header{}, w, true)
		case "openai-chat":
			chatReq, err := AnthropicToOpenAI(body)
			if err != nil {
				return nil, 400, err
			}
			if stream {
				tw := NewSSETranslator(w, "public-pool")
				u, st, err := Proxy(ctx, m, "up-model", chatReq, tw, true)
				return u, st, tw.Finish(err)
			}
			rec := NewRecorder()
			u, st, err := Proxy(ctx, m, "up-model", chatReq, rec, true)
			if err != nil {
				return u, st, err
			}
			out, err := OpenAIToAnthropic(rec.Body.Bytes(), "public-pool")
			if err != nil {
				return u, st, err
			}
			_, err = w.Write(out)
			return u, st, err
		case "openai-responses":
			return ProxyMessagesViaResponses(ctx, m, "up-model", body, http.Header{}, w)
		case "gemini":
			gem, err := MessagesToGemini(body)
			if err != nil {
				return nil, 400, err
			}
			return ProxyMessagesViaGemini(ctx, m, "up-model", gem, body, w)
		}

	case "openai-responses":
		body := map[string]any{
			"model":             "public-pool",
			"max_output_tokens": float64(128),
			"stream":            stream,
			"input":             "ping",
		}
		switch upstreamProto {
		case "openai-responses":
			return ProxyResponses(ctx, m, "up-model", body, http.Header{}, w, true)
		case "openai-chat":
			chatReq, err := ResponsesToChat(body)
			if err != nil {
				return nil, 400, err
			}
			return ProxyResponsesViaChat(ctx, m, "up-model", chatReq, body, w)
		case "anthropic":
			return ProxyResponsesViaMessages(ctx, m, "up-model", body, ResponsesToMessagesOptions{}, http.Header{}, w)
		case "gemini":
			gem, err := ResponsesToGemini(body)
			if err != nil {
				return nil, 400, err
			}
			return ProxyResponsesViaGemini(ctx, m, "up-model", gem, body, w)
		}

	case "gemini":
		body := map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "ping"}}}},
		}
		switch upstreamProto {
		case "gemini":
			raw, _ := json.Marshal(body)
			return ProxyGemini(ctx, m, "up-model", stream, raw, w, true)
		case "openai-chat":
			chatReq, err := GeminiToChat(body, stream)
			if err != nil {
				return nil, 400, err
			}
			return ProxyGeminiViaChat(ctx, m, "up-model", chatReq, "public-pool", stream, w)
		case "anthropic":
			msgReq, err := GeminiToMessages(body, stream)
			if err != nil {
				return nil, 400, err
			}
			return ProxyGeminiViaMessages(ctx, m, "up-model", msgReq, "public-pool", stream, w)
		case "openai-responses":
			respReq, err := GeminiToResponses(body, stream)
			if err != nil {
				return nil, 400, err
			}
			return ProxyGeminiViaResponses(ctx, m, "up-model", respReq, "public-pool", stream, w)
		}
	}
	return nil, 500, fmt.Errorf("unhandled cell %s -> %s", clientProto, upstreamProto)
}

func assertMatrixClientOutput(t *testing.T, clientProto string, stream bool, raw string) {
	t.Helper()
	switch clientProto {
	case "openai-chat":
		if stream {
			if !strings.Contains(raw, "data: [DONE]") || !strings.Contains(raw, "matrix") {
				t.Fatalf("invalid chat SSE output: %s", raw)
			}
		} else if !strings.Contains(raw, `"object":"chat.completion"`) || !strings.Contains(raw, "matrix ok") {
			t.Fatalf("invalid chat JSON output: %s", raw)
		}
	case "anthropic":
		if stream {
			if !strings.Contains(raw, "event: message_start") || !strings.Contains(raw, "event: message_stop") || !strings.Contains(raw, "matrix") {
				t.Fatalf("invalid anthropic SSE output: %s", raw)
			}
		} else if !strings.Contains(raw, `"type":"message"`) || !strings.Contains(raw, "matrix ok") {
			t.Fatalf("invalid anthropic JSON output: %s", raw)
		}
	case "openai-responses":
		if stream {
			if !strings.Contains(raw, "event: response.created") || !strings.Contains(raw, "event: response.completed") || !strings.Contains(raw, "matrix") {
				t.Fatalf("invalid responses SSE output: %s", raw)
			}
		} else if !strings.Contains(raw, `"status":"completed"`) || !strings.Contains(raw, "matrix ok") {
			t.Fatalf("invalid responses JSON output: %s", raw)
		}
	case "gemini":
		if !strings.Contains(raw, `"candidates"`) || !strings.Contains(raw, "matrix") {
			t.Fatalf("invalid gemini output: %s", raw)
		}
	}
}
