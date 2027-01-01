package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
)

// TestGatewayCanonicalIR_4x4MatrixAndDeclarativeAllowedParams 验证网关 HTTP 层经由对称 Canonical IR Hub 的
// 全 4×4 协议矩阵（非流式 + 流式 SSE）以及基于热更新 catalog_overlays.json 的零代码协议扩展性。
func TestGatewayCanonicalIR_4x4MatrixAndDeclarativeAllowedParams(t *testing.T) {
	e := setup(t)
	if _, err := e.g.updateMemberVisibility(context.Background(), false, 0, e.g.defaultAuditActor()); err != nil {
		t.Fatalf("updateMemberVisibility: %v", err)
	}

	var mu sync.Mutex
	var lastUpstreamBody map[string]any

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		lastUpstreamBody = payload
		mu.Unlock()

		isStream := strings.Contains(r.URL.Path, "streamGenerateContent")
		if s, ok := payload["stream"].(bool); ok && s {
			isStream = true
		}

		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"id\":\"chatcmpl-ir\",\"object\":\"chat.completion.chunk\",\"model\":\"up-chat\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello-ir\"}}]}\n\n")
				fmt.Fprint(w, "data: {\"id\":\"chatcmpl-ir\",\"object\":\"chat.completion.chunk\",\"model\":\"up-chat\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
				fmt.Fprint(w, "data: {\"id\":\"chatcmpl-ir\",\"object\":\"chat.completion.chunk\",\"model\":\"up-chat\",\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4,\"total_tokens\":13}}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"chatcmpl-ir","object":"chat.completion","model":"up-chat","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hello-ir"}}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)

		case strings.HasSuffix(r.URL.Path, "/responses"):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_ir\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"up-resp\",\"output\":[]}}\n\n")
				fmt.Fprint(w, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"sequence_number\":1,\"output_index\":0,\"item\":{\"id\":\"msg_ir\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"in_progress\",\"content\":[]}}\n\n")
				fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":2,\"item_id\":\"msg_ir\",\"output_index\":0,\"content_index\":0,\"delta\":\"hello-ir\"}\n\n")
				fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":3,\"response\":{\"id\":\"resp_ir\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"up-resp\",\"output\":[{\"id\":\"msg_ir\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"hello-ir\"}]}],\"usage\":{\"input_tokens\":9,\"output_tokens\":4,\"total_tokens\":13}}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"resp_ir","object":"response","status":"completed","model":"up-resp","output":[{"id":"msg_ir","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello-ir"}]}],"usage":{"input_tokens":9,"output_tokens":4,"total_tokens":13}}`)

		case strings.HasSuffix(r.URL.Path, "/v1/messages"):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ir\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"up-msg\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":9,\"output_tokens\":0}}}\n\n")
				fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
				fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello-ir\"}}\n\n")
				fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
				fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n")
				fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"msg_ir","type":"message","role":"assistant","model":"up-msg","content":[{"type":"text","text":"hello-ir"}],"stop_reason":"end_turn","usage":{"input_tokens":9,"output_tokens":4}}`)

		default: // Gemini generateContent / streamGenerateContent
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello-ir\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":9,\"candidatesTokenCount\":4,\"totalTokenCount\":13}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello-ir"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":4,"totalTokenCount":13}}`)
		}
	}))
	t.Cleanup(upSrv.Close)

	upstreams := []struct {
		proto string
		pub   string
		upMod string
		base  string
	}{
		{"openai-chat", "hub-chat", "up-chat", upSrv.URL + "/v1"},
		{"openai-responses", "hub-resp", "up-resp", upSrv.URL + "/v1"},
		{"anthropic", "hub-msg", "up-msg", upSrv.URL},
		{"gemini", "hub-gem", "up-gem", upSrv.URL + "/v1beta"},
	}
	for _, u := range upstreams {
		provID := "openai"
		if u.proto == "anthropic" {
			provID = "anthropic"
		} else if u.proto == "gemini" {
			provID = "google"
		}
		ch := Channel{
			ID:            "ch-" + u.pub,
			Name:          u.pub,
			Protocol:      u.proto,
			BaseURL:       u.base,
			PublicModel:   u.pub,
			UpstreamModel: u.upMod,
			providerID:    provID,
			Enabled:       true,
		}
		if _, err := e.g.saveChannel(ch, true); err != nil {
			t.Fatalf("saveChannel %s: %v", u.pub, err)
		}
	}

	clients := []string{"openai-chat", "openai-responses", "anthropic", "gemini"}
	for _, clientProto := range clients {
		for _, up := range upstreams {
			for _, stream := range []bool{false, true} {
				name := fmt.Sprintf("%s_to_%s_stream=%t", clientProto, up.proto, stream)
				t.Run(name, func(t *testing.T) {
					var path string
					var body map[string]any
					hdr := http.Header{"Content-Type": []string{"application/json"}}
					switch clientProto {
					case "openai-chat":
						path = "/v1/chat/completions"
						hdr.Set("Authorization", "Bearer kb")
						body = map[string]any{
							"model":      up.pub,
							"stream":     stream,
							"max_tokens": 64,
							"messages":   []any{map[string]any{"role": "user", "content": "ping"}},
						}
					case "openai-responses":
						path = "/v1/responses"
						hdr.Set("Authorization", "Bearer kb")
						body = map[string]any{
							"model":             up.pub,
							"stream":            stream,
							"max_output_tokens": 64,
							"input":             "ping",
						}
					case "anthropic":
						path = "/v1/messages"
						hdr.Set("x-api-key", "kb")
						hdr.Set("anthropic-version", "2023-06-01")
						body = map[string]any{
							"model":      up.pub,
							"stream":     stream,
							"max_tokens": 64,
							"messages":   []any{map[string]any{"role": "user", "content": "ping"}},
						}
					case "gemini":
						action := "generateContent"
						if stream {
							action = "streamGenerateContent?alt=sse"
						}
						path = "/v1beta/models/" + up.pub + ":" + action
						hdr.Set("x-goog-api-key", "kb")
						body = map[string]any{
							"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "ping"}}}},
							"generationConfig": map[string]any{"maxOutputTokens": 64},
						}
					}

					rawReq, _ := json.Marshal(body)
					req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(rawReq))
					req.Header = hdr
					rec := httptest.NewRecorder()
					e.requestHandler().ServeHTTP(rec, req)
					e.g.Bus.Wait()

					if rec.Code != http.StatusOK {
						t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
					}
					if !strings.Contains(rec.Body.String(), "hello-ir") {
						t.Fatalf("missing translated reply text in %s", rec.Body.String())
					}
					// 验证对外成员隐藏模式下不会泄漏内部上游模型 ID。
					if strings.Contains(rec.Body.String(), up.upMod) {
						t.Fatalf("upstream model %q leaked in client reply: %s", up.upMod, rec.Body.String())
					}
				})
			}
		}
	}

	// 验证热加载 catalog_overlays.json 的声明式协议扩展性（AllowedParams + VendorOnlyParams）与 S7 共享凭据隔离。
	t.Run("declarative_overlay_allowed_and_vendor_only_params", func(t *testing.T) {
		e.g.Catalog.SetModels("openai", catalog.Model{ID: "up-resp", Name: "Up Resp"})
		e.g.Catalog.SetModels("anthropic", catalog.Model{ID: "up-msg", Name: "Up Msg"})
		overlayJSON := []byte(`{
			"schema_version": 1,
			"wire_rules": [
				{
					"prefixes_any": ["up-resp"],
					"wire_constraints": {
						"allowed_params": ["future_2027_effort", "openai_only_flag"],
						"vendor_only_params": ["openai_only_flag"]
					}
				}
			]
		}`)
		if err := e.g.Catalog.ApplyOverlaysJSON(overlayJSON); err != nil {
			t.Fatalf("ApplyOverlaysJSON: %v", err)
		}

		// 1. 已声明的 future_2027_effort 在 /v1/responses 同协议路径无损直达上游，不触发 S7 误拒。
		reqBody := `{"model":"hub-resp","input":"hi","future_2027_effort":"ultra","openai_only_flag":true}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer kb")
		rec := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(rec, req)
		e.g.Bus.Wait()
		if rec.Code != http.StatusOK {
			t.Fatalf("declared allowed_params rejected: status=%d body=%s", rec.Code, rec.Body.String())
		}
		mu.Lock()
		gotEffort := lastUpstreamBody["future_2027_effort"]
		gotFlag := lastUpstreamBody["openai_only_flag"]
		mu.Unlock()
		if gotEffort != "ultra" || gotFlag != true {
			t.Fatalf("declared allowed_params lost upstream: effort=%v flag=%v", gotEffort, gotFlag)
		}

		// 2. 未声明的未知字段仍被 S7 fail-closed 拦截（400 unsupported_model_input），且真正的 S7 禁令（store: true）绝不被绕过。
		for _, blockedReq := range []string{
			`{"model":"hub-resp","input":"hi","undeclared_state_ref":"id_123"}`,
			`{"model":"hub-resp","input":"hi","store":true}`,
		} {
			bReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(blockedReq))
			bReq.Header.Set("Content-Type", "application/json")
			bReq.Header.Set("Authorization", "Bearer kb")
			bRec := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(bRec, bReq)
			e.g.Bus.Wait()
			if bRec.Code != http.StatusBadRequest || !strings.Contains(bRec.Body.String(), "unsupported_model_input") {
				t.Fatalf("expected 400 unsupported_model_input for %s, got %d %s", blockedReq, bRec.Code, bRec.Body.String())
			}
		}

		// 3. 跨供应商（Chat -> Anthropic Messages）时，声明为 vendor_only_params 的参数自动剥离并记录 X-Tollarch-Compat-Warnings。
		e.g.Catalog.ApplyOverlaysJSON([]byte(`{
			"schema_version": 1,
			"wire_rules": [
				{
					"prefixes_any": ["up-msg"],
					"wire_constraints": {
						"vendor_only_params": ["vendor_trace_tag"]
					}
				}
			]
		}`))
		crossReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
			`{"model":"hub-msg","max_tokens":32,"vendor_trace_tag":"v1","messages":[{"role":"user","content":"hi"}]}`,
		))
		crossReq.Header.Set("Content-Type", "application/json")
		crossReq.Header.Set("Authorization", "Bearer kb")
		crossRec := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(crossRec, crossReq)
		e.g.Bus.Wait()
		if crossRec.Code != http.StatusOK {
			t.Fatalf("vendor_only_params cross-dialect failed: %d %s", crossRec.Code, crossRec.Body.String())
		}
		if !strings.Contains(crossRec.Header().Get("X-Tollarch-Compat-Warnings"), "auto_stripped_vendor_param:vendor_trace_tag") {
			t.Fatalf("expected auto_stripped_vendor_param warning, got %q", crossRec.Header().Get("X-Tollarch-Compat-Warnings"))
		}
	})
}
