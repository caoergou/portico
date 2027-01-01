package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestResponsesMessagesDispatchCapabilityUnified(t *testing.T) {
	t.Parallel()
	q := &modelRequest{api: responsesAPI}
	if !clientTranslates(responsesAPI, string(messagesAPI)) {
		t.Fatal("clientTranslates(responsesAPI, messagesAPI) = false, want true")
	}
	if !q.translates(messagesAPI) {
		t.Fatal("modelRequest{api: responsesAPI}.translates(messagesAPI) = false, want true")
	}
}

func TestResponsesMessagesDispatchNonStreaming(t *testing.T) {
	t.Parallel()

	t.Run("explicit_max_output_tokens_and_cached_usage", func(t *testing.T) {
		t.Parallel()
		e := setup(t)

		var gotPath, gotVersion string
		var gotReq map[string]any
		_, hits := addPoolDeployment(t, e, "claude-primary", messagesAPI, 10, func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotVersion = r.Header.Get("anthropic-version")
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read upstream body: %v", err)
				return
			}
			if err := json.Unmarshal(raw, &gotReq); err != nil {
				t.Errorf("unmarshal upstream body: %v", err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{
				"id": "msg_nonstream_1",
				"type": "message",
				"role": "assistant",
				"model": "claude-sonnet-4-5",
				"content": [{"type": "text", "text": "Hello from Claude"}],
				"stop_reason": "end_turn",
				"usage": {
					"input_tokens": 120,
					"cache_creation_input_tokens": 30,
					"cache_read_input_tokens": 80,
					"output_tokens": 45
				}
			}`)
		})

		reqBody := `{
			"model": "pool",
			"instructions": "Be concise.",
			"input": "Say hello",
			"max_output_tokens": 512,
			"store": false
		}`
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(reqBody))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		if hits.Load() != 1 {
			t.Fatalf("upstream hits=%d, want 1", hits.Load())
		}
		if gotPath != "/v1/messages" {
			t.Fatalf("upstream path=%q, want /v1/messages", gotPath)
		}
		if gotVersion == "" {
			t.Fatal("missing anthropic-version header on upstream request")
		}
		if gotReq["max_tokens"] != float64(512) {
			t.Fatalf("upstream max_tokens=%v, want 512", gotReq["max_tokens"])
		}
		sysBlocks, _ := gotReq["system"].([]any)
		if len(sysBlocks) != 1 {
			t.Fatalf("expected 1 system block, got %v", gotReq["system"])
		}
		if cc, _ := sysBlocks[0].(map[string]any)["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
			t.Fatalf("expected ephemeral cache_control on system block, got %v", sysBlocks[0])
		}

		var resp struct {
			ID     string `json:"id"`
			Object string `json:"object"`
			Status string `json:"status"`
			Model  string `json:"model"`
			Output []struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
			Usage struct {
				InputTokens        float64 `json:"input_tokens"`
				OutputTokens       float64 `json:"output_tokens"`
				TotalTokens        float64 `json:"total_tokens"`
				InputTokensDetails struct {
					CachedTokens float64 `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode Responses JSON: %v body=%s", err, w.Body.String())
		}
		if resp.Object != "response" || resp.Status != "completed" || resp.Model != "pool" {
			t.Fatalf("unexpected Responses envelope: %+v", resp)
		}
		if len(resp.Output) != 1 || len(resp.Output[0].Content) != 1 || resp.Output[0].Content[0].Text != "Hello from Claude" {
			t.Fatalf("unexpected Responses output: %+v", resp.Output)
		}
		if resp.Usage.InputTokens != 230 || resp.Usage.InputTokensDetails.CachedTokens != 80 || resp.Usage.OutputTokens != 45 || resp.Usage.TotalTokens != 275 {
			t.Fatalf("unexpected Responses usage: %+v", resp.Usage)
		}

		reqID := w.Header().Get("X-Tollarch-Request-Id")
		row := waitForAuditRow(t, e, reqID)
		if row.Status != "ok" || row.RequestedModel != "pool" || len(row.Attempts) != 1 {
			t.Fatalf("unexpected ledger row: %+v", row)
		}
		quantities := map[string]float64{}
		for _, d := range row.Dims {
			quantities[d.Dim] = d.Quantity
		}
		// Each count keeps its own dimension: cache writes have their own price.
		wantDims := map[string]float64{
			"input_tokens":       120,
			"cache_write_tokens": 30,
			"cache_read_tokens":  80,
			"output_tokens":      45,
		}
		if !maps.Equal(quantities, wantDims) {
			t.Fatalf("ledger dims=%v, want %v", quantities, wantDims)
		}
	})

	t.Run("catalog_max_output_fallback_when_omitted", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		e.g.Catalog = catalog.New()
		e.g.Catalog.SetModels("anthropic", catalog.Model{
			ID:        "pool-claude-fallback",
			MaxOutput: 8192,
		})

		var gotMaxTokens float64
		_, hits := addPoolDeployment(t, e, "claude-fallback", messagesAPI, 10, func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode upstream: %v", err)
				return
			}
			gotMaxTokens, _ = body["max_tokens"].(float64)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"msg_fb","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2}}`)
		})
		// Update the deployment's upstream model to the cataloged model ID.
		conns := e.g.listConnections()
		for _, conn := range conns {
			if len(conn.Deployments) > 0 && conn.Deployments[0].ID == "claude-fallback" {
				conn.Deployments[0].UpstreamModel = "pool-claude-fallback"
				if _, err := e.g.saveConnection(conn, false); err != nil {
					t.Fatal(err)
				}
			}
		}

		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"pool","input":"hi","store":false}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()

		if w.Code != http.StatusOK || hits.Load() != 1 || gotMaxTokens != 8192 {
			t.Fatalf("status=%d hits=%d gotMaxTokens=%v body=%s", w.Code, hits.Load(), gotMaxTokens, w.Body.String())
		}
	})
}

