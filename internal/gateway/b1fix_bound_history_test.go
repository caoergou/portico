package gateway

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

// Inline reasoning history is sized like other input, so a spend limit must not refuse it.
// Server-held history and hosted tools stay unbounded and never leave the gateway.
func TestSpendLimitReservesInlineReasoningHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		api      modelAPI
		path     string
		body     string
		status   int
		wantCode string
	}{
		{"messages thinking", messagesAPI, "/v1/messages", `{"model":"b1-fixture","max_tokens":64,"messages":[` +
			`{"role":"user","content":"list files"},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"run ls","signature":"sig-upstream"},{"type":"tool_use","id":"tu1","name":"bash","input":{"cmd":"ls"}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"a.go"}]}],` +
			`"tools":[{"name":"bash","input_schema":{"type":"object"}}]}`, 200, ""},
		{"messages redacted thinking", messagesAPI, "/v1/messages", `{"model":"b1-fixture","max_tokens":64,"messages":[` +
			`{"role":"user","content":"hi"},` +
			`{"role":"assistant","content":[{"type":"redacted_thinking","data":"opaque-upstream"},{"type":"text","text":"hello"}]},` +
			`{"role":"user","content":"again"}]}`, 200, ""},
		{"responses encrypted reasoning", responsesAPI, "/v1/responses", `{"model":"b1-fixture","max_output_tokens":64,"input":[` +
			`{"role":"user","content":"hi"},` +
			`{"type":"reasoning","summary":[],"encrypted_content":"opaque-upstream"},` +
			`{"role":"user","content":"again"}]}`, 200, ""},
		{"responses previous id", responsesAPI, "/v1/responses", `{"model":"b1-fixture","max_output_tokens":64,"previous_response_id":"resp-1","input":"again"}`, 400, ""},
		{"responses item reference", responsesAPI, "/v1/responses", `{"model":"b1-fixture","max_output_tokens":64,"input":[{"type":"item_reference","id":"rs_1"},{"role":"user","content":"again"}]}`, 400, ""},
		// compaction passes checkResponsesInputs but is a server-side history handle: costBoundable must refuse it.
		{"responses compaction", responsesAPI, "/v1/responses", `{"model":"b1-fixture","max_output_tokens":64,"input":[` +
			`{"type":"compaction","encrypted_content":"opaque-server-state"},{"role":"user","content":"again"}]}`, 400, "request_cost_unbounded"},
		// Images are bounded by a per-image ceiling, wherever the client puts them.
		{"messages image and tool result screenshot", messagesAPI, "/v1/messages", `{"model":"b1-fixture","max_tokens":64,"messages":[` +
			`{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]},` +
			`{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"screenshot","input":{}}]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}]}],` +
			`"tools":[{"name":"screenshot","input_schema":{"type":"object"}}]}`, 200, ""},
		{"responses input image", responsesAPI, "/v1/responses", `{"model":"b1-fixture","max_output_tokens":64,"input":[` +
			`{"role":"user","content":[{"type":"input_text","text":"what is this"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]}]}`, 200, ""},
		{"messages hosted mcp", messagesAPI, "/v1/messages", `{"model":"b1-fixture","max_tokens":64,"mcp_servers":[{"type":"url","url":"https://mcp.invalid","name":"x"}],"messages":[{"role":"user","content":"hi"}]}`, 400, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := limitsFixture(t)
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				poolReply(tc.api)(w, r)
			}))
			t.Cleanup(upstream.Close)
			base := upstream.URL
			if tc.api != messagesAPI {
				base += "/v1"
			}
			rate := int64(1_000_000)
			ch := Channel{ID: "b1-fixture", Name: "B1 fixture", Protocol: string(tc.api), BaseURL: base,
				PublicModel: "b1-fixture", UpstreamModel: "custom-b1-fixture", Enabled: true,
				RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}}
			if status, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); status != 201 {
				t.Fatalf("create model: %d %s", status, raw)
			}
			limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":50000000}]}`, 200)

			w := limitsRequest(t, e, "POST", tc.path, "", "kb", tc.body, tc.status)
			row := limitsLedgerEvent(t, e, w)
			if tc.status != 200 {
				if hits.Load() != 0 || row.Status == "ok" || row.Microdollars != nil {
					t.Fatalf("unbounded request left the gateway or was charged: hits=%d row=%+v", hits.Load(), row)
				}
				if tc.wantCode != "" {
					readActionable(t, w, tc.status, tc.wantCode)
					if row.ErrorCode != quota.ErrNoBound.Error() {
						t.Fatalf("want cost-bound refusal, got error code %q", row.ErrorCode)
					}
				}
				return
			}
			if hits.Load() != 1 || row.Status != "ok" || row.CostPending || row.Microdollars == nil || *row.Microdollars <= 0 {
				t.Fatalf("inline reasoning history was not reserved and settled: hits=%d row=%+v", hits.Load(), row)
			}
		})
	}
}

