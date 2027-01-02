package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestGeminiTranslationPairs drives all six Gemini translation directions end to
// end through the gateway: a real client request is translated to the upstream's
// own protocol, the scripted upstream answers with a tool call and usage, and the
// reply is translated back to the client's protocol and metered.
func TestGeminiTranslationPairs(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	for _, pair := range []struct{ client, upstream string }{
		{"openai-chat", "gemini"},
		{"anthropic", "gemini"},
		{"openai-responses", "gemini"},
		{"gemini", "openai-chat"},
		{"gemini", "anthropic"},
		{"gemini", "openai-responses"},
	} {
		for _, mode := range []string{"completion", "stream"} {
			t.Run(pair.client+"_via_"+pair.upstream+"_"+mode, func(t *testing.T) {
				e := setup(t)
				stream := mode == "stream"
				const publicModel, upstreamModel = "pair-model", "pair-upstream"
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					if r.Method != "POST" || r.URL.Path != geminiPairUpstreamPath(pair.upstream, upstreamModel, stream) {
						t.Errorf("unexpected upstream request %s %s", r.Method, r.URL.Path)
						return
					}
					var body map[string]any
					_ = json.Unmarshal(raw, &body)
					if pair.upstream == "gemini" {
						if stream && r.URL.Query().Get("alt") != "sse" {
							t.Errorf("gemini stream missing alt=sse: %q", r.URL.RawQuery)
						}
						if body["model"] != nil || !strings.Contains(string(raw), "functionDeclarations") {
							t.Errorf("gemini upstream body wrong: %s", raw)
						}
					} else {
						if body["model"] != upstreamModel || (body["stream"] == true) != stream {
							t.Errorf("upstream model/stream wrong: %s", raw)
						}
						if !geminiPairToolInProtocol(pair.upstream, body["tools"]) {
							t.Errorf("tool not in %s protocol: %s", pair.upstream, raw)
						}
					}
					writeGeminiPairReply(w, pair.upstream, mode)
				}))
				defer server.Close()
				c := geminiPairChannel(pair.upstream, server.URL, publicModel, upstreamModel)
				if code, _, raw := e.do("POST", "/admin/api/channels", "ka", c); code != 201 {
					t.Fatalf("create channel: %d %s", code, raw)
				}
				id, raw, code, ct := geminiPairClientRequest(t, e, pair.client, publicModel, "kb", stream)
				if code != 200 {
					t.Fatalf("client request: %d %s", code, raw)
				}
				wantCT := "application/json"
				if stream {
					wantCT = "text/event-stream"
				}
				if !strings.HasPrefix(ct, wantCT) {
					t.Errorf("Content-Type = %q, want %q", ct, wantCT)
				}
				validateGeminiPairResponse(t, pair.client, mode, raw)
				row := waitForAuditRow(t, e, id)
				if row.RequestedModel != publicModel || row.UpstreamModel != upstreamModel || row.Status != "ok" {
					t.Fatalf("wrong audit record: %+v", row)
				}
				quantities := map[string]float64{}
				for _, d := range row.Dims {
					quantities[d.Dim] = d.Quantity
				}
				if !maps.Equal(quantities, map[string]float64{"input_tokens": 11, "output_tokens": 7}) {
					t.Fatalf("recorded usage %v", quantities)
				}
			})
		}
	}
}

func geminiPairChannel(upstream, url, publicModel, upstreamModel string) Channel {
	base := url
	switch upstream {
	case "gemini":
		base += "/v1beta"
	case "openai-chat", "openai-responses":
		base += "/v1"
	}
	return Channel{ID: "pair-" + upstream, Name: "pair", Protocol: upstream, BaseURL: base,
		PublicModel: publicModel, UpstreamModel: upstreamModel, Enabled: true}
}

