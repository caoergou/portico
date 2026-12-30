package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestProjectResponseJSONAndSSEFrames(t *testing.T) {
	t.Parallel()
	const (
		pub = "team/public-alias"
		up  = "vendor-internal-v9"
	)

	jsonCases := []struct {
		proto, raw, metaKey, wantKeep1, wantKeep2 string
	}{
		{"openai-chat", fmt.Sprintf(`{"id":"c1","model":%q,"choices":[{"message":{"role":"assistant","content":"echo %s","tool_calls":[{"id":"t1","type":"function","function":{"name":"f","arguments":"{\"a\":\"%s\"}"}}]}}]}`, up, up, up), "model", "echo " + up, `\"a\":\"` + up + `\"`},
		{"anthropic", fmt.Sprintf(`{"id":"m1","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"keep %s"},{"type":"tool_use","id":"t1","name":"f","input":{"q":%q}}]}`, up, up, up), "model", "keep " + up, `"q":"` + up + `"`},
		{"openai-responses", fmt.Sprintf(`{"id":"r1","status":"completed","model":%q,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"body %s"}]},{"type":"function_call","name":"f","arguments":"{\"k\":\"%s\"}"}]}`, up, up, up), "model", "body " + up, `\"k\":\"` + up + `\"`},
		{"gemini", fmt.Sprintf(`{"candidates":[{"content":{"role":"model","parts":[{"text":"gem %s"},{"functionCall":{"name":"f","args":{"x":%q}}}]}}],"modelVersion":%q}`, up, up, up), "modelVersion", "gem " + up, `"x":"` + up + `"`},
	}
	for _, tc := range jsonCases {
		got := string(ProjectResponseJSON([]byte(tc.raw), tc.proto, pub))
		var doc map[string]any
		if err := json.Unmarshal([]byte(got), &doc); err != nil {
			t.Fatalf("%s invalid json: %v", tc.proto, err)
		}
		if doc[tc.metaKey] != pub {
			t.Fatalf("%s %s = %v, want %q", tc.proto, tc.metaKey, doc[tc.metaKey], pub)
		}
		if !strings.Contains(got, tc.wantKeep1) || !strings.Contains(got, tc.wantKeep2) {
			t.Fatalf("%s mutated content or tool args:\n%s", tc.proto, got)
		}
	}

	// Responses 嵌套响应事件 + Anthropic message_start + 多行 data + null/[DONE] + 非法 JSON 边界。
	for _, ev := range []string{"response.created", "response.in_progress", "response.completed", "response.incomplete", "response.failed", "response.cancelled"} {
		frame := []byte(fmt.Sprintf("event: %s\ndata: {\"type\":%q,\"sequence_number\":1,\"response\":{\"id\":\"r1\",\"status\":\"in_progress\",\"model\":%q,\"metadata\":{\"raw\":%q}}}\n\n", ev, ev, up, up))
		got := string(ProjectSSEFrame(frame, "openai-responses", pub))
		if !strings.Contains(got, "event: "+ev+"\n") || !strings.Contains(got, `"model":"`+pub+`"`) || !strings.Contains(got, `"raw":"`+up+`"`) {
			t.Fatalf("%s bad projection:\n%s", ev, got)
		}
	}
	multi := []byte("id: e1\nevent: message_start\ndata: {\"type\":\"message_start\",\ndata: \"message\":{\"model\":\"" + up + "\"}}\n\n")
	if got := string(ProjectSSEFrame(multi, "anthropic", pub)); !strings.Contains(got, "id: e1\n") || !strings.Contains(got, "event: message_start\n") || !strings.Contains(got, `"model":"`+pub+`"`) || strings.Contains(got, up) {
		t.Fatalf("multiline anthropic frame failed:\n%s", got)
	}
	for _, untouched := range []string{"data: {\"id\":\"1\",\"model\":null}\n\n", "data: [DONE]\n\n", ": keepalive\n\n"} {
		if got := string(ProjectSSEFrame([]byte(untouched), "openai-chat", pub)); got != untouched {
			t.Fatalf("expected untouched frame %q, got %q", untouched, got)
		}
	}
	if bad := ProjectSSEFrame([]byte("data: {\"model\":\""+up+"\"\n\n"), "openai-chat", pub); bad != nil {
		t.Fatalf("malformed SSE JSON must not echo raw metadata: %q", string(bad))
	}
}

type chunkWriter struct {
	hdr     http.Header
	code    int
	writes  []string
	flushes int
}

func (c *chunkWriter) Header() http.Header  { return c.hdr }
func (c *chunkWriter) WriteHeader(code int) { c.code = code }
func (c *chunkWriter) Flush()               { c.flushes++ }
func (c *chunkWriter) Write(p []byte) (int, error) {
	c.writes = append(c.writes, string(p))
	return len(p), nil
}