// A reservation bound does not make the turn portable: bound history still pins one deployment.
func TestInlineReasoningHistoryStaysNonReplayable(t *testing.T) {
	t.Parallel()
	q := &modelRequest{api: messagesAPI, body: map[string]any{"messages": []any{
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "thinking", "thinking": "x", "signature": "sig-upstream"}}},
	}}}
	if q.replayable() || !q.costBoundable() {
		t.Fatalf("replayable=%t costBoundable=%t, want false and true", q.replayable(), q.costBoundable())
	}
}

func TestServerHeldHistoryHasNoCostBound(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]map[string]any{
		"previous response":  {"previous_response_id": "resp-1", "input": "again"},
		"conversation":       {"conversation": "conv-1", "input": "again"},
		"prompt template":    {"prompt": map[string]any{"id": "pmpt_1"}, "input": "hi"},
		"item reference":     {"input": []any{map[string]any{"type": "item_reference", "id": "rs_1"}}},
		"compaction":         {"input": []any{map[string]any{"type": "compaction", "encrypted_content": "opaque"}}},
		"nested output ref":  {"input": []any{map[string]any{"type": "function_call_output", "output": []any{map[string]any{"type": "item_reference", "id": "rs_1"}}}}},
		"hosted search":      {"web_search_options": map[string]any{}, "input": "hi"},
		"context management": {"context_management": map[string]any{"type": "auto"}, "input": "hi"},
		"tool search output hosted": {"input": []any{map[string]any{"type": "tool_search_output", "call_id": "c1",
			"tools": []any{map[string]any{"type": "web_search"}}}}},
	} {
		if (&modelRequest{api: responsesAPI, body: body}).costBoundable() {
			t.Errorf("%s: costBoundable=true, want false", name)
		}
	}
	// A tool_search_output carrying only client-executed tools is inline and stays boundable.
	clientTools := &modelRequest{api: responsesAPI, body: map[string]any{"input": []any{
		map[string]any{"type": "tool_search_output", "call_id": "c1", "tools": []any{map[string]any{"type": "function", "name": "f"}}},
	}}}
	if !clientTools.costBoundable() {
		t.Error("client-only tool_search_output must stay boundable")
	}
}

// Bound history must disable failover even for a failover-eligible error. Dispatch computes
// allowFallback = FallbacksAllowed() && replayable(); this exercises that gate against the real
// failover decision with a 429 (which a portable request does fail over on). If replayable() wrongly
// returned true for bound history, both assertions below would flip and the test would fail.
func TestBoundHistoryDisablesFailoverOnRetryableError(t *testing.T) {
	t.Parallel()
	bound := &modelRequest{api: messagesAPI, body: map[string]any{"messages": []any{
		map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "thinking", "thinking": "x", "signature": "sig-upstream"}}},
	}}}
	portable := &modelRequest{api: messagesAPI, body: map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "hi"},
	}}}
	if bound.replayable() {
		t.Fatal("bound history must not be replayable")
	}
	if !portable.replayable() {
		t.Fatal("portable history must be replayable")
	}
	err429 := errors.New("upstream rate limited")
	// allowFallback mirrors dispatch with fallbacks allowed: it is exactly replayable().
	if mayFailoverAttempt(bound.replayable(), true, true, false, false, nil, 429, err429, nil) {
		t.Fatal("bound history must not fail over on a 429")
	}
	if !mayFailoverAttempt(portable.replayable(), true, true, false, false, nil, 429, err429, nil) {
		t.Fatal("a portable request must fail over on a 429")
	}
}
