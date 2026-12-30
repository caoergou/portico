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

func messagesManifest(baseURL string) *manifest.Manifest {
	return &manifest.Manifest{
		Upstream:   manifest.Upstream{Protocol: "anthropic", URL: baseURL},
		SecretFunc: func(string) string { return "test-key" },
	}
}

func TestMessagesToGeminiRequest(t *testing.T) {
	body := map[string]any{
		"model": "pool", "max_tokens": float64(64), "temperature": 0.5, "system": "be brief",
		"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
		"tools":       []any{map[string]any{"name": "lookup", "input_schema": map[string]any{"type": "object"}}},
		"tool_choice": map[string]any{"type": "tool", "name": "lookup"},
	}
	out, err := MessagesToGemini(body)
	if err != nil {
		t.Fatal(err)
	}
	gen, _ := out["generationConfig"].(map[string]any)
	if gen["maxOutputTokens"] != float64(64) || gen["temperature"] != 0.5 {
		t.Fatalf("generationConfig = %#v", gen)
	}
	sys := geminiSystemOf(t, out)
	if len(sys.Parts) != 1 || sys.Parts[0].Text != "be brief" {
		t.Fatalf("system = %#v", sys)
	}
	fcc := out["toolConfig"].(map[string]any)["functionCallingConfig"].(map[string]any)
	if fcc["mode"] != "ANY" {
		t.Fatalf("toolConfig = %#v", fcc)
	}
}

func TestMessagesGeminiToolRoundTrip(t *testing.T) {
	body := map[string]any{
		"model": "pool", "max_tokens": float64(64),
		"messages": []any{
			map[string]any{"role": "user", "content": "look up x"},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "tu_1", "name": "lookup", "input": map[string]any{"q": 1}}}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": `{"answer":42}`}}},
		},
	}
	gem, err := MessagesToGemini(body)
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
	// And back to Messages.
	back, err := GeminiToMessages(gem, false)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := back["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages = %#v", msgs)
	}
	assistant := msgs[1].(map[string]any)
	blocks, _ := assistant["content"].([]any)
	tu, _ := blocks[0].(map[string]any)
	if tu["type"] != "tool_use" || tu["name"] != "lookup" {
		t.Fatalf("tool_use = %#v", tu)
	}
	result := msgs[2].(map[string]any)
	rb, _ := result["content"].([]any)
	tr, _ := rb[0].(map[string]any)
	if tr["type"] != "tool_result" || tr["tool_use_id"] != tu["id"] || tr["content"] != `{"answer":42}` {
		t.Fatalf("tool_result = %#v", tr)
	}
}

func TestMessagesToGeminiRejectsUnrepresentable(t *testing.T) {
	for _, body := range []map[string]any{
		{"model": "p", "max_tokens": float64(8), "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "thinking": map[string]any{"type": "enabled"}},
		{"model": "p", "max_tokens": float64(8), "messages": []any{map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "thinking", "thinking": "secret"}}}}},
		{"model": "p", "max_tokens": float64(8), "messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": "https://x/y.png"}}}}}},
		{"model": "p", "max_tokens": float64(8), "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "tools": []any{map[string]any{"type": "web_search"}}},
		{"model": "p", "max_tokens": float64(8), "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "metadata": map[string]any{"user_id": "u"}},
	} {
		if _, err := MessagesToGemini(body); err == nil {
			t.Fatalf("accepted %#v", body)
		}
	}
}

func TestGeminiToMessagesRejectsSignedHistory(t *testing.T) {
	body := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi", "thoughtSignature": "sig"}}}}}
	if _, err := GeminiToMessages(body, false); err == nil {
		t.Fatal("accepted signed history")
	}
}

