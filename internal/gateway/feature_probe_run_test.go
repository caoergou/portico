package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func savedProbeChannel(t *testing.T, g *Gateway, c Channel) Channel {
	t.Helper()
	c.CredentialEnv = ""
	if _, err := g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	for _, row := range g.channels.snapshot() {
		if row.ID == c.ID {
			return row
		}
	}
	t.Fatal("missing test channel")
	return Channel{}
}

func featureProbeContext(t *testing.T, g *Gateway) context.Context {
	t.Helper()
	admin, err := g.Access.PrincipalFor("alice")
	if err != nil {
		t.Fatal(err)
	}
	return context.WithValue(context.Background(), ctxKey{}, admin)
}
func replyProbeChat(w http.ResponseWriter, message map[string]any) {
	message["role"] = "assistant"
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": message}}, "usage": map[string]any{"prompt_tokens": 9, "completion_tokens": 2}})
}

func TestFeatureProbeToolThroughMessagesToChat(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Error(r.URL.Path)
		}
		var body struct {
			Model    string
			Messages []map[string]any
			Tools    []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Model != "deployment-v1" || len(body.Tools) != 1 || body.Tools[0].Function.Name != probeToolName {
			t.Error("incorrect model or tool")
		}
		if calls.Add(1) == 1 {
			replyProbeChat(w, map[string]any{"tool_calls": []any{map[string]any{"id": "probe-call", "type": "function", "function": map[string]any{"name": probeToolName, "arguments": "{}"}}}})
			return
		}
		if len(body.Messages) != 3 {
			t.Error("tool history missing")
			return
		}
		last := body.Messages[2]
		answer, _ := last["content"].(string)
		if last["role"] != "tool" || last["tool_call_id"] != "probe-call" || len(answer) != 16 || strings.Contains(body.Messages[0]["content"].(string), answer) {
			t.Error("incorrect tool result")
		}
		replyProbeChat(w, map[string]any{"content": answer})
	}))
	defer up.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("probe reached another deployment") }))
	defer backup.Close()
	e := setup(t)
	b := testChannel(backup.URL)
	b.ID = "west"
	b.Priority = 100
	savedProbeChannel(t, e.g, b)
	c := testChannel(up.URL)
	c.Enabled = false
	c = savedProbeChannel(t, e.g, c)
	for _, conn := range e.g.listConnections() {
		if conn.ID == c.ConnectionID {
			conn.ProviderID = strPtrOrNil("probe-relay")
			if _, err := e.g.saveConnection(conn, false); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	for _, row := range e.g.channels.snapshot() {
		if row.ID == c.ID {
			c = row
			break
		}
	}
	status, reason, ids := e.g.runFeatureProbe(featureProbeContext(t, e.g), c, string(messagesAPI), "tool_call")
	if status != "passed" || reason != "tool_roundtrip_ok" || len(ids) != 2 || ids[0] == ids[1] || calls.Load() != 2 {
		t.Fatalf("tool probe: %s %s %v", status, reason, ids)
	}
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "", 4)
	if len(rows) != 2 {
		t.Fatal("each outgoing turn must have one ledger row", len(rows))
	}
	for _, row := range rows {
		if row.RequestID != ids[0] && row.RequestID != ids[1] || len(row.Attempts) != 1 {
			t.Fatal("wrong receipt", row)
		}
		a := row.Attempts[0]
		if a.SupplierID != "probe-relay" {
			t.Fatalf("feature probe supplier = %q, want probe-relay", a.SupplierID)
		}
		if a.DeploymentID != c.ID || a.ConnectionID != c.ConnectionID || a.Revision != c.Revision || a.Protocol != c.Protocol || a.Status != "ok" || len(row.Dims) == 0 {
			t.Fatal("wrong attempt attribution", a)
		}
	}
}

