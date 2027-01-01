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
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

// The two servers exercise both HTTP hops. Each scripted provider speaks only
// its own protocol, checks the selected deployment, and supplies the usage.
func TestManagedProtocolMatrix(t *testing.T) {
	t.Parallel()
	for _, upstream := range []string{"openai-chat", "anthropic"} {
		for _, client := range []string{"openai-chat", "anthropic"} {
			t.Run(client+"_via_"+upstream, func(t *testing.T) {
				t.Parallel()
				e := setup(t)
				code, created, _ := e.do("POST", "/portal/api/keys", "kb", map[string]string{"name": "protocol-matrix"})
				key, ok := created["key"].(string)
				if code != http.StatusCreated || !ok || key == "" {
					t.Fatalf("member key creation returned %d", code)
				}
				for _, mode := range []string{"completion", "without_usage", "stream", "stream_without_usage", "stream_cached", "interrupted", "interrupted_early"} {
					t.Run(mode, func(t *testing.T) {
						interrupted := strings.HasPrefix(mode, "interrupted")
						stream := strings.HasPrefix(mode, "stream") || interrupted
						missing := strings.Contains(mode, "without_usage")
						observed := make(chan string, 1)
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							var body struct {
								Model  string
								Stream bool
								Tools  []json.RawMessage
							}
							if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
								t.Error(err)
								return
							}
							observed <- body.Model
							if r.Method != "POST" || r.URL.Path != protocolPath(upstream) || body.Stream != stream || len(body.Tools) != 1 {
								t.Errorf("unexpected upstream request %s %s stream=%t tools=%d", r.Method, r.URL.Path, body.Stream, len(body.Tools))
								return
							}
							var tool struct {
								Name        string
								Function    struct{ Name string }
								InputSchema json.RawMessage `json:"input_schema"`
							}
							if err := json.Unmarshal(body.Tools[0], &tool); err != nil {
								t.Error(err)
								return
							}
							if upstream == "anthropic" && (tool.Name != "lookup" || tool.InputSchema == nil || r.Header.Get("anthropic-version") == "") || upstream == "openai-chat" && tool.Function.Name != "lookup" {
								t.Errorf("tool in wrong protocol: %s", body.Tools[0])
								return
							}
							writeProtocolReply(w, upstream, mode)
						}))
						defer server.Close()
						name := strings.ReplaceAll(mode, "_", "-")
						c := Channel{ID: name, Name: name, Protocol: upstream, BaseURL: server.URL, PublicModel: "public-" + name, UpstreamModel: "deployment-" + name, Enabled: true}
						if upstream == "openai-chat" {
							c.BaseURL += "/v1"
						}
						if status, _, raw := e.do("POST", "/admin/api/channels", "ka", c); status != 201 {
							t.Fatalf("create channel: %d %s", status, raw)
						}
						requestID, raw := protocolRequest(t, e, client, c.PublicModel, key, stream)
						select {
						case model := <-observed:
							if model != c.UpstreamModel {
								t.Errorf("upstream received model %q, want %q", model, c.UpstreamModel)
							}
						default:
							t.Fatal("upstream was not called")
						}
						validateProtocolResponse(t, client, mode, raw)
						row := waitForAuditRow(t, e, requestID)
						wantStatus := "ok"
						if interrupted {
							wantStatus = "error"
						}
						if row.RequestID != requestID || row.Plugin != "channel-"+c.ID || row.User != "bob" || row.RequestedModel != c.PublicModel || row.UpstreamModel != c.UpstreamModel || row.Status != wantStatus {
							t.Fatalf("wrong audit record: %+v", row)
						}
						want := map[string]float64{"input_tokens": 11, "output_tokens": 7}
						if mode == "stream_cached" {
							want = map[string]float64{"input_tokens": 1, "output_tokens": 14, "cache_read_tokens": 39}
						} else if missing {
							clear(want)
						} else if mode == "interrupted_early" {
							delete(want, "output_tokens")
							if upstream == "openai-chat" {
								delete(want, "input_tokens")
							}
						}
						quantities := map[string]float64{}
						for _, d := range row.Dims {
							quantities[d.Dim] = d.Quantity
						}
						if !maps.Equal(quantities, want) {
							t.Fatalf("recorded usage %v, want %v", quantities, want)
						}
						t.Logf("request_id=%s channel=%s requested_model=%s upstream_model=%s status=%s usage=%v", requestID, row.Plugin, row.RequestedModel, row.UpstreamModel, row.Status, row.Dims)
					})
				}
			})
		}
	}
}