// Codex sends no output limit, and a Messages route needs one. The gateway sends
// the longest answer it knows for the route, and a spending limit holds as much.
func TestConvertedRequestHoldsTheOutputItIsSentWith(t *testing.T) {
	const price = 1_000_000 // one micro-dollar per token
	for _, tc := range []struct {
		name     string
		models   map[string]catalog.Model // by provider
		upstream string
		base     string
		listed   map[string]listedModel
		body     string
		chat     bool
		want     float64
	}{
		{name: "the catalog of the account's provider", upstream: "claude-x", want: 8192,
			models: map[string]catalog.Model{"acme": {ID: "claude-x", MaxOutput: 8192}}},
		{name: "the provider before Anthropic", upstream: "claude-x", want: 8192,
			models: map[string]catalog.Model{"acme": {ID: "claude-x", MaxOutput: 8192}, "anthropic": {ID: "claude-x", MaxOutput: 64_000}}},
		{name: "the provider's own list", upstream: "claude-x", want: 16_000,
			listed: map[string]listedModel{"claude-x": {maxOutput: 16_000}}},
		{name: "the same model at Anthropic", upstream: "claude-x", want: 64_000,
			models: map[string]catalog.Model{"anthropic": {ID: "claude-x", MaxOutput: 64_000}}},
		{name: "the base model at Anthropic", upstream: "ep-1", base: "claude-x", want: 64_000,
			models: map[string]catalog.Model{"anthropic": {ID: "claude-x", MaxOutput: 64_000}}},
		{name: "Chat Completions", upstream: "claude-x", chat: true, want: 8192,
			models: map[string]catalog.Model{"acme": {ID: "claude-x", MaxOutput: 8192}}},
		{name: "a limit in the request", upstream: "claude-x", body: `,"max_output_tokens":100`, want: 100,
			models: map[string]catalog.Model{"acme": {ID: "claude-x", MaxOutput: 8192}}},
		{name: "nothing is known", upstream: "claude-x",
			models: map[string]catalog.Model{"other": {ID: "claude-x", MaxOutput: 8192}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &Gateway{Catalog: catalog.New()}
			for provider, m := range tc.models {
				g.Catalog.SetModels(provider, m)
			}
			rate := int64(price)
			c := candidate{m: (&Channel{ID: "c", Protocol: string(messagesAPI), BaseURL: "https://gateway.example"}).manifest(), revision: 1, providerID: "acme",
				upstream: tc.upstream, baseModel: tc.base, listed: tc.listed, rateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}}
			q := &modelRequest{g: g, api: responsesAPI, asked: "m"}
			body := `{"model":"m","input":"hi","store":false` + tc.body + `}`
			if tc.chat {
				q.api, body = chatAPI, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
			}
			if err := json.Unmarshal([]byte(body), &q.body); err != nil {
				t.Fatal(err)
			}
			err := q.check(c)
			destination := g.describeDestination(c.m.Upstream.URL, c.upstream)
			hold, boundErr := modelAttemptBound(q, c, g.ratesForRequest(q, c, destination.CatalogID), destination)
			if tc.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "max_output_tokens is required") || !errors.Is(boundErr, quota.ErrNoBound) {
					t.Fatalf("an unknown maximum: %v, %v", err, boundErr)
				}
				return
			}
			if err != nil || boundErr != nil {
				t.Fatal(err, boundErr)
			}
			if sent := fmt.Sprint(q.translatedForCandidate(c)["max_tokens"]); sent != fmt.Sprint(tc.want) {
				t.Errorf("max_tokens = %s, want %v", sent, tc.want)
			}
			if input := int64(1000); hold < int64(tc.want) || hold > int64(tc.want)+input {
				t.Errorf("the hold is %d for an answer of up to %v", hold, tc.want)
			}
		})
	}
}