// TestGeminiTranslationFailClosed proves a Gemini history carrying a
// thoughtSignature is refused with 400 before any upstream egress, for every
// bridge target (P6: refuse, never drop the signature).
func TestGeminiTranslationFailClosed(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	for _, upstream := range []string{"openai-chat", "anthropic", "openai-responses"} {
		t.Run(upstream, func(t *testing.T) {
			e := setup(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected egress for untranslatable request: %s %s", r.Method, r.URL.Path)
			}))
			defer server.Close()
			c := geminiPairChannel(upstream, server.URL, "pair-model", "pair-upstream")
			if code, _, raw := e.do("POST", "/admin/api/channels", "ka", c); code != 201 {
				t.Fatalf("create channel: %d %s", code, raw)
			}
			body := map[string]any{"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{
					"functionCall":     map[string]any{"name": "lookup", "args": map[string]any{"q": 1}},
					"thoughtSignature": "opaque-signature",
				}}},
			}}
			raw, _ := json.Marshal(body)
			req, err := http.NewRequest("POST", e.srv.URL+"/v1beta/models/pair-model:generateContent", strings.NewReader(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Goog-Api-Key", "kb")
			res, err := e.srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			out, _ := io.ReadAll(res.Body)
			e.g.Bus.Wait()
			if res.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", res.StatusCode, out)
			}
			if !strings.Contains(string(out), "unsupported_request_format") {
				t.Fatalf("missing unsupported_request_format: %s", out)
			}
		})
	}
}

// TestGeminiCountTokensStaysNative proves countTokens never bridges protocols:
// a non-Gemini deployment is refused, a Gemini deployment proxies it natively.
func TestGeminiCountTokensStaysNative(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	for _, upstream := range []string{"openai-chat", "gemini"} {
		t.Run(upstream, func(t *testing.T) {
			e := setup(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if upstream != "gemini" {
					t.Errorf("unexpected egress for countTokens: %s %s", r.Method, r.URL.Path)
					return
				}
				if r.URL.Path != "/v1beta/models/pair-upstream:countTokens" {
					t.Errorf("upstream path = %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"totalTokens":11}`)
			}))
			defer server.Close()
			c := geminiPairChannel(upstream, server.URL, "pair-model", "pair-upstream")
			if code, _, raw := e.do("POST", "/admin/api/channels", "ka", c); code != 201 {
				t.Fatalf("create channel: %d %s", code, raw)
			}
			body := map[string]any{"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}},
			}}
			raw, _ := json.Marshal(body)
			req, err := http.NewRequest("POST", e.srv.URL+"/v1beta/models/pair-model:countTokens", strings.NewReader(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Goog-Api-Key", "kb")
			res, err := e.srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			out, _ := io.ReadAll(res.Body)
			e.g.Bus.Wait()
			if upstream != "gemini" {
				if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(out), "unsupported_request_format") {
					t.Fatalf("countTokens on %s: status %d, want 400 unsupported_request_format: %s", upstream, res.StatusCode, out)
				}
				return
			}
			if res.StatusCode != http.StatusOK || !strings.Contains(string(out), `"totalTokens":11`) {
				t.Fatalf("native countTokens: status %d: %s", res.StatusCode, out)
			}
		})
	}
}

func geminiPairUpstreamPath(upstream, model string, stream bool) string {
	switch upstream {
	case "gemini":
		action := "generateContent"
		if stream {
			action = "streamGenerateContent"
		}
		return "/v1beta/models/" + model + ":" + action
	case "anthropic":
		return "/v1/messages"
	case "openai-responses":
		return "/v1/responses"
	default:
		return "/v1/chat/completions"
	}
}

func geminiPairToolInProtocol(upstream string, tools any) bool {
	list, _ := tools.([]any)
	if len(list) != 1 {
		return false
	}
	tool, _ := list[0].(map[string]any)
	switch upstream {
	case "anthropic", "openai-responses":
		return tool["name"] == "lookup"
	default:
		fn, _ := tool["function"].(map[string]any)
		return fn["name"] == "lookup"
	}
}