func TestResponseModelWriterStreamsPerFrameWithoutBuffering(t *testing.T) {
	t.Parallel()
	rec := &chunkWriter{hdr: http.Header{}}
	pw := NewResponseModelWriter(rec, "openai-chat", "public-stream", true)
	pw.Header().Set("Content-Type", "text/event-stream")
	pw.Header().Set("Content-Length", "123")
	pw.WriteHeader(http.StatusOK)
	if rec.Header().Get("Content-Length") != "" {
		t.Fatalf("Content-Length should be cleared")
	}

	f1 := "data: {\"id\":\"1\",\"model\":\"secret-up\",\"choices\":[{\"delta\":{\"content\":\"hi secret-up\"}}]}\n\n"
	if n, err := pw.Write([]byte(f1)); err != nil || n != len(f1) {
		t.Fatalf("write f1: n=%d err=%v", n, err)
	}
	if len(rec.writes) != 1 || rec.flushes < 1 || !strings.Contains(rec.writes[0], `"model":"public-stream"`) || !strings.Contains(rec.writes[0], `"content":"hi secret-up"`) {
		t.Fatalf("expected immediate projected flush: writes=%v flushes=%d", rec.writes, rec.flushes)
	}
	// CRLF 边界跨块拆分时，补齐后应立即投影并刷出。
	if _, err := pw.Write([]byte("data: {\"id\":\"2\",\"model\":\"secret-up\"}\r\n\r")); err != nil {
		t.Fatal(err)
	}
	if len(rec.writes) != 1 {
		t.Fatalf("incomplete CRLF frame should stay buffered: writes=%v", rec.writes)
	}
	if _, err := pw.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	if len(rec.writes) != 2 || !strings.Contains(rec.writes[1], `"model":"public-stream"`) || strings.Contains(rec.writes[1], "secret-up") {
		t.Fatalf("completed CRLF frame should flush projected: writes=%v", rec.writes)
	}
	// 未闭合 SSE 尾帧在 Close 后绝不刷出，且返回 ErrAcceptanceUnknown（P2）。
	if _, err := pw.Write([]byte("data: {\"id\":\"3\",\"model\":\"secret-up\"")); err != nil {
		t.Fatal(err)
	}
	if err := pw.Close(); !errors.Is(err, ErrAcceptanceUnknown) || len(rec.writes) != 2 {
		t.Fatalf("truncated tail must fail closed without flushing: err=%v writes=%v", err, rec.writes)
	}
}

