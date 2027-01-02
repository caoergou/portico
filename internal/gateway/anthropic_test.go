package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/model"
)

func (e *env) anthropic(key string, body map[string]any) (int, string) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", e.srv.URL+"/v1/messages", bytes.NewReader(b))
	req.Header.Set("x-api-key", key) // Claude Code with ANTHROPIC_API_KEY
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	e.g.Bus.Wait()
	return resp.StatusCode, string(raw)
}

func TestMessagesAliasAndTranslation(t *testing.T) {
	e := setup(t)
	e.g.Cfg.ModelAliases = map[string]string{"claude-*": "mock/echo"}
	code, raw := e.anthropic("kb", map[string]any{"model": "claude-sonnet-4-5", "max_tokens": 100,
		"system": "be brief", "messages": []any{map[string]any{"role": "user", "content": "hi from claude code"}}})
	if code != 200 || !strings.Contains(raw, `"type":"message"`) || !strings.Contains(raw, "You said: hi from claude code") || !strings.Contains(raw, `"stop_reason":"end_turn"`) {
		t.Fatalf("%d %s", code, raw)
	}
	if row := mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]; row.Capability != "model:mock/echo" || row.Dims[0].Quantity == 0 {
		t.Fatalf("ledger %+v", row)
	}
}

func TestMessagesStreamAndToolUse(t *testing.T) {
	e := setup(t)
	e.g.Cfg.ModelAliases = map[string]string{"claude-*": "mock/echo"}
	code, raw := e.anthropic("kb", map[string]any{"model": "claude-haiku", "max_tokens": 50, "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "stream please"}}}}})
	for _, want := range []string{"event: message_start", "event: content_block_delta", "text_delta", "event: message_delta", "event: message_stop"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("missing %s (%d):\n%s", want, code, raw)
		}
	}
	tools := []any{map[string]any{"name": "lookup", "description": "look up", "input_schema": map[string]any{"type": "object"}}}
	_, raw = e.anthropic("kb", map[string]any{"model": "claude-x", "max_tokens": 50, "tools": tools,
		"messages": []any{map[string]any{"role": "user", "content": "please #tool"}}})
	if !strings.Contains(raw, `"type":"tool_use"`) || !strings.Contains(raw, `"name":"lookup"`) || !strings.Contains(raw, `"stop_reason":"tool_use"`) {
		t.Fatalf("tool_use: %s", raw)
	}
	_, raw = e.anthropic("kb", map[string]any{"model": "claude-x", "max_tokens": 50, "stream": true, "tools": tools,
		"messages": []any{map[string]any{"role": "user", "content": "please #tool"}}})
	if !strings.Contains(raw, "input_json_delta") || !strings.Contains(raw, `"stop_reason":"tool_use"`) {
		t.Fatalf("stream tool_use: %s", raw)
	}
	// tool_result round trip is accepted
	code, raw = e.anthropic("kb", map[string]any{"model": "claude-x", "max_tokens": 50, "messages": []any{
		map[string]any{"role": "user", "content": "q"},
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "lookup", "input": map[string]any{"a": 1}}}},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "42"}}},
	}})
	if code != 200 {
		t.Fatalf("tool_result: %d %s", code, raw)
	}
}

