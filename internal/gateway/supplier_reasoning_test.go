package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/model"
)

func addSupplierTestRoute(t *testing.T, e *env, connID, supplierID, publicModel, upstreamModel string, protocol modelAPI, handler http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	hits := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("X-Request-Id", "req-"+connID)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	base := srv.URL
	if protocol != messagesAPI {
		base += "/v1"
	}
	ch := Channel{
		ID:            connID,
		Name:          "Conn " + connID,
		Protocol:      string(protocol),
		BaseURL:       base,
		PublicModel:   publicModel,
		UpstreamModel: upstreamModel,
		Priority:      10,
		Enabled:       true,
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create channel %s: %d %s", connID, code, raw)
	}
	e.g.channels.mu.Lock()
	for i := range e.g.channels.connections {
		if e.g.channels.connections[i].ID == connID {
			sid := supplierID
			e.g.channels.connections[i].ProviderID = &sid
		}
	}
	e.g.channels.mu.Unlock()
	setRouteProvider(t, e, connID, supplierID)

	return hits
}

func TestGatewaySupplierReasoningRewritesWarningsAndRefusals(t *testing.T) {
	model.ResetReasoningEnvelopeKey()

	cases := []struct {
		name          string
		supplierID    string
		upstreamModel string
		protocol      modelAPI
		path          string
		reqBody       map[string]any
		checkUpstream func(t *testing.T, got map[string]any)
	}{
		{
			name:          "qwen_chat_enable_thinking_and_max_tokens",
			supplierID:    "qwen",
			upstreamModel: "qwen-plus",
			protocol:      chatAPI,
			path:          "/v1/chat/completions",
			reqBody: map[string]any{
				"model":                 "pool",
				"reasoning_effort":      "medium",
				"max_completion_tokens": 8192,
				"messages":              []any{map[string]any{"role": "user", "content": "hi"}},
			},
			checkUpstream: func(t *testing.T, got map[string]any) {
				if got["enable_thinking"] != true || got["thinking_budget"] != float64(4096) || got["reasoning_effort"] != nil {
					t.Fatalf("qwen upstream payload mismatch: %#v", got)
				}
				if got["max_tokens"] != float64(8192) || got["max_completion_tokens"] != nil {
					t.Fatalf("qwen max_tokens rename mismatch: %#v", got)
				}
			},
		},
		{
			name:          "zhipu_chat_thinking_object",
			supplierID:    "zhipuai",
			upstreamModel: "glm-5.3",
			protocol:      chatAPI,
			path:          "/v1/chat/completions",
			reqBody: map[string]any{
				"model":            "pool",
				"reasoning_effort": "medium",
				"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			},
			checkUpstream: func(t *testing.T, got map[string]any) {
				th, _ := got["thinking"].(map[string]any)
				if th["type"] != "enabled" || got["reasoning_effort"] != "high" {
					t.Fatalf("zhipu upstream payload mismatch: %#v", got)
				}
			},
		},
		{
			name:          "minimax_chat_reasoning_split",
			supplierID:    "minimax-cn",
			upstreamModel: "MiniMax-M3.1-Flash",
			protocol:      chatAPI,
			path:          "/v1/chat/completions",
			reqBody: map[string]any{
				"model":            "pool",
				"reasoning_effort": "minimal",
				"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			},
			checkUpstream: func(t *testing.T, got map[string]any) {
				if got["reasoning_split"] != true || got["reasoning_effort"] != "low" {
					t.Fatalf("minimax upstream payload mismatch: %#v", got)
				}
			},
		},
		{
			name:          "deepseek_reasoner_strips_effort_without_budget",
			supplierID:    "deepseek",
			upstreamModel: "deepseek-reasoner",
			protocol:      chatAPI,
			path:          "/v1/chat/completions",
			reqBody: map[string]any{
				"model":            "pool",
				"reasoning_effort": "high",
				"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			},
			checkUpstream: func(t *testing.T, got map[string]any) {
				if got["reasoning_effort"] != nil {
					t.Fatalf("deepseek-reasoner should not receive reasoning_effort: %#v", got)
				}
			},
		},
		{
			name:          "moonshot_kimi_k2_5_thinking_enabled",
			supplierID:    "moonshotai-cn",
			upstreamModel: "kimi-k2.5",
			protocol:      chatAPI,
			path:          "/v1/chat/completions",
			reqBody: map[string]any{
				"model":            "pool",
				"reasoning_effort": "low",
				"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			},
			checkUpstream: func(t *testing.T, got map[string]any) {
				th, _ := got["thinking"].(map[string]any)
				if th["type"] != "enabled" || got["reasoning_effort"] != nil {
					t.Fatalf("moonshot kimi-k2.5 upstream payload mismatch: %#v", got)
				}
			},
		},
		{
			name:          "volcengine_responses_strips_default_parallel_tool_calls",
			supplierID:    "volcengine",
			upstreamModel: "doubao-seed-2-1-pro-260915",
			protocol:      responsesAPI,
			path:          "/v1/responses",
			reqBody: map[string]any{
				"model":               "pool",
				"input":               "hi",
				"tool_choice":         "auto",
				"parallel_tool_calls": true,
				"tools":               []any{map[string]any{"type": "function", "name": "ping", "parameters": map[string]any{"type": "object"}}},
			},
			checkUpstream: func(t *testing.T, got map[string]any) {
				if got["tool_choice"] != nil || got["parallel_tool_calls"] != nil {
					t.Fatalf("volcengine responses should strip default tool_choice/parallel_tool_calls: %#v", got)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			var mu sync.Mutex
			var gotUpstream map[string]any
			hits := addSupplierTestRoute(t, e, "c-"+tc.supplierID, tc.supplierID, "pool", tc.upstreamModel, tc.protocol, func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				mu.Lock()
				_ = json.Unmarshal(raw, &gotUpstream)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if tc.protocol == responsesAPI {
					io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","id":"m1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":8,"output_tokens":4}}`)
					return
				}
				io.WriteString(w, `{"id":"chat_1","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":8,"completion_tokens":4}}`)
			})

			b, _ := json.Marshal(tc.reqBody)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(string(b)))
			req.Header.Set("Authorization", "Bearer kb")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()

			if w.Code != http.StatusOK || hits.Load() != 1 {
				t.Fatalf("status=%d hits=%d body=%s", w.Code, hits.Load(), w.Body.String())
			}
			mu.Lock()
			tc.checkUpstream(t, gotUpstream)
			mu.Unlock()

			// Every rewrite must be visible in Warning + X-Tollarch-Warning headers AND recorded on meter.Attempt.Warnings.
			warnHeaders := w.Header().Values("Warning")
			tollarchWarn := w.Header().Get("X-Tollarch-Warning")
			if len(warnHeaders) == 0 || !strings.HasPrefix(warnHeaders[0], `299 tollarch "`) || tollarchWarn == "" {
				t.Fatalf("expected Warning and X-Tollarch-Warning headers, got Warning=%v X-Tollarch-Warning=%q", warnHeaders, tollarchWarn)
			}
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
			if len(rows) != 1 || len(rows[0].Attempts) != 1 || len(rows[0].Attempts[0].Warnings) == 0 {
				t.Fatalf("expected recorded attempt warnings in ledger, got %+v", rows)
			}

			// Verify /admin/api/audit exposes the recorded attempt warnings.
			code, trace, raw := e.do(http.MethodGet, "/admin/api/audit?request_id="+rows[0].RequestID, "ka", nil)
			if code != http.StatusOK {
				t.Fatalf("audit trace status=%d raw=%s", code, raw)
			}
			attemptMap := trace["rows"].([]any)[0].(map[string]any)["attempts"].([]any)[0].(map[string]any)
			auditWarns, _ := attemptMap["warnings"].([]any)
			if len(auditWarns) == 0 {
				t.Fatalf("expected warnings in /admin/api/audit attempt, got %v", attemptMap)
			}
		})
	}

	// Pre-egress refusal tests: 0 upstream hits and clear caller explanation when effort/control cannot take effect.
	t.Run("pre_egress_refusal_on_unrepresentable_control", func(t *testing.T) {
		e := setup(t)
		dsHits := addSupplierTestRoute(t, e, "ds-only", "deepseek", "ds-think", "deepseek-reasoner", chatAPI, poolReply(chatAPI))
		volcHits := addSupplierTestRoute(t, e, "volc-resp", "volcengine", "volc-resp", "doubao-seed-2-1-pro-260915", responsesAPI, poolReply(responsesAPI))

		for _, tc := range []struct {
			path string
			body string
			hits *atomic.Int32
		}{
			{"/v1/chat/completions", `{"model":"managed/ds-think","reasoning_effort":"none","messages":[{"role":"user","content":"hi"}]}`, dsHits},
			{"/v1/responses", `{"model":"managed/volc-resp","input":"hi","tool_choice":"required","tools":[{"type":"function","name":"f","parameters":{"type":"object"}}]}`, volcHits},
		} {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer kb")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()
			if w.Code != http.StatusBadRequest || tc.hits.Load() != 0 {
				t.Fatalf("path=%s expected 400 with 0 upstream hits, got code=%d hits=%d body=%s", tc.path, w.Code, tc.hits.Load(), w.Body.String())
			}
			if w.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("missing X-Tollarch-Request-Id on 400 refusal")
			}
		}

		// Hidden-provider mode (show_providers=false): warnings and 400 refusals never leak supplier IDs or X-Tollarch-Provider.
		e.g.setVisibilityCache(e.g.Access.SQLiteStore(), false, 1)
		qwenHits := addSupplierTestRoute(t, e, "qwen-hidden", "qwen", "hidden-qwen", "qwen-plus", chatAPI, poolReply(chatAPI))
		reqHidden := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"hidden-qwen","reasoning_effort":"medium","messages":[{"role":"user","content":"hi"}]}`))
		reqHidden.Header.Set("Authorization", "Bearer kb")
		reqHidden.Header.Set("Content-Type", "application/json")
		wHidden := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(wHidden, reqHidden)
		e.g.Bus.Wait()
		if wHidden.Code != http.StatusOK || qwenHits.Load() != 1 {
			t.Fatalf("hidden qwen status=%d hits=%d body=%s", wHidden.Code, qwenHits.Load(), wHidden.Body.String())
		}
		if wHidden.Header().Get("X-Tollarch-Provider") != "" {
			t.Fatalf("X-Tollarch-Provider leaked under show_providers=false: %v", wHidden.Header())
		}
		warnJoined := strings.ToLower(wHidden.Header().Get("X-Tollarch-Warning") + " " + strings.Join(wHidden.Header().Values("Warning"), " "))
		if !strings.Contains(warnJoined, "enable_thinking=true") || strings.Contains(warnJoined, "qwen") || strings.Contains(warnJoined, "alibaba") {
			t.Fatalf("expected supplier-neutral warning under show_providers=false, got %q", warnJoined)
		}
	})
}

func TestGatewayMultiTurnResponsesToolCallRestoresReasoningOnDeepSeekAndMoonshot(t *testing.T) {
	model.ResetReasoningEnvelopeKey()

	for _, supplier := range []struct {
		id            string
		thinkingModel string
		hybridModel   string
	}{
		{"deepseek", "deepseek-reasoner", "deepseek-chat"},
		{"moonshotai-cn", "kimi-k2-thinking", "kimi-k2.5"},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_stream_%v", supplier.id, stream), func(t *testing.T) {
				e := setup(t)
				turn := &atomic.Int32{}
				addSupplierTestRoute(t, e, "think-"+supplier.id, supplier.id, "think-pool", supplier.thinkingModel, chatAPI, func(w http.ResponseWriter, r *http.Request) {
					n := turn.Add(1)
					var got map[string]any
					_ = json.NewDecoder(r.Body).Decode(&got)
					if n == 1 {
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
							fmt.Fprint(w, `data: {"id":"t1","choices":[{"index":0,"delta":{"reasoning_content":"step 1 reasoning trace"}}],"usage":null}`+"\n\n")
							fmt.Fprint(w, `data: {"id":"t1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_abc","function":{"name":"lookup","arguments":"{\"q\":\"tollarch\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":9}}`+"\n\n")
							fmt.Fprint(w, "data: [DONE]\n\n")
							return
						}
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprint(w, `{"id":"t1","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","reasoning_content":"step 1 reasoning trace","tool_calls":[{"id":"call_abc","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"tollarch\"}"}}]}}],"usage":{"prompt_tokens":12,"completion_tokens":9}}`)
						return
					}
					// Turn 2: Simulate real DeepSeek / Moonshot strict validation: require non-empty reasoning_content on prior assistant tool-call message!
					msgs, _ := got["messages"].([]any)
					var foundToolAssistant bool
					for _, rawM := range msgs {
						m, _ := rawM.(map[string]any)
						if m["role"] == "assistant" && m["tool_calls"] != nil {
							foundToolAssistant = true
							rc, _ := m["reasoning_content"].(string)
							if rc != "step 1 reasoning trace" {
								w.Header().Set("Content-Type", "application/json")
								w.WriteHeader(http.StatusBadRequest)
								fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":"missing or wrong reasoning_content: %q"}}`, rc)
								return
							}
						}
					}
					if !foundToolAssistant {
						w.WriteHeader(http.StatusBadRequest)
						io.WriteString(w, `{"error":{"message":"missing assistant tool_calls"}}`)
						return
					}
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprint(w, `data: {"id":"t2","choices":[{"index":0,"delta":{"reasoning_content":"step 2 thought","content":"Final answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":25,"completion_tokens":10}}`+"\n\n")
						fmt.Fprint(w, "data: [DONE]\n\n")
						return
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"id":"t2","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","reasoning_content":"step 2 thought","content":"Final answer"}}],"usage":{"prompt_tokens":25,"completion_tokens":10}}`)
				})

				tools := []any{map[string]any{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object"}}}
				t1Body, _ := json.Marshal(map[string]any{
					"model":     "managed/think-pool",
					"stream":    stream,
					"reasoning": map[string]any{"effort": "high"},
					"tools":     tools,
					"input":     "Look up tollarch",
				})
				req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(t1Body)))
				req1.Header.Set("Authorization", "Bearer kb")
				req1.Header.Set("Content-Type", "application/json")
				w1 := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w1, req1)
				e.g.Bus.Wait()
				if w1.Code != http.StatusOK {
					t.Fatalf("turn 1 failed: %d %s", w1.Code, w1.Body.String())
				}
				pin := w1.Header().Get(sessionPinHeader)

				var reasoningItem, funcCallItem map[string]any
				if !stream {
					var r1 map[string]any
					if err := json.Unmarshal(w1.Body.Bytes(), &r1); err != nil {
						t.Fatal(err)
					}
					for _, rawIt := range r1["output"].([]any) {
						it := rawIt.(map[string]any)
						switch it["type"] {
						case "reasoning":
							reasoningItem = it
						case "function_call":
							funcCallItem = it
						}
					}
				} else {
					for _, blk := range strings.Split(w1.Body.String(), "\n\n") {
						if !strings.Contains(blk, "event: response.completed") {
							continue
						}
						for _, ln := range strings.Split(blk, "\n") {
							if after, ok := strings.CutPrefix(ln, "data: "); ok {
								var ev map[string]any
								_ = json.Unmarshal([]byte(after), &ev)
								for _, rawIt := range ev["response"].(map[string]any)["output"].([]any) {
									it := rawIt.(map[string]any)
									switch it["type"] {
									case "reasoning":
										reasoningItem = it
									case "function_call":
										funcCallItem = it
									}
								}
							}
						}
					}
				}
				if reasoningItem == nil || funcCallItem == nil {
					t.Fatalf("turn 1 missing reasoning or function_call: %s", w1.Body.String())
				}

				// Turn 2: send full Responses history + function_call_output.
				t2Body, _ := json.Marshal(map[string]any{
					"model":  "managed/think-pool",
					"stream": stream,
					"tools":  tools,
					"input": []any{
						map[string]any{"type": "message", "role": "user", "content": "Look up tollarch"},
						reasoningItem,
						funcCallItem,
						map[string]any{"type": "function_call_output", "call_id": "call_abc", "output": "found"},
					},
				})
				req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(t2Body)))
				req2.Header.Set("Authorization", "Bearer kb")
				req2.Header.Set("Content-Type", "application/json")
				if pin != "" {
					req2.Header.Set(sessionPinHeader, pin)
				}
				w2 := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w2, req2)
				e.g.Bus.Wait()
				if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), "Final answer") {
					t.Fatalf("turn 2 failed: code=%d body=%s", w2.Code, w2.Body.String())
				}

				// Turn 2 negative on thinking-only model: missing reasoning item -> refused with 400 session_pin_required before egress!
				hitsBefore := turn.Load()
				t2MissingBody, _ := json.Marshal(map[string]any{
					"model": "managed/think-pool",
					"tools": tools,
					"input": []any{
						map[string]any{"type": "message", "role": "user", "content": "Look up tollarch"},
						funcCallItem,
						map[string]any{"type": "function_call_output", "call_id": "call_abc", "output": "found"},
					},
				})
				reqMissing := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(t2MissingBody)))
				reqMissing.Header.Set("Authorization", "Bearer kb")
				reqMissing.Header.Set("Content-Type", "application/json")
				wMissing := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(wMissing, reqMissing)
				e.g.Bus.Wait()
				if wMissing.Code != http.StatusBadRequest || !strings.Contains(wMissing.Body.String(), "session_pin_required") || turn.Load() != hitsBefore {
					t.Fatalf("expected 400 session_pin_required with 0 extra upstream hits, got code=%d hitsDelta=%d body=%s",
						wMissing.Code, turn.Load()-hitsBefore, wMissing.Body.String())
				}
			})
		}

		// Hybrid model negative fallback: missing reasoning envelope turns thinking off with a visible Warning and NO placeholder reasoning_content.
		t.Run(supplier.id+"_hybrid_fallback_disables_thinking_with_warning", func(t *testing.T) {
			e := setup(t)
			addSupplierTestRoute(t, e, "hyb-"+supplier.id, supplier.id, "hyb-pool", supplier.hybridModel, chatAPI, func(w http.ResponseWriter, r *http.Request) {
				var got map[string]any
				_ = json.NewDecoder(r.Body).Decode(&got)
				th, _ := got["thinking"].(map[string]any)
				if th["type"] != "disabled" {
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprintf(w, `{"error":{"message":"expected thinking disabled, got %v"}}`, got["thinking"])
					return
				}
				for _, rawM := range got["messages"].([]any) {
					m, _ := rawM.(map[string]any)
					if m["role"] == "assistant" {
						if _, hasPlaceholder := m["reasoning_content"]; hasPlaceholder {
							w.WriteHeader(http.StatusBadRequest)
							io.WriteString(w, `{"error":{"message":"placeholder reasoning_content forbidden"}}`)
							return
						}
					}
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"h2","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hybrid ok"}}],"usage":{"prompt_tokens":15,"completion_tokens":5}}`)
			})

			body, _ := json.Marshal(map[string]any{
				"model":     "managed/hyb-pool",
				"reasoning": map[string]any{"effort": "high"},
				"tools":     []any{map[string]any{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object"}}},
				"input": []any{
					map[string]any{"type": "message", "role": "user", "content": "Look up tollarch"},
					map[string]any{"type": "function_call", "id": "fc_0", "call_id": "call_abc", "name": "lookup", "arguments": `{"q":"tollarch"}`},
					map[string]any{"type": "function_call_output", "call_id": "call_abc", "output": "found"},
				},
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer kb")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()
			if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("X-Tollarch-Warning"), "disabled thinking") {
				t.Fatalf("expected 200 OK with disabled-thinking warning, got code=%d hdr=%v body=%s", w.Code, w.Header(), w.Body.String())
			}
		})
	}
}