func TestResponseModelWriterRejectsTruncatedAndMalformedPayloads(t *testing.T) {
	t.Parallel()
	// 1. 截断/非法普通 JSON：延迟写状态头，Close 丢弃缓冲并返回 ErrAcceptanceUnknown，绝不透出原始未投影字节。
	rec := &chunkWriter{hdr: http.Header{}}
	pw := NewResponseModelWriter(rec, "openai-chat", "public-alias", false)
	pw.Header().Set("Content-Type", "application/json")
	pw.WriteHeader(http.StatusOK)
	if rec.code != 0 {
		t.Fatalf("non-SSE WriteHeader should be deferred until JSON is valid, got code=%d", rec.code)
	}
	if _, err := pw.Write([]byte(`{"id":"c1","model":"secret-internal","choices":[`)); err != nil {
		t.Fatalf("buffering partial json should not fail immediately: %v", err)
	}
	if err := pw.Close(); !errors.Is(err, ErrAcceptanceUnknown) {
		t.Fatalf("Close on truncated JSON = %v, want ErrAcceptanceUnknown", err)
	}
	if rec.code != 0 || len(rec.writes) != 0 {
		t.Fatalf("truncated JSON must not commit headers or echo raw bytes: code=%d writes=%v", rec.code, rec.writes)
	}

	// 2. 分片合法普通 JSON + 尾部换行：正常投影提交，Close 返回 nil。
	rec2 := &chunkWriter{hdr: http.Header{}}
	pw2 := NewResponseModelWriter(rec2, "openai-chat", "public-alias", false)
	pw2.WriteHeader(http.StatusOK)
	if _, err := pw2.Write([]byte(`{"id":"c2","model":`)); err != nil {
		t.Fatal(err)
	}
	if rec2.code != 0 || len(rec2.writes) != 0 {
		t.Fatalf("partial JSON should not commit yet: code=%d writes=%v", rec2.code, rec2.writes)
	}
	if _, err := pw2.Write([]byte(`"secret-internal"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := pw2.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	if err := pw2.Close(); err != nil {
		t.Fatalf("Close after valid chunked JSON: %v", err)
	}
	if rec2.code != http.StatusOK || len(rec2.writes) != 1 || !strings.Contains(rec2.writes[0], `"model":"public-alias"`) || strings.Contains(rec2.writes[0], "secret-internal") {
		t.Fatalf("chunked JSON bad output: code=%d writes=%v", rec2.code, rec2.writes)
	}

	// 3. 完整 SSE 帧内嵌非法 JSON：Write 返回 ErrAcceptanceUnknown 且不回显原始帧。
	rec3 := &chunkWriter{hdr: http.Header{}}
	pw3 := NewResponseModelWriter(rec3, "openai-chat", "public-alias", true)
	pw3.WriteHeader(http.StatusOK)
	if _, err := pw3.Write([]byte("data: {\"model\":\"secret-internal\"\n\n")); !errors.Is(err, ErrAcceptanceUnknown) {
		t.Fatalf("malformed SSE JSON write = %v, want ErrAcceptanceUnknown", err)
	}
	if len(rec3.writes) != 0 {
		t.Fatalf("malformed SSE frame must not be written: writes=%v", rec3.writes)
	}
}

func TestProxyStreamsWithResponseModelWriterKeepUsageAndTermination(t *testing.T) {
	t.Parallel()
	const (
		pub = "public-alias"
		up  = "internal-model-99"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "up-req-42")
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"content\":\"say %s\"}}]}\n\n", up, up)
			fmt.Fprintf(w, "data: {\"id\":\"c1\",\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n", up)
		case strings.HasSuffix(r.URL.Path, "/v1/messages"):
			fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":%q,\"content\":[],\"usage\":{\"input_tokens\":11}}}\n\n", up)
			fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"text %s\"}}\n\n", up)
			fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":6}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		case strings.HasSuffix(r.URL.Path, "/responses"):
			fmt.Fprintf(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"r1\",\"status\":\"in_progress\",\"model\":%q}}\n\n", up)
			fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"arg %s\"}\n\n", up)
			fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"model\":%q,\"usage\":{\"input_tokens\":13,\"output_tokens\":7}}}\n\n", up)
		case strings.Contains(r.URL.Path, ":streamGenerateContent"):
			fmt.Fprintf(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"gem %s\"}]}}],\"modelVersion\":%q}\n\n", up, up)
			fmt.Fprintf(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\"}]}}],\"usageMetadata\":{\"promptTokenCount\":14,\"candidatesTokenCount\":8},\"modelVersion\":%q}\n\n", up)
		}
	}))
	defer srv.Close()

	run := func(name, proto, wantText, wantTerm string, wantUsage pricing.Usage, fn func(w http.ResponseWriter) (pricing.Usage, int, error)) {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			pw := NewResponseModelWriter(rec, proto, pub, true)
			u, status, err := fn(pw)
			if err != nil || status != 200 || !maps.Equal(u, wantUsage) || rec.Header().Get("X-Request-Id") != "up-req-42" {
				t.Fatalf("status=%d err=%v usage=%v hdr=%v", status, err, u, rec.Header())
			}
			if err := pw.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			body := rec.Body.String()
			wantMeta := `"model":"` + pub + `"`
			if proto == "gemini" {
				wantMeta = `"modelVersion":"` + pub + `"`
			}
			if !strings.Contains(body, wantMeta) || !strings.Contains(body, wantText) || !strings.Contains(body, wantTerm) || strings.Contains(body, `"model":"`+up+`"`) || strings.Contains(body, `"modelVersion":"`+up+`"`) {
				t.Fatalf("unexpected projected stream:\n%s", body)
			}
		})
	}
	m := func(proto string) *manifest.Manifest {
		return &manifest.Manifest{ID: "m-" + proto, Upstream: manifest.Upstream{URL: srv.URL, Protocol: proto}}
	}
	run("chat", "openai-chat", "say "+up, "data: [DONE]", pricing.Usage{"input_tokens": 10, "output_tokens": 4}, func(w http.ResponseWriter) (pricing.Usage, int, error) {
		return Proxy(context.Background(), m("openai-chat"), up, map[string]any{"model": up, "stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, w, true)
	})
	run("anthropic", "anthropic", "text "+up, "event: message_stop", pricing.Usage{"input_tokens": 11, "output_tokens": 6}, func(w http.ResponseWriter) (pricing.Usage, int, error) {
		return ProxyAnthropic(context.Background(), m("anthropic"), up, map[string]any{"model": up, "stream": true, "max_tokens": 16, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, nil, w, true)
	})
	run("responses", "openai-responses", "arg "+up, "event: response.completed", pricing.Usage{"input_tokens": 13, "output_tokens": 7}, func(w http.ResponseWriter) (pricing.Usage, int, error) {
		return ProxyResponses(context.Background(), m("openai-responses"), up, map[string]any{"model": up, "stream": true, "input": "hi"}, nil, w, true)
	})
	run("gemini", "gemini", "gem "+up, `"finishReason":"STOP"`, pricing.Usage{"input_tokens": 14, "output_tokens": 8}, func(w http.ResponseWriter) (pricing.Usage, int, error) {
		return ProxyGemini(context.Background(), m("gemini"), up, true, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), w, true)
	})
}
