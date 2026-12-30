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

func responsesManifest(baseURL string) *manifest.Manifest {
	return &manifest.Manifest{
		Upstream:   manifest.Upstream{Protocol: "openai-responses", URL: baseURL},
		SecretFunc: func(string) string { return "test-key" },
	}
}

func TestResponsesToGeminiRequest(t *testing.T) {
	body := map[string]any{
		"model": "pool", "stream": true, "temperature": 0.5, "top_p": 0.9, "max_output_tokens": float64(64),
		"instructions": "be brief",
		"input":        []any{map[string]any{"type": "message", "role": "user", "content": "hi"}},
		"tools": []any{map[string]any{"type": "function", "name": "lookup", "description": "find",
			"parameters": map[string]any{"type": "object"}}},
		"tool_choice": map[string]any{"type": "function", "name": "lookup"},
	}
	out, err := ResponsesToGemini(body)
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

func TestResponsesGeminiToolRoundTrip(t *testing.T) {
	body := map[string]any{
		"model": "pool",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "look up x"},
			map[string]any{"type": "function_call", "call_id": "call_1", "name": "lookup", "arguments": `{"q":1}`},
			map[string]any{"type": "function_call_output", "call_id": "call_1", "output": `{"answer":42}`},
		},
	}
	gem, err := ResponsesToGemini(body)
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
	back, err := GeminiToResponses(gem, false)
	if err != nil {
		t.Fatal(err)
	}
	input, _ := back["input"].([]any)
	if len(input) != 3 {
		t.Fatalf("input = %#v", input)
	}
	fc, _ := input[1].(map[string]any)
	out, _ := input[2].(map[string]any)
	if fc["type"] != "function_call" || fc["name"] != "lookup" {
		t.Fatalf("function_call = %#v", fc)
	}
	if out["type"] != "function_call_output" || out["call_id"] != fc["call_id"] || out["output"] != `{"answer":42}` {
		t.Fatalf("function_call_output = %#v", out)
	}
	body["input"].([]any)[2] = map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "plain"}
	gem, err = ResponsesToGemini(body)
	if err != nil {
		t.Fatal(err)
	}
	resp = geminiContentsOf(t, gem)[2].Parts[0].FunctionResponse
	if string(resp.Response) != `{"result":"plain"}` {
		t.Fatalf("wrapped response = %s", resp.Response)
	}
}

func TestResponsesToGeminiRejectsUnrepresentable(t *testing.T) {
	for _, body := range []map[string]any{
		{"model": "p", "input": "hi", "reasoning": map[string]any{"effort": "low"}},
		{"model": "p", "input": "hi", "previous_response_id": "resp_1"},
		{"model": "p", "input": "hi", "store": true},
		{"model": "p", "input": "hi", "parallel_tool_calls": false},
		{"model": "p", "input": "hi", "text": map[string]any{"format": map[string]any{"type": "json_schema"}}},
		{"model": "p", "input": "hi", "tools": []any{map[string]any{"type": "web_search"}}},
		{"model": "p", "input": "hi", "metadata": map[string]any{"user_id": "u"}},
		{"model": "p", "input": []any{map[string]any{"type": "message", "role": "user",
			"content": []any{map[string]any{"type": "input_image", "image_url": "https://x/y.png"}}}}},
	} {
		if _, err := ResponsesToGemini(body); err == nil {
			t.Fatalf("accepted %#v", body)
		}
	}
}