// The same with a real limit: first too small for the longest answer, then large enough.
func TestCodexRequestToClaudeUnderASpendingLimit(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("anthropic", catalog.Model{ID: "claude-limited", MaxOutput: 8192})
	var sent atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent.Store(fmt.Sprint(body["max_tokens"]))
		poolReply(messagesAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	rate := int64(10_000_000) // 8192 tokens cost 81,920 micro-dollars
	ch := Channel{ID: "limited", Name: "Limited", Protocol: string(messagesAPI), BaseURL: upstream.URL, PublicModel: "limited", UpstreamModel: "claude-limited", Enabled: true,
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}}
	if status, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); status != 201 {
		t.Fatalf("create model: %d %s", status, raw)
	}
	const body = `{"model":"limited","input":"hi","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}],"store":false}`
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":81919}]}`, 200)
	readActionable(t, limitsResponse(e, "POST", "/v1/responses", "", "kb", body), 402, "budget_exhausted")
	if sent.Load() != nil {
		t.Fatal("a request that can cost more than the limit was sent")
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":120000}]}`, 200)
	limitsRequest(t, e, "POST", "/v1/responses", "", "kb", body, 200)
	if sent.Load() != "8192" {
		t.Fatalf("max_tokens = %v", sent.Load())
	}
}