func TestGeminiCompletionToMessages(t *testing.T) {
	raw := []byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"Checking"},{"functionCall":{"name":"lookup","args":{"q":1}}}]}}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7}}`)
	reply, usage, err := parseGeminiCompletion(raw)
	if err != nil {
		t.Fatal(err)
	}
	out, err := geminiCompletionToMessages(reply, "pool", usage)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	s := string(b)
	for _, want := range []string{`"stop_reason":"tool_use"`, `"type":"tool_use"`, `"name":"lookup"`, `"input_tokens":11`, `"output_tokens":7`, `"model":"pool"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
}

func TestProxyMessagesViaGeminiStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("alt") != "sse" {
			t.Errorf("expected alt=sse")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Hel\"}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"lo\"}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\"}]}}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":7}}\n\n")
	}))
	defer up.Close()
	original := map[string]any{"model": "pool", "max_tokens": float64(64), "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	gem, _ := MessagesToGemini(original)
	rec := httptest.NewRecorder()
	u, status, err := ProxyMessagesViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: message_stop") || !strings.Contains(body, `"stop_reason":"end_turn"`) || !strings.Contains(body, `"text":"Hel"`) || !strings.Contains(body, `"text_delta"`) {
		t.Fatalf("messages stream = %s", body)
	}
	if u["output_tokens"] != 7 || !strings.Contains(body, `"output_tokens":7`) {
		t.Fatalf("usage = %#v body=%s", u, body)
	}
}

func TestProxyMessagesViaGeminiStreamToolFinishAcrossChunks(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"lookup\",\"args\":{\"q\":1}}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[]}}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":7}}\n\n")
	}))
	defer up.Close()
	original := map[string]any{"model": "pool", "max_tokens": float64(64), "stream": true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"tools":    []any{map[string]any{"name": "lookup", "input_schema": map[string]any{"type": "object"}}}}
	gem, _ := MessagesToGemini(original)
	rec := httptest.NewRecorder()
	u, status, err := ProxyMessagesViaGemini(context.Background(), geminiManifest(up.URL, "k"), "gemini-x", gem, original, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"stop_reason":"tool_use"`) {
		t.Fatalf("stop_reason must stay tool_use when the call and finishReason arrive in separate chunks: %s", body)
	}
	if !strings.Contains(body, `"type":"tool_use"`) || u["output_tokens"] != 7 {
		t.Fatalf("tool_use block or usage lost: %s %#v", body, u)
	}
}

func TestProxyGeminiViaMessagesNonStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"Checking"},{"type":"tool_use","id":"tu_1","name":"lookup","input":{"q":1}}],"stop_reason":"tool_use","usage":{"input_tokens":11,"output_tokens":7}}`)
	}))
	defer up.Close()
	gemBody := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}}}}
	msg, err := GeminiToMessages(gemBody, false)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	u, status, err := ProxyGeminiViaMessages(context.Background(), messagesManifest(up.URL), "deployment-x", msg, "pool", false, rec)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v body=%s", status, err, rec.Body)
	}
	if u["input_tokens"] != 11 || u["output_tokens"] != 7 {
		t.Fatalf("usage = %#v", u)
	}
	body := rec.Body.String()
	for _, want := range []string{`"finishReason":"STOP"`, `"functionCall"`, `"name":"lookup"`, `"promptTokenCount":11`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
}

func TestProxyGeminiViaMessagesStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(name, fields string) { fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", name, name, fields) }
		send("message_start", `,"message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":11,"output_tokens":0}}`)
		send("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
		send("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"Checking"}`)
		send("content_block_stop", `,"index":0`)
		send("content_block_start", `,"index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"lookup","input":{}}`)
		send("content_block_delta", `,"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":1}"}`)
		send("content_block_stop", `,"index":1`)
		send("message_delta", `,"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}`)
		send("message_stop", "")
	}))
	defer up.Close()
	gemBody := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "look up x"}}}}}
	msg, _ := GeminiToMessages(gemBody, true)
	rec := httptest.NewRecorder()
	u, status, err := ProxyGeminiViaMessages(context.Background(), messagesManifest(up.URL), "deployment-x", msg, "pool", true, rec)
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
}