func TestGeminiToResponsesRequest(t *testing.T) {
	body := map[string]any{
		"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "be brief"}}},
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}},
			map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "lookup", "args": map[string]any{"q": 1}}}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "lookup", "response": map[string]any{"answer": 42}}}}},
		},
		"generationConfig": map[string]any{"temperature": 0.5, "maxOutputTokens": float64(64)},
		"tools":            []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}}}},
		"toolConfig":       map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY", "allowedFunctionNames": []any{"lookup"}}},
	}
	out, err := GeminiToResponses(body, true)
	if err != nil {
		t.Fatal(err)
	}
	if out["stream"] != true || out["store"] != false || out["max_output_tokens"] != float64(64) || out["temperature"] != 0.5 {
		t.Fatalf("options = %#v", out)
	}
	if out["instructions"] != "be brief" {
		t.Fatalf("instructions = %#v", out["instructions"])
	}
	input, _ := out["input"].([]any)
	if len(input) != 3 {
		t.Fatalf("input = %#v", input)
	}
	fc, _ := input[1].(map[string]any)
	toolOut, _ := input[2].(map[string]any)
	if fc["type"] != "function_call" || fc["name"] != "lookup" {
		t.Fatalf("function_call = %#v", fc)
	}
	if toolOut["type"] != "function_call_output" || toolOut["call_id"] != fc["call_id"] || toolOut["output"] != `{"answer":42}` {
		t.Fatalf("function_call_output = %#v", toolOut)
	}
	choice, _ := out["tool_choice"].(map[string]any)
	if choice["type"] != "function" || choice["name"] != "lookup" {
		t.Fatalf("tool_choice = %#v", out["tool_choice"])
	}
}

func TestGeminiToResponsesRejectsUnrepresentable(t *testing.T) {
	for _, body := range []map[string]any{
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi", "thoughtSignature": "sig"}}}}},
		{"contents": []any{map[string]any{"role": "model", "parts": []any{map[string]any{"text": "thinking", "thought": true}}}}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"fileData": map[string]any{"fileUri": "gs://x"}}}}}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "safetySettings": []any{}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "labels": map[string]any{"a": "b"}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "generationConfig": map[string]any{"thinkingConfig": map[string]any{"thinkingBudget": 100}}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "generationConfig": map[string]any{"responseMimeType": "application/json"}},
		{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, "generationConfig": map[string]any{"candidateCount": float64(2)}},
	} {
		if _, err := GeminiToResponses(body, false); err == nil {
			t.Fatalf("accepted %#v", body)
		}
	}
}

func TestGeminiCompletionToResponsesUsageAndTools(t *testing.T) {
	raw := []byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"Checking"},{"functionCall":{"name":"lookup","args":{"q":1}}}]}}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":20,"candidatesTokenCount":30,"thoughtsTokenCount":10}}`)
	reply, usage, err := parseGeminiCompletion(raw)
	if err != nil {
		t.Fatal(err)
	}
	var thoughts *float64
	if reply.UsageMetadata != nil {
		thoughts = reply.UsageMetadata.ThoughtsTokenCount
	}
	out, err := geminiCompletionToResponses(reply, "pool", usage, thoughts)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	s := string(b)
	for _, want := range []string{`"type":"function_call"`, `"name":"lookup"`, `"status":"completed"`,
		`"input_tokens":100`, `"output_tokens":40`, `"reasoning_tokens":10`, `"cached_tokens":20`, `"model":"pool"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
}

func TestGeminiCompletionToResponsesReasoning(t *testing.T) {
	raw := []byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"thinking","thought":true},{"text":"answer"}]}}]}`)
	reply, usage, err := parseGeminiCompletion(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := geminiCompletionToResponses(reply, "pool", usage, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	s := string(b)
	for _, want := range []string{`"type":"reasoning"`, `"text":"thinking"`, `"type":"message"`, `"text":"answer"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
}

func TestGeminiCompletionToResponsesSignedToolHistoryRefused(t *testing.T) {
	raw := []byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{}},"thoughtSignature":"sig"}]}}]}`)
	reply, usage, err := parseGeminiCompletion(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := geminiCompletionToResponses(reply, "pool", usage, nil); err != ErrThinkingToolHistory {
		t.Fatalf("err = %v, want ErrThinkingToolHistory", err)
	}
}

func TestProxyResponsesViaGeminiNonStream(t *testing.T) {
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
	original := map[string]any{"model": "pool", "input": "hi"}
	gem, err := ResponsesToGemini(original)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	u, status, err := ProxyResponsesViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, rec.Body)
	}
	if u["input_tokens"] != 11 || u["output_tokens"] != 7 {
		t.Fatalf("usage = %#v", u)
	}
	body := rec.Body.String()
	for _, want := range []string{`"text":"hello"`, `"model":"pool"`, `"status":"completed"`, `"input_tokens":11`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
}

func TestProxyResponsesViaGeminiStream(t *testing.T) {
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
	original := map[string]any{"model": "pool", "stream": true, "input": "hi"}
	gem, _ := ResponsesToGemini(original)
	rec := httptest.NewRecorder()
	u, status, err := ProxyResponsesViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, rec.Body)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: response.completed") || !strings.Contains(body, `"delta":"Hel"`) || !strings.Contains(body, `"text":"Hello"`) {
		t.Fatalf("responses stream = %s", body)
	}
	if !strings.Contains(body, `"input_tokens":11`) || u["output_tokens"] != 7 {
		t.Fatalf("usage = %#v body=%s", u, body)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content-type = %q", rec.Header().Get("Content-Type"))
	}
	if strings.Index(body, "response.created") > strings.Index(body, `"delta":"Hel"`) {
		t.Fatalf("response.created must precede deltas: %s", body)
	}
}