func TestFeatureProbePoliciesAndFailedChecks(t *testing.T) {
	var mode atomic.Value
	mode.Store("text")
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.Copy(io.Discard, r.Body)
		switch mode.Load().(string) {
		case "too_large":
			replyProbeChat(w, map[string]any{"content": strings.Repeat("x", maxProbeResultBytes+1)})
		case "limited":
			http.Error(w, "upstream diagnostic must stay private", 429)
		case "wrong_tool":
			replyProbeChat(w, map[string]any{"tool_calls": []any{map[string]any{"id": "a", "type": "function", "function": map[string]any{"name": "other", "arguments": "{}"}}}})
		case "brief":
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		case "terminal_only":
			fmt.Fprint(w, "data: [DONE]\n\n")
		case "stream_ok":
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\r\n\r\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\r\n\r\ndata: [DONE]\r\n\r\n")
		default:
			replyProbeChat(w, map[string]any{"content": "yes"})
		}
	}))
	defer up.Close()
	e := setup(t)
	c := testChannel(up.URL)
	c.InputModalities = []string{"text"}
	c = savedProbeChannel(t, e.g, c)
	ctx := featureProbeContext(t, e.g)
	for _, test := range []struct {
		feature, api, mode, status, reason string
		outgoing                           int32
	}{
		{"vision", string(chatAPI), "text", "unsupported", "input_blocked", 0},
		{"structured_output", string(messagesAPI), "text", "failed", "schema_mismatch", 1},
		{"reasoning", string(chatAPI), "text", "failed", "no_reasoning_evidence", 1},
		{"structured_output", string(chatAPI), "text", "failed", "schema_mismatch", 1},
		{"structured_output", string(chatAPI), "too_large", "failed", "response_too_large", 1},
		{"tool_call", string(chatAPI), "wrong_tool", "failed", "no_tool_call", 1},
		{"tool_call", string(chatAPI), "limited", "failed", "upstream_error", 1},
		{"streaming", string(chatAPI), "brief", "failed", "missing_terminal", 1},
		{"streaming", string(chatAPI), "terminal_only", "failed", "no_text_delta", 1},
		{"streaming", string(chatAPI), "stream_ok", "passed", "stream_completed", 1},
	} {
		mode.Store(test.mode)
		before := hits.Load()
		status, reason, ids := e.g.runFeatureProbe(ctx, c, test.api, test.feature)
		if status != test.status || reason != test.reason || len(ids) != 1 || hits.Load()-before != test.outgoing {
			t.Errorf("%s %s: got %s %s %v, calls %d", test.feature, test.mode, status, reason, ids, hits.Load()-before)
		}
	}
}
func TestFeatureProbeCancelsAfterVisibleText(t *testing.T) {
	stopped := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(3 * time.Second):
			t.Error("provider did not observe cancellation")
		}
	}))
	defer up.Close()
	e := setup(t)
	c := savedProbeChannel(t, e.g, testChannel(up.URL))
	status, reason, ids := e.g.runFeatureProbe(featureProbeContext(t, e.g), c, string(chatAPI), "disconnect")
	if status != "passed" || reason != "client_cancelled" || len(ids) != 1 {
		t.Fatal(status, reason, ids)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("disconnect did not propagate")
	}
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "", 1)
	if len(rows) != 1 || rows[0].Status != "unknown" || len(rows[0].Attempts) != 1 || rows[0].Attempts[0].Status != "unknown" {
		t.Fatal("incomplete supplier outcome", rows)
	}
}