func TestMessagesErrorsUseAnthropicEnvelope(t *testing.T) {
	e := setup(t)
	code, raw := e.anthropic("nope", map[string]any{"model": "claude-x"})
	if code != 401 || !strings.Contains(raw, `"type": "error"`) || !strings.Contains(raw, "authentication_error") {
		t.Fatalf("%d %s", code, raw)
	}
	code, raw = e.anthropic("kc", map[string]any{"model": "mock/echo", "messages": []any{}})
	if code != 403 || !strings.Contains(raw, `"permission_error"`) {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestManagedChannelRejectsUnsupportedTranslationBeforeCallingSupplier(t *testing.T) {
	e := setup(t)
	var upstreamCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	for _, protocol := range []string{"openai-chat", "anthropic"} {
		channel := Channel{ID: protocol, Name: protocol, Protocol: protocol, BaseURL: server.URL,
			PublicModel: "trial-" + protocol, UpstreamModel: "a-deployment", Enabled: true}
		if status, _, raw := e.do("POST", "/admin/api/channels", "ka", channel); status != 201 {
			t.Fatalf("create channel: %d %s", status, raw)
		}
	}
	e.g.Cfg.Profile = "selfhost"
	for _, tc := range []struct{ name, client, want, request string }{
		{"malformed base64 image without media_type", "anthropic", "image", `"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image","source":{"type":"base64","data":"image-only-for-test"}}]}]`},
		{"image in tool result", "anthropic", "image", `"stream":true,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}]}]`},
		{"document block", "anthropic", "document", `"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]`},
		{"server tool use block", "anthropic", "server_tool_use", `"messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"tollarch"}}]},{"role":"user","content":"next"}]`},
		{"hosted search alongside custom tool", "anthropic", "web_search", `"tools":[{"name":"local","input_schema":{"type":"object"}},{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"search"}]`},
		{"strict output format", "anthropic", "output_config", `"output_config":{"format":{"type":"json_schema"}},"messages":[{"role":"user","content":"data"}]`},
		{"top_k sampling parameter", "anthropic", "top_k", `"top_k":40,"messages":[{"role":"user","content":"data"}]`},
		{"unknown top level field", "anthropic", "cannot translate", `"custom_unrecognized_field":true,"messages":[{"role":"user","content":"data"}]`},
		{"reverse image", "openai-chat", "non-text", `"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/test.png"}}]}]`},
		{"reverse non-function tool", "openai-chat", "non-function", `"stream":true,"tools":[{"type":"custom","custom":{"name":"edit"}}],"messages":[{"role":"user","content":"edit"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := "trial-anthropic"
			if tc.client == "anthropic" {
				target = "trial-openai-chat"
			}
			req := httptest.NewRequest("POST", protocolPath(tc.client), strings.NewReader(
				fmt.Sprintf(`{"model":%q,"max_tokens":20,%s}`, target, tc.request)))
			req.Header.Set("Authorization", "Bearer kb")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()

			var envelope struct {
				Type  string
				Error struct {
					Type, Message, Code, Param string
					NextStep                   string `json:"next_step"`
				}
			}
			if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &envelope) != nil ||
				envelope.Error.Type != "invalid_request_error" || envelope.Error.Code != "unsupported_request_format" ||
				!strings.Contains(envelope.Error.Message, tc.want) || envelope.Error.NextStep == "" ||
				(tc.client == "anthropic") != (envelope.Type == "error") ||
				(tc.client == "openai-chat" && envelope.Error.Param != map[string]string{"non-text": "messages", "non-function": "tools"}[tc.want]) {
				t.Fatalf("response: %d %s", w.Code, w.Body.String())
			}
			if calls := upstreamCalls.Load(); calls != 0 {
				t.Fatalf("rejected request reached supplier: %d calls", calls)
			}
			row := mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]
			if w.Header().Get("X-Tollarch-Request-Id") == "" || row.RequestID != w.Header().Get("X-Tollarch-Request-Id") ||
				row.Status != "error" || row.RequestedModel != target || row.Plugin != "" || row.UpstreamModel != "" ||
				len(row.Dims) != 0 || w.Header().Get("X-Tollarch-Provider") != "" {
				t.Fatalf("audit does not describe a local rejection: %+v", row)
			}
		})
	}
}

func TestMessagesToChatCodingSessionFailedToolImagesAndCacheControl(t *testing.T) {
	t.Cleanup(model.ResetReasoningEnvelopeKey)
	if err := model.SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x37}, 32)); err != nil {
		t.Fatal(err)
	}
	portableEnv, err := model.SealReasoningEnvelope(model.ReasoningEnvelopePayload{
		ProviderFamily: "openai",
		ModelID:        "gpt-5",
		Kind:           model.ReasoningKindOpenAIEncrypted,
		RawData:        "enc_prev_turn",
		Thinking:       "inspecting build error",
	})
	if err != nil {
		t.Fatal(err)
	}

	e := setup(t)
	var seenBodies []map[string]any
	var seenBeta []string
	chatUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenBeta = append(seenBeta, r.Header.Get("anthropic-beta"))
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode upstream request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		seenBodies = append(seenBodies, payload)
		if stream, _ := payload["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"id":"chatcmpl-289s","object":"chat.completion.chunk","model":"chat-coder","choices":[{"index":0,"delta":{"role":"assistant","content":"Fixed the failing test."}}]}`+"\n\n")
			fmt.Fprint(w, `data: {"id":"chatcmpl-289s","object":"chat.completion.chunk","model":"chat-coder","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
			fmt.Fprint(w, `data: {"id":"chatcmpl-289s","object":"chat.completion.chunk","model":"chat-coder","choices":[],"usage":{"prompt_tokens":28,"completion_tokens":6,"total_tokens":34}}`+"\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-289","object":"chat.completion","model":"chat-coder","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"Fixed the failing test."}}],"usage":{"prompt_tokens":28,"completion_tokens":6,"total_tokens":34}}`)
	}))
	t.Cleanup(chatUpstream.Close)

	ch := Channel{
		ID:              "chat-coder",
		Name:            "Chat Coder",
		Protocol:        "openai-chat",
		BaseURL:         chatUpstream.URL + "/v1",
		PublicModel:     "coding-chat",
		UpstreamModel:   "chat-coder",
		InputModalities: []string{"text", "image"},
		Enabled:         true,
	}
	if status, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); status != http.StatusCreated {
		t.Fatalf("create channel: %d %s", status, raw)
	}
	e.g.Cfg.Profile = "selfhost"

	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			seenBodies = nil
			reqBody := map[string]any{
				"model":         "coding-chat",
				"max_tokens":    256,
				"stream":        stream,
				"cache_control": map[string]any{"type": "ephemeral"},
				// Claude Code sends context editing settings; Chat sends the full history instead.
				"context_management": map[string]any{"edits": []any{map[string]any{"type": "clear_tool_uses_20250919"}}},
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
						"description":   "Run command",
						"input_schema":  map[string]any{"type": "object"},
						"cache_control": map[string]any{"type": "ephemeral"},
					},
				},
				"messages": []any{
					map[string]any{"role": "user", "content": "Run the test suite"},
					map[string]any{
						"role": "assistant",
						"content": []any{
							model.EmbedReasoningInMessages("inspecting build error", portableEnv, false),
							map[string]any{"type": "text", "text": "Running tests now.", "cache_control": map[string]any{"type": "ephemeral"}},
							map[string]any{"type": "tool_use", "id": "toolu_fail_1", "name": "bash", "input": map[string]any{"cmd": "go test ./..."}, "cache_control": map[string]any{"type": "ephemeral"}},
						},
					},
					map[string]any{
						"role": "user",
						"content": []any{
							map[string]any{
								"type":          "tool_result",
								"tool_use_id":   "toolu_fail_1",
								"is_error":      true,
								"cache_control": map[string]any{"type": "ephemeral"},
								"content": []any{
									map[string]any{"type": "text", "text": "exit status 1: undefined: foo", "cache_control": map[string]any{"type": "ephemeral"}},
								},
							},
							map[string]any{"type": "text", "text": "Here is the failing UI screenshot:"},
							map[string]any{
								"type":          "image",
								"cache_control": map[string]any{"type": "ephemeral"},
								"source": map[string]any{
									"type":       "base64",
									"media_type": "image/png",
									"data":       "iVBORw0KGgo=",
								},
							},
							map[string]any{
								"type": "image",
								"source": map[string]any{
									"type": "url",
									"url":  "https://example.com/diff.png",
								},
							},
						},
					},
				},
			}
			rawReq, _ := json.Marshal(reqBody)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(rawReq))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("x-api-key", "kb")
			req.Header.Set("anthropic-version", "2023-06-01")
			req.Header.Set("anthropic-beta", "claude-code-20250219,context-management-2025-06-27")
			seenBeta = nil
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()

			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Fixed the failing test.") {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			compatWarns := w.Header().Get("X-Tollarch-Compat-Warnings")
			if !strings.Contains(compatWarns, model.WarnStrippedUnsupportedCacheControl) {
				t.Fatalf("expected %s in X-Tollarch-Compat-Warnings, got %q", model.WarnStrippedUnsupportedCacheControl, compatWarns)
			}
			if !strings.Contains(compatWarns, model.WarnStrippedForeignReasoningEnvelope) {
				t.Fatalf("expected %s in X-Tollarch-Compat-Warnings, got %q", model.WarnStrippedForeignReasoningEnvelope, compatWarns)
			}
			for _, k := range []string{"anthropic-beta", "context_management"} {
				if !strings.Contains(compatWarns, model.WarnAutoStrippedVendorParamPrefix+k) {
					t.Fatalf("expected stripped %s in X-Tollarch-Compat-Warnings, got %q", k, compatWarns)
				}
			}
			if len(seenBeta) != 1 || seenBeta[0] != "" || seenBodies[0]["context_management"] != nil {
				t.Fatalf("Anthropic extensions reached the Chat supplier: beta=%q body=%v", seenBeta, seenBodies)
			}
			if len(seenBodies) != 1 {
				t.Fatalf("expected 1 upstream call, got %d", len(seenBodies))
			}
			rawUpstream, _ := json.Marshal(seenBodies[0])
			if strings.Contains(string(rawUpstream), "cache_control") {
				t.Fatalf("cache_control leaked upstream: %s", rawUpstream)
			}
			if strings.Contains(string(rawUpstream), "enc_prev_turn") || strings.Contains(string(rawUpstream), "inspecting build error") {
				t.Fatalf("foreign thinking leaked upstream: %s", rawUpstream)
			}

			upMsgs := seenBodies[0]["messages"].([]any)
			if len(upMsgs) != 5 {
				t.Fatalf("expected 5 upstream messages (system, user, assistant, tool, user), got %d: %#v", len(upMsgs), upMsgs)
			}
			toolMsg := upMsgs[3].(map[string]any)
			if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "toolu_fail_1" || toolMsg["content"] != "[tool_error]\nexit status 1: undefined: foo" {
				t.Fatalf("unexpected translated tool message: %#v", toolMsg)
			}
			userImgMsg := upMsgs[4].(map[string]any)
			wantParts := []any{
				map[string]any{"type": "text", "text": "Here is the failing UI screenshot:"},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,iVBORw0KGgo="}},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/diff.png"}},
			}
			if userImgMsg["role"] != "user" || !reflect.DeepEqual(userImgMsg["content"], wantParts) {
				t.Fatalf("unexpected translated user image message: %#v, want %#v", userImgMsg, wantParts)
			}
		})
	}
}