// The client can read the terminal event before the metering hook appends.
func waitForAuditRow(t *testing.T, e *env, id string) meter.Row {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		req := httptest.NewRequest("GET", "/admin/api/audit?request_id="+id, nil)
		req.Header.Set("Authorization", "Bearer ka")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		var result struct {
			Matched int
			Rows    []meter.Row
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Matched > 1 {
			t.Fatalf("audit for %s: %d %s", id, w.Code, w.Body.String())
		}
		if result.Matched == 1 && len(result.Rows) == 1 {
			return result.Rows[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit row did not appear for %s: %s", id, w.Body.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func protocolPath(protocol string) string {
	if protocol == "anthropic" {
		return "/v1/messages"
	}
	return "/v1/chat/completions"
}

func protocolRequest(t *testing.T, e *env, client, model, key string, stream bool) (string, string) {
	t.Helper()
	tool := `{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}`
	extra := ""
	if client == "anthropic" {
		tool = `{"name":"lookup","input_schema":{"type":"object"}}`
	} else if stream {
		extra = `"stream_options":{"include_usage":true},`
	}
	body := fmt.Sprintf(`{%s"model":%q,"max_tokens":64,"tools":[%s],"messages":[{"role":"user","content":"look up x"}],"stream":%t}`, extra, model, tool, stream)
	req, err := http.NewRequest("POST", e.srv.URL+protocolPath(client), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if client == "anthropic" {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(res.Body)
	closeErr := res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	// 等待本次请求的异步事件总线完成，避免流式响应刚读到 EOF 时账本尚未落盘。
	e.g.Bus.Wait()
	id := res.Header.Get("X-Tollarch-Request-Id")
	if id == "" || res.StatusCode != 200 {
		t.Fatalf("missing request ID or HTTP error: %d %s", res.StatusCode, raw)
	}
	ct := "application/json"
	if stream {
		ct = "text/event-stream"
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), ct) {
		t.Errorf("unexpected Content-Type %q", res.Header.Get("Content-Type"))
	}
	return id, string(raw)
}

func writeProtocolReply(w http.ResponseWriter, upstream, mode string) {
	interrupted := strings.HasPrefix(mode, "interrupted")
	stream := strings.HasPrefix(mode, "stream") || interrupted
	missing := strings.Contains(mode, "without_usage")
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		if upstream == "openai-chat" {
			usage := ""
			if !missing {
				usage = `,"usage":{"prompt_tokens":11,"completion_tokens":7}`
			}
			fmt.Fprintf(w, `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"Checking","tool_calls":[{"id":"call-1","type":"function","function":{"name":"lookup","arguments":"{\"q\":1}"}}]}}]%s}`, usage)
		} else {
			usage := ""
			if !missing {
				usage = `,"usage":{"input_tokens":11,"output_tokens":7}`
			}
			fmt.Fprintf(w, `{"id":"msg-1","type":"message","role":"assistant","content":[{"type":"text","text":"Checking"},{"type":"tool_use","id":"call-1","name":"lookup","input":{"q":1}}],"stop_reason":"tool_use"%s}`, usage)
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if upstream == "openai-chat" {
		send := func(data string) { fmt.Fprintf(w, "data: %s\n\n", data) }
		send(`{"choices":[{"index":0,"delta":{"role":"assistant","content":"Checking"}}]}`)
		send(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"lookup","arguments":""}}]}}]}`)
		send(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]}}]}`)
		send(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}`)
		if mode == "interrupted_early" {
			return
		}
		send(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
		if mode == "stream_cached" {
			send(`{"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":14,"prompt_tokens_details":{"cached_tokens":39},"total_tokens":54}}`)
		} else if !missing {
			send(`{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7}}`)
		}
		if !interrupted {
			send("[DONE]")
		}
		return
	}
	send := func(name, fields string) { fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", name, name, fields) }
	start, delta := "", ""
	if !missing {
		start = `,"usage":{"input_tokens":11,"output_tokens":0}`
		delta = `,"usage":{"output_tokens":7}`
	}
	if mode == "stream_cached" {
		start = `,"usage":{"output_tokens":0}`
		delta = `,"usage":{"input_tokens":1,"output_tokens":14,"cache_read_input_tokens":39}`
	}
	if mode == "interrupted_early" {
		start = `,"usage":{"input_tokens":11}`
	}
	send("message_start", `,"message":{"id":"msg-1","type":"message","role":"assistant","content":[]`+start+`}`)
	send("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
	send("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"Checking"}`)
	send("content_block_stop", `,"index":0`)
	send("content_block_start", `,"index":1,"content_block":{"type":"tool_use","id":"call-1","name":"lookup","input":{}}`)
	send("content_block_delta", `,"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":"}`)
	send("content_block_delta", `,"index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}`)
	send("content_block_stop", `,"index":1`)
	if mode == "interrupted_early" {
		return
	}
	send("message_delta", `,"delta":{"stop_reason":"tool_use"}`+delta)
	if !interrupted {
		send("message_stop", "")
	}
}