func TestResponsesMessagesDispatchStreaming(t *testing.T) {
	t.Parallel()
	e := setup(t)

	_, hits := addPoolDeployment(t, e, "claude-stream", messagesAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode upstream: %v", err)
			return
		}
		if body["stream"] != true {
			t.Errorf("upstream stream=%v, want true", body["stream"])
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(event, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		}
		send("message_start", `{"type":"message_start","message":{"id":"msg_stream_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":50,"cache_read_input_tokens":200,"output_tokens":0}}}`)
		send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello "}}`)
		send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"stream!"}}`)
		send("content_block_stop", `{"type":"content_block_stop","index":0}`)
		send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":18}}`)
		send("message_stop", `{"type":"message_stop"}`)
	})

	reqBody := `{"model":"pool","input":"Stream a greeting","max_output_tokens":256,"stream":true,"store":false}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer kb")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, req)
	e.g.Bus.Wait()

	if w.Code != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("status=%d hits=%d body=%s", w.Code, hits.Load(), w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type=%q, want text/event-stream", ct)
	}

	rawSSE := w.Body.String()
	for _, ev := range []string{"response.created", "response.output_text.delta", "response.output_text.done", "response.completed"} {
		if !strings.Contains(rawSSE, "event: "+ev+"\n") {
			t.Fatalf("missing SSE event %q in:\n%s", ev, rawSSE)
		}
	}

	var deltas strings.Builder
	var completedCached float64
	var sawCompleted bool
	for line := range strings.SplitSeq(rawSSE, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			t.Fatalf("invalid SSE JSON frame %q: %v", data, err)
		}
		switch frame["type"] {
		case "response.output_text.delta":
			d, _ := frame["delta"].(string)
			deltas.WriteString(d)
		case "response.completed":
			sawCompleted = true
			respObj, _ := frame["response"].(map[string]any)
			usageObj, _ := respObj["usage"].(map[string]any)
			details, _ := usageObj["input_tokens_details"].(map[string]any)
			completedCached, _ = details["cached_tokens"].(float64)
		}
	}
	if deltas.String() != "Hello stream!" {
		t.Fatalf("reassembled text=%q, want %q", deltas.String(), "Hello stream!")
	}
	if !sawCompleted || completedCached != 200 {
		t.Fatalf("sawCompleted=%v cached_tokens=%v, want true/200", sawCompleted, completedCached)
	}

	reqID := w.Header().Get("X-Tollarch-Request-Id")
	row := waitForAuditRow(t, e, reqID)
	if row.Status != "ok" {
		t.Fatalf("ledger status=%q, want ok", row.Status)
	}
	quantities := map[string]float64{}
	for _, d := range row.Dims {
		quantities[d.Dim] = d.Quantity
	}
	wantDims := map[string]float64{
		"input_tokens":      50,
		"cache_read_tokens": 200,
		"output_tokens":     18,
	}
	if !maps.Equal(quantities, wantDims) {
		t.Fatalf("ledger dims=%v, want %v", quantities, wantDims)
	}
}

func TestResponsesMessagesDispatchThinkingAndApplyPatchRoundtrip(t *testing.T) {
	t.Parallel()
	e := setup(t)

	var turn atomic.Int32
	var turn2Messages []any
	_, hits := addPoolDeployment(t, e, "claude-thinking", messagesAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		n := turn.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("turn %d decode upstream: %v", n, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			// Verify thinking config and apply_patch custom tool schema.
			thinking, _ := body["thinking"].(map[string]any)
			if thinking["type"] != "enabled" {
				t.Errorf("turn 1 missing thinking.type=enabled: %v", body["thinking"])
			}
			tools, _ := body["tools"].([]any)
			if len(tools) != 1 || tools[0].(map[string]any)["name"] != "apply_patch" {
				t.Errorf("turn 1 unexpected tools: %v", body["tools"])
			}
			fmt.Fprint(w, `{
				"id": "msg_think_1",
				"type": "message",
				"role": "assistant",
				"content": [
					{"type": "thinking", "thinking": "Need to patch main.go", "signature": "sig_anthropic_xyz789"},
					{"type": "tool_use", "id": "toolu_patch_1", "name": "apply_patch", "input": {"input": "*** Begin Patch\n*** Update File: main.go\n*** End Patch"}}
				],
				"stop_reason": "tool_use",
				"usage": {"input_tokens": 100, "output_tokens": 60}
			}`)
			return
		}
		turn2Messages, _ = body["messages"].([]any)
		fmt.Fprint(w, `{
			"id": "msg_think_2",
			"type": "message",
			"role": "assistant",
			"content": [{"type": "text", "text": "Patch applied cleanly."}],
			"stop_reason": "end_turn",
			"usage": {"input_tokens": 40, "cache_read_input_tokens": 120, "output_tokens": 12}
		}`)
	})

	// Turn 1: Extended Thinking + apply_patch custom tool.
	turn1Req := `{
		"model": "pool",
		"input": "Fix main.go",
		"max_output_tokens": 4096,
		"reasoning": {"effort": "medium"},
		"tools": [{"type": "custom", "name": "apply_patch", "description": "Apply a unified diff patch"}],
		"store": false
	}`
	r1 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(turn1Req))
	r1.Header.Set("Authorization", "Bearer kb")
	w1 := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w1, r1)
	e.g.Bus.Wait()

	if w1.Code != http.StatusOK {
		t.Fatalf("turn 1 status=%d body=%s", w1.Code, w1.Body.String())
	}
	var resp1 struct {
		Output []map[string]any `json:"output"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("turn 1 decode: %v", err)
	}
	if len(resp1.Output) != 2 {
		t.Fatalf("turn 1 expected 2 output items (reasoning + custom_tool_call), got %d: %v", len(resp1.Output), resp1.Output)
	}
	reasoningItem := resp1.Output[0]
	toolCallItem := resp1.Output[1]
	encContent, _ := reasoningItem["encrypted_content"].(string)
	if reasoningItem["type"] != "reasoning" || encContent == "" {
		t.Fatalf("turn 1 invalid reasoning item: %v", reasoningItem)
	}
	if toolCallItem["type"] != "custom_tool_call" || toolCallItem["call_id"] != "toolu_patch_1" || toolCallItem["name"] != "apply_patch" {
		t.Fatalf("turn 1 invalid custom_tool_call item: %v", toolCallItem)
	}
	patchInput, _ := toolCallItem["input"].(string)
	if !strings.Contains(patchInput, "*** Begin Patch") {
		t.Fatalf("turn 1 unexpected apply_patch input: %q", patchInput)
	}

	// Turn 2: Echo back reasoning (with encrypted_content), custom_tool_call, and custom_tool_call_output.
	turn2Payload := map[string]any{
		"model":             "pool",
		"max_output_tokens": 4096,
		"reasoning":         map[string]any{"effort": "medium"},
		"tools":             []any{map[string]any{"type": "custom", "name": "apply_patch", "description": "Apply a unified diff patch"}},
		"store":             false,
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "Fix main.go"},
			reasoningItem,
			toolCallItem,
			map[string]any{
				"type":    "custom_tool_call_output",
				"call_id": "toolu_patch_1",
				"output":  "Patched main.go successfully",
			},
		},
	}
	turn2Bytes, err := json.Marshal(turn2Payload)
	if err != nil {
		t.Fatal(err)
	}
	r2 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(turn2Bytes)))
	r2.Header.Set("Authorization", "Bearer kb")
	if pin := w1.Header().Get(sessionPinHeader); pin != "" {
		r2.Header.Set(sessionPinHeader, pin)
	}
	w2 := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w2, r2)
	e.g.Bus.Wait()

	if w2.Code != http.StatusOK || hits.Load() != 2 {
		t.Fatalf("turn 2 status=%d hits=%d body=%s", w2.Code, hits.Load(), w2.Body.String())
	}
	if !strings.Contains(w2.Body.String(), "Patch applied cleanly.") {
		t.Fatalf("turn 2 missing final text: %s", w2.Body.String())
	}

	// Verify turn 2 upstream messages restored the thinking block + signature losslessly.
	if len(turn2Messages) != 3 {
		t.Fatalf("turn 2 expected 3 upstream messages (user, assistant, user), got %d: %v", len(turn2Messages), turn2Messages)
	}
	assistantTurn, _ := turn2Messages[1].(map[string]any)
	assistantBlocks, _ := assistantTurn["content"].([]any)
	if len(assistantBlocks) != 2 {
		t.Fatalf("turn 2 expected 2 assistant blocks (thinking + tool_use), got %v", assistantBlocks)
	}
	thinkingBlk, _ := assistantBlocks[0].(map[string]any)
	if thinkingBlk["type"] != "thinking" || thinkingBlk["thinking"] != "Need to patch main.go" || thinkingBlk["signature"] != "sig_anthropic_xyz789" {
		t.Fatalf("turn 2 thinking block not restored losslessly: %v", thinkingBlk)
	}
	toolUseBlk, _ := assistantBlocks[1].(map[string]any)
	if toolUseBlk["type"] != "tool_use" || toolUseBlk["id"] != "toolu_patch_1" || toolUseBlk["name"] != "apply_patch" {
		t.Fatalf("turn 2 tool_use block mismatch: %v", toolUseBlk)
	}
}

