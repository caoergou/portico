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

func chatManifest(baseURL string) *manifest.Manifest {
	return &manifest.Manifest{
		Upstream:   manifest.Upstream{Protocol: "openai-chat", URL: baseURL},
		SecretFunc: func(string) string { return "test-key" },
	}
}

func geminiContentsOf(t *testing.T, out map[string]any) []geminiContent {
	t.Helper()
	raw, err := json.Marshal(out["contents"])
	if err != nil {
		t.Fatal(err)
	}
	var c []geminiContent
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func geminiSystemOf(t *testing.T, out map[string]any) geminiContent {
	t.Helper()
	raw, err := json.Marshal(out["systemInstruction"])
	if err != nil {
		t.Fatal(err)
	}
	var c geminiContent
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestChatToGeminiRequest(t *testing.T) {
	body := map[string]any{
		"model": "pool", "stream": true, "temperature": 0.5, "top_p": 0.9, "max_tokens": float64(64),
		"stop": []any{"END"},
		"messages": []any{
			map[string]any{"role": "system", "content": "be brief"},
			map[string]any{"role": "user", "content": "hi"},
		},
		"tools": []any{map[string]any{"type": "function", "function": map[string]any{
			"name": "lookup", "description": "find", "parameters": map[string]any{"type": "object"}}}},
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}},
	}
	out, err := ChatToGemini(body)
	if err != nil {
		t.Fatal(err)
	}
	if out["model"] != nil || out["stream"] != nil {
		t.Fatalf("model/stream must not enter the Gemini body: %#v", out)
	}
	gen, _ := out["generationConfig"].(map[string]any)
	if gen["temperature"] != 0.5 || gen["topP"] != 0.9 || gen["maxOutputTokens"] != float64(64) {
		t.Fatalf("generationConfig = %#v", gen)
	}
	sys := geminiSystemOf(t, out)
	if len(sys.Parts) != 1 || sys.Parts[0].Text != "be brief" {
		t.Fatalf("systemInstruction = %#v", sys)
	}
	contents := geminiContentsOf(t, out)
	if len(contents) != 1 || contents[0].Role != "user" || contents[0].Parts[0].Text != "hi" {
		t.Fatalf("contents = %#v", contents)
	}
	tc, _ := out["toolConfig"].(map[string]any)
	fcc, _ := tc["functionCallingConfig"].(map[string]any)
	if fcc["mode"] != "ANY" {
		t.Fatalf("toolConfig = %#v", tc)
	}
}

func TestChatGeminiToolRoundTrip(t *testing.T) {
	chat := map[string]any{
		"model": "pool",
		"messages": []any{
			map[string]any{"role": "user", "content": "look up x"},
			map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{
				map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{"q":1}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "content": `{"answer":42}`},
		},
	}
	gem, err := ChatToGemini(chat)
	if err != nil {
		t.Fatal(err)
	}
	contents := geminiContentsOf(t, gem)
	if len(contents) != 3 {
		t.Fatalf("contents = %#v", contents)
	}
	call := contents[1].Parts[0].FunctionCall
	if call == nil || call.Name != "lookup" || string(call.Args) != `{"q":1}` {
		t.Fatalf("functionCall = %#v", call)
	}
	resp := contents[2].Parts[0].FunctionResponse
	if resp == nil || resp.Name != "lookup" || string(resp.Response) != `{"answer":42}` {
		t.Fatalf("functionResponse = %#v", resp)
	}
	// Plain text tool results are wrapped so no text is lost.
	chat["messages"].([]any)[2] = map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "plain"}
	gem, err = ChatToGemini(chat)
	if err != nil {
		t.Fatal(err)
	}
	resp = geminiContentsOf(t, gem)[2].Parts[0].FunctionResponse
	if string(resp.Response) != `{"result":"plain"}` {
		t.Fatalf("wrapped response = %s", resp.Response)
	}
}

func TestChatToGeminiRejectsUnrepresentable(t *testing.T) {
	for _, body := range []map[string]any{
		{"model": "p", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "reasoning_effort": "low"},
		{"model": "p", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "n": float64(2)},
		{"model": "p", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "parallel_tool_calls": false},
		{"model": "p", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "response_format": map[string]any{"type": "json_object"}},
		{"model": "p", "messages": []any{map[string]any{"role": "assistant", "content": "hi", "reasoning_content": "secret"}}},
		{"model": "p", "messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example/x.png"}}}}}},
		{"model": "p", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "tools": []any{map[string]any{"type": "web_search"}}},
	} {
		if _, err := ChatToGemini(body); err == nil {
			t.Fatalf("accepted %#v", body)
		}
	}
}

