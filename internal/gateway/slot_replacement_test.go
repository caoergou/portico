package gateway

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSlotReplacementHistory(t *testing.T) {
	e := limitsFixture(t)
	slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	slotRoute(t, e, "beta", 2_000_000, poolReply(chatAPI))
	slotRoute(t, e, "gamma", 2_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta","gamma"],"revision":0}`, 200)
	w := limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"beta","fallback_models":["gamma","alpha"],"revision":1}`, 200)
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
	if err != nil || len(events) != 1 || !slices.ContainsFunc(events[0].Changes, func(c access.AuditChange) bool {
		return c.Field == "fallback_models" && c.From == "beta, gamma" && c.To == "gamma, alpha"
	}) {
		t.Fatalf("audit lost the old fallback order: %+v %v", events, err)
	}
}

func TestSlotCallerRequirements(t *testing.T) {
	e := limitsFixture(t)
	slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	for _, tc := range []struct {
		body  string
		tools bool
	}{
		{slotChat, false},
		{`{"tools":[{"type":"function","function":{"name":"private_tool","parameters":{"type":"object"}}}],` + slotChat[1:], true},
		{`{"model":"tollarch/coding","max_tokens":10,"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"private_call","type":"function","function":{"name":"private_tool","arguments":"{}"}}]},{"role":"tool","tool_call_id":"private_call","content":"private_result"}]}`, false},
	} {
		w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", tc.body, 200)
		row := limitsLedgerEvent(t, e, w)
		var attempts []struct {
			Needs *struct {
				Tools bool `json:"tools"`
				Bound bool `json:"bound"`
			} `json:"slot_needs"`
		}
		if json.Unmarshal([]byte(row.AttemptsJSON), &attempts) != nil || len(attempts) != 1 || attempts[0].Needs == nil || attempts[0].Needs.Tools != tc.tools || attempts[0].Needs.Bound || strings.Contains(row.AttemptsJSON, "private_") {
			t.Fatalf("missing or unsafe slot evidence (tools=%v)", tc.tools)
		}
	}
}