func TestFeatureProbeReadsImageAndSchemaFromResponses(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Error(r.URL.Path)
		}
		var body struct {
			Text struct {
				Format struct {
					Schema struct {
						Properties struct{ Code struct{ Enum []string } }
					}
				}
			}
			Input     []struct{ Content json.RawMessage }
			Reasoning map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		var content string
		var reasoningTokens int
		switch {
		case len(body.Text.Format.Schema.Properties.Code.Enum) == 1:
			b, _ := json.Marshal(map[string]string{"code": body.Text.Format.Schema.Properties.Code.Enum[0]})
			content = string(b)
		case body.Reasoning != nil:
			content = "5"
			reasoningTokens = 4
		default:
			var blocks []struct {
				Type  string
				Image string `json:"image_url"`
			}
			if len(body.Input) != 1 || json.Unmarshal(body.Input[0].Content, &blocks) != nil || len(blocks) != 2 || blocks[1].Type != "input_image" {
				t.Error("no image")
				return
			}
			b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(blocks[1].Image, "data:image/png;base64,"))
			if err != nil {
				t.Error(err)
				return
			}
			img, err := png.Decode(bytes.NewReader(b))
			if err != nil {
				t.Error(err)
				return
			}
			names := map[[3]uint32]string{{255, 0, 0}: "red", {0, 255, 0}: "green", {0, 0, 255}: "blue", {255, 255, 0}: "yellow", {255, 0, 255}: "magenta", {0, 255, 255}: "cyan"}
			var got []string
			for _, x := range []int{24, 72, 120} {
				r, g, b, _ := img.At(x, 24).RGBA()
				got = append(got, names[[3]uint32{r >> 8, g >> 8, b >> 8}])
			}
			content = strings.Join(got, " ")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "response-check", "status": "completed", "output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": content}}}}, "usage": map[string]any{"output_tokens_details": map[string]any{"reasoning_tokens": reasoningTokens}}})
	}))
	defer up.Close()
	e := setup(t)
	c := testChannel(up.URL)
	c.Protocol = string(responsesAPI)
	c.InputModalities = []string{"text", "image"}
	c = savedProbeChannel(t, e.g, c)
	for _, feat := range []string{"vision", "structured_output", "reasoning"} {
		status, reason, ids := e.g.runFeatureProbe(featureProbeContext(t, e.g), c, string(responsesAPI), feat)
		if status != "passed" || len(ids) != 1 {
			t.Error(feat, status, reason, ids)
		}
	}
}