func writeGeminiPairReply(w http.ResponseWriter, upstream, mode string) {
	stream := mode == "stream"
	switch upstream {
	case "openai-chat", "anthropic":
		writeProtocolReply(w, upstream, mode)
	case "gemini":
		if !stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"Checking"},{"functionCall":{"name":"lookup","args":{"q":1}}}]}}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Checking\"}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"lookup\",\"args\":{\"q\":1}}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[]}}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":7}}\n\n")
	case "openai-responses":
		if !stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"resp-1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking"}]},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{\"q\":1}"}],"usage":{"input_tokens":11,"output_tokens":7}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(name, fields string) {
			fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", name, name, fields)
		}
		send("response.output_text.delta", `,"delta":"Checking"`)
		send("response.output_item.added", `,"item":{"type":"function_call","id":"fc_0","call_id":"call-1","name":"lookup"}`)
		send("response.function_call_arguments.delta", `,"item_id":"fc_0","delta":"{\"q\":1}"`)
		send("response.completed", `,"response":{"id":"resp-1","status":"completed","usage":{"input_tokens":11,"output_tokens":7}}`)
	}
}

func geminiPairClientRequest(t *testing.T, e *env, client, model, key string, stream bool) (string, string, int, string) {
	t.Helper()
	var path string
	var body map[string]any
	switch client {
	case "gemini":
		action := "generateContent"
		if stream {
			action = "streamGenerateContent?alt=sse"
		}
		path = "/v1beta/models/" + model + ":" + action
		body = map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}}},
			"tools":            []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 64},
		}
	case "anthropic":
		path = "/v1/messages"
		body = map[string]any{"model": model, "max_tokens": 64, "stream": stream,
			"messages": []any{map[string]any{"role": "user", "content": "look up x"}},
			"tools":    []any{map[string]any{"name": "lookup", "input_schema": map[string]any{"type": "object"}}}}
	case "openai-responses":
		path = "/v1/responses"
		body = map[string]any{"model": model, "max_output_tokens": 64, "stream": stream, "input": "look up x",
			"tools": []any{map[string]any{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object"}}}}
	default:
		path = "/v1/chat/completions"
		body = map[string]any{"model": model, "max_tokens": 64, "stream": stream,
			"messages": []any{map[string]any{"role": "user", "content": "look up x"}},
			"tools":    []any{map[string]any{"type": "function", "function": map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}}}}
		if stream {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	switch client {
	case "anthropic":
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	case "gemini":
		req.Header.Set("X-Goog-Api-Key", key)
	default:
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	e.g.Bus.Wait()
	return res.Header.Get("X-Tollarch-Request-Id"), string(out), res.StatusCode, res.Header.Get("Content-Type")
}

func validateGeminiPairResponse(t *testing.T, client, mode, body string) {
	t.Helper()
	stream := mode == "stream"
	var fields []string
	switch client {
	case "gemini":
		fields = []string{"Checking", `"functionCall"`, `"name":"lookup"`, `"finishReason":"STOP"`, `"promptTokenCount":11`, `"candidatesTokenCount":7`}
	case "anthropic":
		fields = []string{"Checking", `"type":"tool_use"`, `"name":"lookup"`, `"stop_reason":"tool_use"`, `"input_tokens":11`, `"output_tokens":7`}
		if stream {
			fields = append(fields, "event: message_stop")
		}
	case "openai-responses":
		fields = []string{"Checking", `"type":"function_call"`, `"name":"lookup"`, `"status":"completed"`, `"input_tokens":11`, `"output_tokens":7`}
		if stream {
			fields = append(fields, "event: response.completed")
		}
	default:
		fields = []string{"Checking", `"name":"lookup"`, `"finish_reason":"tool_calls"`, `"prompt_tokens":11`, `"completion_tokens":7`}
		if stream {
			fields = append(fields, "data: [DONE]")
		}
	}
	for _, field := range fields {
		if !strings.Contains(body, field) {
			t.Errorf("missing %s in %s response: %s", field, client, body)
		}
	}
}