func TestResponsesMessagesDispatchUnsupportedFeaturesNoFailover(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
	}{
		{
			name: "previous_response_id",
			body: `{"model":"pool","input":"continue","previous_response_id":"resp_prev_123","max_output_tokens":256,"store":false}`,
		},
		{
			name: "web_search",
			body: `{"model":"pool","input":"search news","tools":[{"type":"web_search"}],"max_output_tokens":256,"store":false}`,
		},
		{
			name: "compaction",
			body: `{"model":"pool","input":[{"type":"compaction","encrypted_content":"opaque_blob"},{"type":"message","role":"user","content":"next"}],"max_output_tokens":256,"store":false}`,
		},
		{
			name: "max_tokens_required",
			body: `{"model":"pool","input":"no max_output_tokens","store":false}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			_, primaryHits := addPoolDeployment(t, e, "claude-primary", messagesAPI, 20, poolReply(messagesAPI))
			_, backupHits := addPoolDeployment(t, e, "claude-backup", messagesAPI, 5, poolReply(messagesAPI))

			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer kb")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()

			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%d, want 400; body=%s", w.Code, w.Body.String())
			}
			if primaryHits.Load() != 0 || backupHits.Load() != 0 {
				t.Fatalf("unsupported feature triggered upstream/failover calls: primary=%d backup=%d", primaryHits.Load(), backupHits.Load())
			}
			reqID := w.Header().Get("X-Tollarch-Request-Id")
			if reqID == "" {
				t.Fatal("missing X-Tollarch-Request-Id header on 400 response")
			}
			var env struct {
				Error struct {
					Type    string `json:"type"`
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error.Type != "invalid_request_error" || env.Error.Message == "" {
				t.Fatalf("unexpected 400 error envelope: %s", w.Body.String())
			}
			row := waitForAuditRow(t, e, reqID)
			if len(row.Attempts) != 0 || len(row.Dims) != 0 {
				t.Fatalf("rejected translation should record 0 attempts and 0 usage: %+v", row)
			}
		})
	}
}

func TestResponsesMessagesDispatchMayFailoverBlocksTranslationErrors(t *testing.T) {
	rte := &model.ResponsesTranslationError{
		StatusCode: http.StatusBadRequest,
		Code:       "unsupported_feature",
		Message:    "web_search is not supported",
	}
	for _, tc := range []struct {
		name   string
		status int
		err    error
	}{
		{name: "sentinel_status_0", status: 0, err: model.ErrRequestTranslation},
		{name: "sentinel_status_429", status: http.StatusTooManyRequests, err: model.ErrRequestTranslation},
		{name: "sentinel_status_503", status: http.StatusServiceUnavailable, err: model.ErrRequestTranslation},
		{name: "structured_rte_status_0", status: 0, err: rte},
		{name: "structured_rte_status_400", status: http.StatusBadRequest, err: rte},
		{name: "structured_rte_status_429", status: http.StatusTooManyRequests, err: rte},
		{name: "structured_rte_status_503", status: http.StatusServiceUnavailable, err: rte},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if mayFailoverAttempt(true, false, true, false, false, nil, tc.status, tc.err, nil) {
				t.Fatalf("mayFailoverAttempt(%d, %v) = true, want false", tc.status, tc.err)
			}
		})
	}
}

func TestResponsesMessagesDispatchAuditSanitizesCallerInput(t *testing.T) {
	secretRole := "sk-live-secret-role-value-99999"
	rte := &model.ResponsesTranslationError{
		StatusCode: http.StatusBadRequest,
		Code:       "unsupported_role",
		Message:    "unsupported input role: " + secretRole,
	}
	auditErr := sanitizedResponsesTranslationAuditErr(rte)
	if !errors.Is(auditErr, model.ErrRequestTranslation) {
		t.Fatalf("auditErr = %v, want wraps model.ErrRequestTranslation", auditErr)
	}
	if strings.Contains(auditErr.Error(), secretRole) {
		t.Fatalf("auditErr leaked caller input: %q", auditErr.Error())
	}
	if !strings.Contains(auditErr.Error(), "unsupported_role") {
		t.Fatalf("auditErr = %q, want fixed error code", auditErr.Error())
	}
}

func TestResponsesMessagesDispatchPerCandidateTranslatedIsolation(t *testing.T) {
	candSmall := candidate{
		id:       "anth-small",
		upstream: "claude-small",
	}
	candLarge := candidate{
		id:       "anth-large",
		upstream: "claude-large",
	}

	q := &modelRequest{
		api: responsesAPI,
		translated: map[modelAPI]map[string]any{
			messagesAPI: {"max_tokens": 8192},
		},
		translatedByCand: map[string]map[string]any{
			candidateTranslationKey(candSmall): {"max_tokens": 4096},
			candidateTranslationKey(candLarge): {"max_tokens": 8192},
		},
	}

	if got := q.translatedForCandidate(candSmall)["max_tokens"]; got != 4096 {
		t.Fatalf("candSmall max_tokens = %v, want 4096", got)
	}
	if got := q.translatedForCandidate(candLarge)["max_tokens"]; got != 8192 {
		t.Fatalf("candLarge max_tokens = %v, want 8192", got)
	}
}