func TestGeminiToChatRequest(t *testing.T) {
	body := map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "be brief"}}},
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "lookup", "args": map[string]any{"q": 1}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "lookup", "response": map[string]any{"answer": 42}}}}},
		},
		"generationConfig": map[string]any{"temperature": 0.5, "maxOutputTokens": float64(64), "stopSequences": []any{"END"}},
		"tools":            []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}}}},
		"toolConfig":       map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY", "allowedFunctionNames": []any{"lookup"}}},
	}
	out, err := GeminiToChat(body, true)
	if err != nil {
		t.Fatal(err)
	}
	if out["stream"] != true || out["max_tokens"] != float64(64) || out["temperature"] != 0.5 {
		t.Fatalf("options = %#v", out)
	}
	msgs, _ := out["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("messages = %#v", msgs)
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("system message = %#v", msgs[0])
	}
	assistant := msgs[2].(map[string]any)
	calls, _ := assistant["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("tool_calls = %#v", assistant)
	}
	callID := calls[0].(map[string]any)["id"].(string)
	tool := msgs[3].(map[string]any)
	if tool["role"] != "tool" || tool["tool_call_id"] != callID || tool["content"] != `{"answer":42}` {
		t.Fatalf("tool message = %#v", tool)
	}
	choice, _ := out["tool_choice"].(map[string]any)
	if choice["type"] != "function" {
		t.Fatalf("tool_choice = %#v", out["tool_choice"])
	}
}

func TestGeminiToChatRejectsUnrepresentable(t *testing.T) {
	for _, body := range []map[string]any{
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi", "thoughtSignature": "sig"}}}}},
		{"contents": []any{map[string]any{"role": "model", "parts": []any{map[string]any{"text": "thinking", "thought": true}}}}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "safetySettings": []any{}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "labels": map[string]any{"a": "b"}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "generationConfig": map[string]any{"thinkingConfig": map[string]any{"thinkingBudget": 100}}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "generationConfig": map[string]any{"responseMimeType": "application/json"}},
	} {
		if _, err := GeminiToChat(body, false); err == nil {
			t.Fatalf("accepted %#v", body)
		}
	}
}

func TestGeminiCompletionToChatUsageAndTools(t *testing.T) {
	raw := []byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"Checking"},{"functionCall":{"name":"lookup","args":{"q":1}}}]}}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":20,"candidatesTokenCount":30,"thoughtsTokenCount":10}}`)
	reply, usage, err := parseGeminiCompletion(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := geminiCompletionToChat(reply, "pool", usage)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	s := string(b)
	for _, want := range []string{`"finish_reason":"tool_calls"`, `"name":"lookup"`, `"prompt_tokens":100`, `"completion_tokens":40`, `"cached_tokens":20`, `"model":"pool"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
}

func TestGeminiCompletionToChatSignedToolHistoryRefused(t *testing.T) {
	raw := []byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{}},"thoughtSignature":"sig"}]}}]}`)
	reply, usage, err := parseGeminiCompletion(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := geminiCompletionToChat(reply, "pool", usage); err != ErrThinkingToolHistory {
		t.Fatalf("err = %v, want ErrThinkingToolHistory", err)
	}
}

func TestProxyChatViaGeminiNonStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models/gemini-x:generateContent" || r.Header.Get("x-goog-api-key") == "" {
			t.Errorf("unexpected request %s headers=%v", r.URL.Path, r.Header)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != nil {
			t.Errorf("model leaked into Gemini body: %#v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7}}`)
	}))
	defer up.Close()
	original := map[string]any{"model": "pool", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	gem, err := ChatToGemini(original)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	u, status, err := ProxyChatViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, rec.Body)
	}
	if u["input_tokens"] != 11 || u["output_tokens"] != 7 {
		t.Fatalf("usage = %#v", u)
	}
	if !strings.Contains(rec.Body.String(), `"content":"hello"`) || !strings.Contains(rec.Body.String(), `"model":"pool"`) {
		t.Fatalf("body = %s", rec.Body)
	}
}

func TestProxyChatViaGeminiStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("alt") != "sse" {
			t.Errorf("expected alt=sse, got %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Hel\"}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"lo\"}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\"}]}}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":7}}\n\n")
	}))
	defer up.Close()
	original := map[string]any{"model": "pool", "stream": true, "stream_options": map[string]any{"include_usage": true},
		"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	gem, _ := ChatToGemini(original)
	rec := httptest.NewRecorder()
	u, status, err := ProxyChatViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "data: [DONE]") || !strings.Contains(body, `"content":"Hel"`) || !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("stream body = %s", body)
	}
	if !strings.Contains(body, `"prompt_tokens":11`) || u["output_tokens"] != 7 {
		t.Fatalf("usage missing: %s %#v", body, u)
	}
}

func TestProxyChatViaGeminiStreamToolFinishAcrossChunks(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"lookup\",\"args\":{\"q\":1}}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[]}}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":7}}\n\n")
	}))
	defer up.Close()
	original := map[string]any{"model": "pool", "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"tools":    []any{map[string]any{"type": "function", "function": map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}}}}
	gem, _ := ChatToGemini(original)
	rec := httptest.NewRecorder()
	u, status, err := ProxyChatViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Fatalf("finish_reason must stay tool_calls when the call and finishReason arrive in separate chunks: %s", body)
	}
	if !strings.Contains(body, `"name":"lookup"`) || u["output_tokens"] != 7 {
		t.Fatalf("tool call or usage lost: %s %#v", body, u)
	}
}

func TestProxyChatViaGeminiStreamInterrupted(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}],\"usageMetadata\":{\"promptTokenCount\":11}}\n\n")
	}))
	defer up.Close()
	original := map[string]any{"model": "pool", "stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	gem, _ := ChatToGemini(original)
	rec := httptest.NewRecorder()
	u, _, err := ProxyChatViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err == nil {
		t.Fatal("expected interrupted stream error")
	}
	if strings.Contains(rec.Body.String(), "[DONE]") {
		t.Fatalf("interrupted stream sent terminal: %s", rec.Body)
	}
	if u["input_tokens"] != 11 {
		t.Fatalf("usage before disconnect lost: %#v", u)
	}
	if !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("missing client-visible error: %s", rec.Body)
	}
}

func TestProxyGeminiViaChatNonStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chatcmpl-1","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"Checking","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":1}"}}]}}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`)
	}))
	defer up.Close()
	gemBody := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}}}}
	chat, err := GeminiToChat(gemBody, false)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	u, status, err := ProxyGeminiViaChat(context.Background(), chatManifest(up.URL+"/v1"), "deployment-x", chat, "pool", false, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, rec.Body)
	}
	if u["input_tokens"] != 11 || u["output_tokens"] != 7 {
		t.Fatalf("usage = %#v", u)
	}
	body := rec.Body.String()
	for _, want := range []string{`"finishReason":"STOP"`, `"functionCall"`, `"name":"lookup"`, `"promptTokenCount":11`, `"modelVersion":"pool"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
}

func TestProxyGeminiViaChatStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(s string) { fmt.Fprintf(w, "data: %s\n\n", s) }
		send(`{"choices":[{"index":0,"delta":{"role":"assistant","content":"Checking"}}]}`)
		send(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":""}}]}}]}`)
		send(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":1}"}}]}}]}`)
		send(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		send(`{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7}}`)
		send("[DONE]")
	}))
	defer up.Close()
	gemBody := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}}}}
	chat, _ := GeminiToChat(gemBody, true)
	rec := httptest.NewRecorder()
	u, status, err := ProxyGeminiViaChat(context.Background(), chatManifest(up.URL+"/v1"), "deployment-x", chat, "pool", true, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, rec.Body)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"text":"Checking"`) || !strings.Contains(body, `"functionCall"`) || !strings.Contains(body, `"finishReason":"STOP"`) {
		t.Fatalf("gemini stream = %s", body)
	}
	if !strings.Contains(body, `"promptTokenCount":11`) || u["output_tokens"] != 7 {
		t.Fatalf("usage = %#v body=%s", u, body)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content-type = %q", rec.Header().Get("Content-Type"))
	}
}

func TestProxyGeminiViaChatUnknownUsageStaysUnknown(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"x","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}]}`)
	}))
	defer up.Close()
	chat, _ := GeminiToChat(map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}, false)
	rec := httptest.NewRecorder()
	u, _, err := ProxyGeminiViaChat(context.Background(), chatManifest(up.URL+"/v1"), "d", chat, "pool", false, rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(u) != 0 {
		t.Fatalf("unknown usage became %#v", u)
	}
	if strings.Contains(rec.Body.String(), "usageMetadata") {
		t.Fatalf("fabricated usageMetadata: %s", rec.Body)
	}
}