func TestProxyResponsesViaGeminiStreamInterrupted(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}],\"usageMetadata\":{\"promptTokenCount\":11}}\n\n")
	}))
	defer up.Close()
	original := map[string]any{"model": "pool", "stream": true, "input": "hi"}
	gem, _ := ResponsesToGemini(original)
	rec := httptest.NewRecorder()
	u, _, err := ProxyResponsesViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err == nil {
		t.Fatal("expected interrupted stream error")
	}
	body := rec.Body.String()
	if strings.Contains(body, "response.completed") {
		t.Fatalf("interrupted stream sent terminal: %s", body)
	}
	if !strings.Contains(body, "response.failed") || !strings.Contains(body, `"delta":"partial"`) {
		t.Fatalf("missing failure frame or partial output: %s", body)
	}
	if u["input_tokens"] != 11 {
		t.Fatalf("usage before disconnect lost: %#v", u)
	}
}

func TestProxyGeminiViaResponsesNonStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"resp_1","object":"response","status":"completed","model":"deployment-x","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking"}]},{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":1}"}],"usage":{"input_tokens":11,"output_tokens":7}}`)
	}))
	defer up.Close()
	gemBody := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}}}}
	resp, err := GeminiToResponses(gemBody, false)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	u, status, err := ProxyGeminiViaResponses(context.Background(), responsesManifest(up.URL), "deployment-x", resp, "pool", false, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, rec.Body)
	}
	if u["input_tokens"] != 11 || u["output_tokens"] != 7 {
		t.Fatalf("usage = %#v", u)
	}
	body := rec.Body.String()
	for _, want := range []string{`"finishReason":"STOP"`, `"functionCall"`, `"name":"lookup"`, `"text":"Checking"`, `"promptTokenCount":11`, `"modelVersion":"pool"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
}

func TestProxyGeminiViaResponsesStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(name, fields string) { fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", name, name, fields) }
		send("response.output_text.delta", `,"delta":"Checking"`)
		send("response.output_item.added", `,"item":{"type":"function_call","id":"fc_0","call_id":"call_1","name":"lookup"}`)
		send("response.function_call_arguments.delta", `,"item_id":"fc_0","delta":"{\"q\":1}"`)
		send("response.completed", `,"response":{"id":"resp_1","status":"completed","usage":{"input_tokens":11,"output_tokens":7}}`)
	}))
	defer up.Close()
	gemBody := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}}}}
	resp, _ := GeminiToResponses(gemBody, true)
	rec := httptest.NewRecorder()
	u, status, err := ProxyGeminiViaResponses(context.Background(), responsesManifest(up.URL), "deployment-x", resp, "pool", true, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, rec.Body)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"text":"Checking"`) || !strings.Contains(body, `"functionCall"`) || !strings.Contains(body, `"finishReason":"STOP"`) {
		t.Fatalf("gemini stream = %s", body)
	}
	if u["output_tokens"] != 7 || !strings.Contains(body, `"promptTokenCount":11`) {
		t.Fatalf("usage = %#v body=%s", u, body)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content-type = %q", rec.Header().Get("Content-Type"))
	}
}

func TestProxyGeminiViaResponsesUnknownUsageStaysUnknown(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}]}`)
	}))
	defer up.Close()
	resp, _ := GeminiToResponses(map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}, false)
	rec := httptest.NewRecorder()
	u, _, err := ProxyGeminiViaResponses(context.Background(), responsesManifest(up.URL), "d", resp, "pool", false, rec)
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