// The provider can enable thinking by default without the Chat client asking
// for it. Fake sentinel values exercise the private fields without real data.
func TestChatViaMessagesWithDefaultThinking(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tool := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t/tool=%t", stream, tool), func(t *testing.T) {
				e := setup(t)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var request map[string]any
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Error(err)
					}
					if _, exists := request["thinking"]; exists {
						t.Error("adapter overrode native provider thinking default")
					}
					block := `{"type":"text","text":"public answer"}`
					stop := "end_turn"
					if tool {
						block = `{"type":"tool_use","id":"c1","name":"get_value","input":{}}`
						stop = "tool_use"
					}
					if !stream {
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprintf(w, `{"id":"m","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"private-start","signature":"private-signature"},{"type":"redacted_thinking","data":"private-redaction"},%s],"stop_reason":%q,"usage":{"input_tokens":4,"output_tokens":9}}`, block, stop)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					send := func(event string) { fmt.Fprintf(w, "data: %s\n\n", event) }
					send(`{"type":"message_start","message":{"id":"m","usage":{"input_tokens":4}}}`)
					send(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"private-start"}}`)
					send(`{"type":"ping"}`)
					send(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"private-delta"}}`)
					send(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"private-signature"}}`)
					send(`{"type":"content_block_stop","index":0}`)
					send(`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"private-redaction"}}`)
					send(`{"type":"content_block_stop","index":1}`)
					send(fmt.Sprintf(`{"type":"content_block_start","index":2,"content_block":%s}`, block))
					send(`{"type":"content_block_stop","index":2}`)
					send(fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":9}}`, stop))
					send(`{"type":"message_stop"}`)
				}))
				t.Cleanup(server.Close)
				c := Channel{ID: "thinking", Name: "Training model", BaseURL: server.URL, Protocol: "anthropic",
					PublicModel: "chat-alias", UpstreamModel: "default-thinking", Enabled: true}
				if _, err := e.g.saveChannel(c, true); err != nil {
					t.Fatal(err)
				}
				e.g.Cfg.Profile = "selfhost"
				w := httptest.NewRecorder()
				req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(fmt.Sprintf(
					`{"model":"chat-alias","messages":[{"role":"user","content":"hi"}],"stream":%t,"stream_options":{"include_usage":true}}`, stream)))
				req.Header.Set("Authorization", "Bearer kb")
				e.requestHandler().ServeHTTP(w, req)
				e.g.Bus.Wait()
				result := w.Body.String()
				if strings.Contains(result, "private-") || strings.Contains(result, "get_value") {
					t.Fatalf("protected state or unusable tool escaped: %s", result)
				}
				row := mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]
				if row.Plugin != "channel-thinking" || row.RequestID == "" || row.RequestID != w.Header().Get("X-Tollarch-Request-Id") {
					t.Fatalf("missing actual supplier attribution: %+v", row)
				}
				if tool {
					if (stream && w.Code != 200) || (!stream && w.Code != 502) || !strings.Contains(result, "incompatible_tool_history") ||
						strings.Contains(result, "[DONE]") || row.Status != "error" {
						t.Fatalf("unrepresentable tool turn: %d %s %+v", w.Code, result, row)
					}
				} else if w.Code != 200 || !strings.Contains(result, "public answer") || !strings.Contains(result, `"completion_tokens":9`) ||
					strings.Contains(result, "[DONE]") != stream || row.Status != "ok" {
					t.Fatalf("public answer and usage: %d %s %+v", w.Code, result, row)
				}
			})
		}
	}
}