func TestFeatureProbeNativeToolHistory(t *testing.T) {
	for _, test := range []struct {
		api   modelAPI
		first string
	}{
		{messagesAPI, `{"type":"message","role":"assistant","content":[{"type":"tool_use","id":"local123","name":"tollarch_probe_value","input":{}}]}`},
		{responsesAPI, `{"id":"r1","status":"completed","output":[{"type":"function_call","call_id":"local123","name":"tollarch_probe_value","arguments":"{}"}]}`},
	} {
		t.Run(string(test.api), func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if calls.Add(1) == 1 {
					fmt.Fprint(w, test.first)
					return
				}
				var request struct {
					Messages []struct{ Content json.RawMessage }
					Input    []struct {
						Type   string
						CallID string `json:"call_id"`
						Output string
					}
					ToolChoice any `json:"tool_choice"`
				}
				if err := json.Unmarshal(body, &request); err != nil || request.ToolChoice != nil {
					t.Error("invalid follow-up request", err)
					return
				}
				id, answer := "", ""
				switch test.api {
				case messagesAPI:
					var blocks []struct {
						Type, Content string
						ToolUseID     string `json:"tool_use_id"`
					}
					if len(request.Messages) != 3 || json.Unmarshal(request.Messages[2].Content, &blocks) != nil || len(blocks) != 1 || blocks[0].Type != "tool_result" {
						t.Error("wrong Messages continuation")
						return
					}
					id, answer = blocks[0].ToolUseID, blocks[0].Content
					fmt.Fprintf(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":%q}]}`, answer)
				case responsesAPI:
					if len(request.Input) != 3 || request.Input[2].Type != "function_call_output" {
						t.Error("wrong Responses continuation")
						return
					}
					id, answer = request.Input[2].CallID, request.Input[2].Output
					fmt.Fprintf(w, `{"id":"r2","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, answer)
				}
				if id != "local123" || len(answer) != 16 {
					t.Error("invalid result pairing")
				}
			}))
			defer up.Close()
			e := setup(t)
			c := testChannel(up.URL)
			c.Protocol = string(test.api)
			if test.api == messagesAPI {
				c.BaseURL = up.URL
			}
			c = savedProbeChannel(t, e.g, c)
			status, reason, ids := e.g.runFeatureProbe(featureProbeContext(t, e.g), c, c.Protocol, "tool_call")
			if status != "passed" || reason != "tool_roundtrip_ok" || len(ids) != 2 || calls.Load() != 2 {
				t.Fatal(status, reason, ids)
			}
		})
	}
}

func TestFeatureProbeRequiresOrderedStreamEvidence(t *testing.T) {
	msgFrames := []string{
		`{"type":"message_start","message":{"type":"message","role":"assistant","id":"m"}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
		`{"type":"message_stop"}`,
	}
	const item = `{"id":"m","role":"assistant","type":"message","status":"completed","content":[{"type":"output_text","text":"hi"}]}`
	respFrames := []string{
		`{"type":"response.created","response":{"id":"r","status":"in_progress"}}`,
		`{"type":"response.output_item.added","output_index":0,"item":{"id":"m","type":"message","role":"assistant","status":"in_progress"}}`,
		`{"type":"response.content_part.added","item_id":"m","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}`,
		`{"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"hi"}`,
		`{"type":"response.output_text.done","item_id":"m","output_index":0,"content_index":0,"text":"hi"}`,
		`{"type":"response.content_part.done","item_id":"m","output_index":0,"content_index":0,"part":{"type":"output_text","text":"hi"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
		`{"type":"response.completed","response":{"id":"r","status":"completed","output":[` + item + `]}}`,
	}
	chatFrames := []string{`{"choices":[{"delta":{"content":"hi"}}]}`, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, "[DONE]"}
	for _, test := range []struct {
		name   string
		api    modelAPI
		frames []string
		want   bool
	}{
		{"messages", messagesAPI, msgFrames, true}, {"isolated delta and terminal", messagesAPI, []string{msgFrames[2], msgFrames[5]}, false},
		{"wrong block", messagesAPI, []string{msgFrames[0], msgFrames[1], strings.Replace(msgFrames[2], `"index":0`, `"index":1`, 1)}, false},
		{"chat", chatAPI, chatFrames, true}, {"chat no finish", chatAPI, []string{chatFrames[0], chatFrames[2]}, false},
		{"chat truncation", chatAPI, []string{chatFrames[0], strings.Replace(chatFrames[1], `"stop"`, `"length"`, 1), chatFrames[2]}, false},
		{"responses", responsesAPI, respFrames, true}, {"orphan Responses delta", responsesAPI, []string{respFrames[3], respFrames[7]}, false},
		{"wrong response item", responsesAPI, append(append([]string{}, respFrames[:3]...), strings.Replace(respFrames[3], `"item_id":"m"`, `"item_id":"x"`, 1)), false},
		{"mismatched terminal response", responsesAPI, append(append([]string{}, respFrames[:7]...), strings.Replace(respFrames[7], `"id":"r"`, `"id":"x"`, 1)), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				for _, frame := range test.frames {
					fmt.Fprintf(w, "data: %s\r\n\r\n", frame)
				}
			}))
			defer up.Close()
			e := setup(t)
			c := testChannel(up.URL)
			c.Protocol = string(test.api)
			if test.api == messagesAPI {
				c.BaseURL = up.URL
			}
			c = savedProbeChannel(t, e.g, c)
			status, reason, _ := e.g.runFeatureProbe(featureProbeContext(t, e.g), c, c.Protocol, "streaming")
			if (status == "passed") != test.want {
				t.Fatal(status, reason)
			}
		})
	}
}

// A terminal already received by the adapter cannot prove that the upstream HTTP
// exchange was still in progress when the simulated consumer disconnected.
func TestFeatureProbeAlreadyBufferedTerminalIsUnconfirmed(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	e := setup(t)
	c := savedProbeChannel(t, e.g, testChannel(up.URL))
	status, reason, ids := e.g.runFeatureProbe(featureProbeContext(t, e.g), c, c.Protocol, "disconnect")
	if status != "failed" || reason != "cancel_unconfirmed" || len(ids) != 1 {
		t.Fatal(status, reason, ids)
	}
}

// A model that thinks first can use the whole limit before it finishes. That is
// not a broken stream, and the limit must leave room for the thinking.
func TestFeatureProbeReportsTruncatedStreams(t *testing.T) {
	const needed = 600 // output tokens the fake model spends before it is done
	frames := func(events ...string) string { return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n" }
	item := func(status string) string {
		return `{"id":"m1","type":"message","role":"assistant","status":"` + status + `","content":[{"type":"output_text","text":"Monday"}]}`
	}
	for _, tc := range []struct {
		api       modelAPI
		limit     string
		full, cut string
	}{
		{chatAPI, "max_completion_tokens",
			frames(`{"choices":[{"delta":{"content":"Monday"}}]}`, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, `[DONE]`),
			frames(`{"choices":[{"delta":{"content":"Monday"}}]}`, `{"choices":[{"delta":{},"finish_reason":"length"}]}`, `[DONE]`)},
		{messagesAPI, "max_tokens",
			frames(`{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant"}}`, `{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Monday"}}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`),
			frames(`{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant"}}`, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"We"}}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`, `{"type":"message_stop"}`)},
		{responsesAPI, "max_output_tokens",
			frames(`{"type":"response.created","response":{"id":"r1","status":"in_progress"}}`, `{"type":"response.output_item.added","output_index":0,"item":{"id":"m1","type":"message","role":"assistant"}}`, `{"type":"response.content_part.added","item_id":"m1","output_index":0,"content_index":0,"part":{"type":"output_text"}}`, `{"type":"response.output_text.delta","item_id":"m1","output_index":0,"content_index":0,"delta":"Monday"}`, `{"type":"response.output_text.done","item_id":"m1","output_index":0,"content_index":0,"text":"Monday"}`, `{"type":"response.content_part.done","item_id":"m1","output_index":0,"content_index":0,"part":{"type":"output_text","text":"Monday"}}`, `{"type":"response.output_item.done","output_index":0,"item":`+item("completed")+`}`, `{"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+item("completed")+`]}}`),
			frames(`{"type":"response.created","response":{"id":"r1","status":"in_progress"}}`, `{"type":"response.output_item.added","output_index":0,"item":{"id":"m1","type":"message","role":"assistant"}}`, `{"type":"response.output_item.done","output_index":0,"item":`+item("incomplete")+`}`, `{"type":"response.incomplete","response":{"id":"r1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[`+item("incomplete")+`]}}`)},
	} {
		for _, alwaysCut := range []bool{false, true} {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				limit, _ := body[tc.limit].(float64)
				w.Header().Set("Content-Type", "text/event-stream")
				if alwaysCut || limit < needed {
					fmt.Fprint(w, tc.cut)
					return
				}
				fmt.Fprint(w, tc.full)
			}))
			e := setup(t)
			c := testChannel(up.URL)
			c.Protocol = string(tc.api)
			if tc.api == messagesAPI {
				c.BaseURL = up.URL
			}
			c = savedProbeChannel(t, e.g, c)
			status, reason, _ := e.g.runFeatureProbe(featureProbeContext(t, e.g), c, string(tc.api), "streaming")
			up.Close()
			want := "passed stream_completed"
			if alwaysCut {
				want = "failed output_truncated"
			}
			if got := status + " " + reason; got != want {
				t.Errorf("%s alwaysCut=%v: got %s, want %s", tc.api, alwaysCut, got, want)
			}
		}
	}
}