func validateProtocolResponse(t *testing.T, client, mode, body string) {
	t.Helper()
	terminal, reason := "data: [DONE]", `"finish_reason":"tool_calls"`
	if client == "anthropic" {
		terminal = "event: message_stop"
		reason = `"stop_reason":"tool_use"`
	}
	interrupted := strings.HasPrefix(mode, "interrupted")
	stream := mode != "completion" && mode != "without_usage"
	if stream {
		validateStreamArguments(t, client, body)
		if got := strings.Contains(body, terminal); got == interrupted {
			t.Errorf("unexpected terminal frame presence %t: %s", got, body)
		}
		if interrupted && !strings.Contains(body, `"error"`) {
			t.Errorf("missing client-visible stream error: %s", body)
		}
	}
	for _, field := range []string{"Checking", "call-1", "lookup"} {
		if !strings.Contains(body, field) {
			t.Errorf("missing %s: %s", field, body)
		}
	}
	if !interrupted && !strings.Contains(body, reason) {
		t.Errorf("missing stop reason %s: %s", reason, body)
	}
	if !stream {
		args := `"arguments":"{\"q\":1}"`
		if client == "anthropic" {
			args = `"input":{"q":1}`
		}
		if !json.Valid([]byte(body)) || !strings.Contains(body, args) {
			t.Fatalf("invalid JSON or tool arguments: %s", body)
		}
	}
	if missing := strings.Contains(mode, "without_usage"); missing {
		if strings.Contains(body, `"output_tokens":0`) || strings.Contains(body, `"completion_tokens":0`) {
			t.Errorf("reported unobserved token counts: %s", body)
		}
	} else if !interrupted {
		fields := []string{`"prompt_tokens":11`, `"completion_tokens":7`}
		if client == "anthropic" {
			fields = []string{`"input_tokens":11`, `"output_tokens":7`}
		}
		if mode == "stream_cached" {
			if client == "anthropic" {
				fields = []string{`"input_tokens":1`, `"output_tokens":14`, `"cache_read_input_tokens":39`}
			} else {
				fields = []string{`"prompt_tokens":40`, `"completion_tokens":14`, `"cached_tokens":39`, `"total_tokens":54`}
			}
		}
		for _, field := range fields {
			if !strings.Contains(body, field) {
				t.Errorf("expected client usage %s: %s", field, body)
			}
		}
	}
}

// Decode each SSE payload and reassemble the arguments as an SDK would.
func validateStreamArguments(t *testing.T, client, body string) {
	t.Helper()
	var arguments strings.Builder
	for line := range strings.SplitSeq(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var frame struct {
			Type  string
			Index int
			Delta struct {
				Type        string
				PartialJSON string `json:"partial_json"`
			}
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Index    int
						Function struct{ Arguments string }
					} `json:"tool_calls"`
				}
			}
		}
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			t.Fatalf("invalid %s stream frame: %v", client, err)
		}
		if client == "anthropic" && frame.Delta.Type == "input_json_delta" {
			if frame.Index != 1 {
				t.Fatalf("tool delta for block %d", frame.Index)
			}
			arguments.WriteString(frame.Delta.PartialJSON)
		}
		for _, choice := range frame.Choices {
			for _, call := range choice.Delta.ToolCalls {
				if call.Index != 0 {
					t.Fatalf("tool delta for call %d", call.Index)
				}
				arguments.WriteString(call.Function.Arguments)
			}
		}
	}
	if arguments.String() != `{"q":1}` {
		t.Fatalf("wrong streamed tool arguments: %q", arguments.String())
	}
}
