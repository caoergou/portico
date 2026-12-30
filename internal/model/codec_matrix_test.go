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
)

// TestCanonicalIR_Full4x4MatrixNonStreamAndStream 验证全部 4×4（16 个方向）客户端协议 × 上游协议
// 在非流式与流式 SSE 两种模式下均通过对称 ProtocolCodec + ExecuteCanonical 完成端到端请求编码、
// 出站调用、响应解码、工具调用还原与精确用量核算。
func TestCanonicalIR_Full4x4MatrixNonStreamAndStream(t *testing.T) {
	protocols := []Protocol{
		ProtocolChat,
		ProtocolResponses,
		ProtocolMessages,
		ProtocolGemini,
	}

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reqBody map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		w.Header().Set("X-Request-Id", "req-matrix-4x4")

		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			stream, _ := reqBody["stream"].(bool)
			if !stream {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"chatcmpl-m1","object":"chat.completion","created":1700000000,"model":"up-chat","choices":[{"index":0,"message":{"role":"assistant","content":"matrix ok","tool_calls":[{"id":"call_m1","type":"function","function":{"name":"ping_tool","arguments":"{\"ok\":true}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":15,"completion_tokens":7,"total_tokens":22}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-m1\",\"object\":\"chat.completion.chunk\",\"model\":\"up-chat\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"matrix ok\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-m1\",\"object\":\"chat.completion.chunk\",\"model\":\"up-chat\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_m1\",\"type\":\"function\",\"function\":{\"name\":\"ping_tool\",\"arguments\":\"{\\\"ok\\\":true}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"chatcmpl-m1\",\"object\":\"chat.completion.chunk\",\"model\":\"up-chat\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":15,\"completion_tokens\":7,\"total_tokens\":22}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")

		case strings.HasSuffix(r.URL.Path, "/responses"):
			stream, _ := reqBody["stream"].(bool)
			if !stream {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"resp_m1","object":"response","status":"completed","model":"up-resp","output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"matrix ok"}]},{"type":"function_call","id":"fc_1","call_id":"call_m1","name":"ping_tool","arguments":"{\"ok\":true}","status":"completed"}],"usage":{"input_tokens":15,"output_tokens":7,"total_tokens":22}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_m1\",\"status\":\"in_progress\",\"model\":\"up-resp\"}}\n\n")
			fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"matrix ok\"}\n\n")
			fmt.Fprint(w, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"sequence_number\":2,\"output_index\":1,\"item\":{\"type\":\"function_call\",\"id\":\"fc_1\",\"call_id\":\"call_m1\",\"name\":\"ping_tool\",\"arguments\":\"\"}}\n\n")
			fmt.Fprint(w, "event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"sequence_number\":3,\"item_id\":\"fc_1\",\"output_index\":1,\"delta\":\"{\\\"ok\\\":true}\"}\n\n")
			fmt.Fprint(w, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"sequence_number\":4,\"output_index\":1,\"item\":{\"type\":\"function_call\",\"id\":\"fc_1\",\"call_id\":\"call_m1\",\"name\":\"ping_tool\",\"arguments\":\"{\\\"ok\\\":true}\"}}\n\n")
			fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":5,\"response\":{\"id\":\"resp_m1\",\"status\":\"completed\",\"model\":\"up-resp\",\"usage\":{\"input_tokens\":15,\"output_tokens\":7}}}\n\n")

		case strings.HasSuffix(r.URL.Path, "/v1/messages"):
			stream, _ := reqBody["stream"].(bool)
			if !stream {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"msg_m1","type":"message","role":"assistant","model":"up-claude","content":[{"type":"text","text":"matrix ok"},{"type":"tool_use","id":"call_m1","name":"ping_tool","input":{"ok":true}}],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":15,"output_tokens":7}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"up-claude\",\"content\":[],\"usage\":{\"input_tokens\":15}}}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"matrix ok\"}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_m1\",\"name\":\"ping_tool\",\"input\":{}}}\n\n")
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"ok\\\":true}\"}}\n\n")
			fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
			fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":7}}\n\n")
			fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")

		case strings.Contains(r.URL.Path, ":generateContent"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"matrix ok"},{"functionCall":{"id":"call_m1","name":"ping_tool","args":{"ok":true}}}]}}],"usageMetadata":{"promptTokenCount":15,"candidatesTokenCount":7,"totalTokenCount":22},"modelVersion":"up-gemini"}`)

		case strings.Contains(r.URL.Path, ":streamGenerateContent"):
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"matrix ok\"}]}}],\"modelVersion\":\"up-gemini\"}\n\n")
			fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"id\":\"call_m1\",\"name\":\"ping_tool\",\"args\":{\"ok\":true}}}]}}],\"usageMetadata\":{\"promptTokenCount\":15,\"candidatesTokenCount\":7,\"totalTokenCount\":22},\"modelVersion\":\"up-gemini\"}\n\n")

		default:
			http.Error(w, "unknown endpoint "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	makeClientRequest := func(clientProto Protocol, stream bool) map[string]any {
		switch clientProto {
		case ProtocolChat:
			return map[string]any{
				"model":  "public-unified",
				"stream": stream,
				"messages": []any{
					map[string]any{"role": "system", "content": "Be brief."},
					map[string]any{"role": "user", "content": "Run ping_tool"},
				},
				"tools": []any{
					map[string]any{
						"type": "function",
						"function": map[string]any{
							"name":       "ping_tool",
							"parameters": map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}},
						},
					},
				},
			}
		case ProtocolResponses:
			return map[string]any{
				"model":             "public-unified",
				"stream":            stream,
				"instructions":      "Be brief.",
				"max_output_tokens": 512,
				"input":             "Run ping_tool",
				"tools": []any{
					map[string]any{
						"type":       "function",
						"name":       "ping_tool",
						"parameters": map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}},
					},
				},
			}
		case ProtocolMessages:
			return map[string]any{
				"model":      "public-unified",
				"stream":     stream,
				"max_tokens": 512,
				"system":     "Be brief.",
				"messages": []any{
					map[string]any{"role": "user", "content": "Run ping_tool"},
				},
				"tools": []any{
					map[string]any{
						"name":         "ping_tool",
						"input_schema": map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}},
					},
				},
			}
		case ProtocolGemini:
			return map[string]any{
				"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "Be brief."}}},
				"contents": []any{
					map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Run ping_tool"}}},
				},
				"tools": []any{
					map[string]any{
						"functionDeclarations": []any{
							map[string]any{
								"name":       "ping_tool",
								"parameters": map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}},
							},
						},
					},
				},
			}
		}
		return nil
	}

	for _, clientProto := range protocols {
		for _, upProto := range protocols {
			for _, stream := range []bool{false, true} {
				mode := "json"
				if stream {
					mode = "sse"
				}
				name := fmt.Sprintf("%s_to_%s_%s", clientProto, upProto, mode)
				t.Run(name, func(t *testing.T) {
					rawReq := makeClientRequest(clientProto, stream)
					ir, err := DecodeCanonicalRequest(clientProto, rawReq, http.Header{}, IRDecodeOptions{})
					if err != nil {
						t.Fatalf("DecodeCanonicalRequest(%s): %v", clientProto, err)
					}
					if clientProto == ProtocolGemini {
						ir.Stream = stream
						ir.PublicModel = "public-unified"
					}
					if vErr := ValidateIRS7AndModalities(ir, []string{"text"}); vErr != nil {
						t.Fatalf("ValidateIRS7AndModalities: %v", vErr)
					}

					m := &manifest.Manifest{
						ID: "m-" + string(upProto),
						Upstream: manifest.Upstream{
							Protocol: string(upProto),
							URL:      upstreamSrv.URL + "/v1",
						},
					}
					rec := httptest.NewRecorder()
					usage, status, execErr := ExecuteCanonical(context.Background(), m, ir, clientProto, IRExecuteOptions{
						UpstreamModel:       "up-deployment-1",
						FallbackMaxTokens:   1024,
						OmitFailureResponse: true,
					}, rec)
					if execErr != nil || status != http.StatusOK {
						t.Fatalf("ExecuteCanonical failed: status=%d err=%v body=%s", status, execErr, rec.Body.String())
					}
					if usage["input_tokens"] != 15 || usage["output_tokens"] != 7 {
						t.Fatalf("unexpected usage: %v", usage)
					}
					if rec.Header().Get("X-Request-Id") != "req-matrix-4x4" {
						t.Fatalf("missing X-Request-Id propagation")
					}
					body := rec.Body.String()
					if !strings.Contains(body, "matrix ok") || !strings.Contains(body, "ping_tool") {
						t.Fatalf("client output missing assistant text or tool call:\n%s", body)
					}
				})
			}
		}
	}
}
