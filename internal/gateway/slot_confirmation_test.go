package gateway

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSlotReviewNamedConfirmations(t *testing.T) {
	e := replacementFixture(t)
	row := meter.Row{Time: time.Now().UTC().Add(-time.Minute), RequestID: "old", Origin: meter.OriginClient, User: "bob", KeyID: "kb",
		Client: "codex", Capability: "model:managed/alpha", RequestedModel: "tollarch/coding", SlotRevision: 1, Status: "ok",
		Attempts: []meter.Attempt{{Status: "ok", DeploymentID: "alpha", Revision: 1, UpstreamModel: "alpha", ClientProtocol: string(chatAPI), Stream: new(false)}}}
	if err := e.g.Ledger.Record(row); err != nil {
		t.Fatal(err)
	}
	// The legacy row has no verified connection. This successful call on
	// the live deployment supplies rollback evidence without erasing unknowns.
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	const approve = `,"acknowledged_checks":["tools","streaming","continuation","context","access"]`
	const rollback = `{"name":"tollarch/coding","primary_model":"alpha","revision":2,"rollback":true}`
	for _, body := range []string{updateCoding, rollback} {
		r := getSlotDecision(t, e, body)
		if !r.Allowed || len(r.Checks) != 5 {
			t.Fatalf("expected five confirmable checks: %v, %v", r.Checks, r.Reasons)
		}
		for key, verdict := range r.Checks {
			if verdict != "unknown" {
				t.Fatalf("missing legacy facts became %s=%s", key, verdict)
			}
		}
		req := strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"review_token":%q`, r.Token)
		for _, fields := range []string{"", `,"acknowledged_checks":[]`,
			`,"acknowledged_checks":["tools","streaming","continuation","context"]`,
			`,"acknowledged_checks":["tools","tools","continuation","context","access"]`,
			`,"acknowledged_checks":["tools","streaming","continuation","context","other"]`,
			`,"acknowledged_checks":["tools","streaming","continuation","context","access","tools"]`} {
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", req+fields+"}", 409)
		}
		limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", req+approve+"}", 200)
		limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", req+approve+"}", 409)
	}
	slot, _ := e.g.lookupSlot("tollarch/coding")
	if slot.PrimaryModel != "alpha" || slot.Revision != 3 {
		t.Fatalf("wrong rollback %+v", slot)
	}
}

func TestSlotReviewInconclusiveProbe(t *testing.T) {
	e := replacementFixture(t)
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", `{"tools":[{"type":"function","function":{"name":"fn","parameters":{"type":"object"}}}],`+slotChat[1:], 200)
	for _, detail := range []string{"transport_error", "upstream_error", "timeout", "quota_denied", "no_tool_call", "tool_result_mismatch"} {
		slotToolEvidence(t, e, "beta", "failed", detail)
		r := getSlotDecision(t, e, updateCoding)
		if detail == "no_tool_call" || detail == "tool_result_mismatch" {
			if r.Allowed || r.Checks["tools"] != "incompatible" || !slices.Contains(r.Reasons, "tools") {
				t.Fatalf("%s was not blocked: %v, %v", detail, r.Checks, r.Reasons)
			}
		} else if !r.Allowed || r.Checks["tools"] != "unknown" {
			t.Fatalf("%s incorrectly decided compatibility: %v, %v", detail, r.Checks, r.Reasons)
		}
	}
}

func TestSlotDirectEditIsSeparateFromReview(t *testing.T) {
	e := replacementFixture(t)
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", `{"tools":[{"type":"function","function":{"name":"fn","parameters":{"type":"object"}}}],`+slotChat[1:], 200)
	slotToolEvidence(t, e, "beta", "unsupported", "no_tools")
	r := getSlotDecision(t, e, updateCoding)
	if r.Allowed || !slices.Contains(r.Reasons, "tools") {
		t.Fatalf("incompatible replacement offered %v", r.Reasons)
	}
	saveReviewedSlot(t, e, updateCoding, r, 409)
	start := strings.TrimSuffix(updateCoding, "}")
	for _, fields := range []string{`"review_token":""`, `"review_token":null`, `"acknowledged_checks":[]`, `"acknowledged_checks":null`, `"acknowledged_checks":["tools"]`, `"rollback":true`} {
		limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", start+","+fields+"}", 400)
	}
	limitsRequest(t, e, "POST", reviewSlotURL, "alice", "", start+`,"review_token":""}`, 400)
	limitsRequest(t, e, "POST", reviewSlotURL, "alice", "", start+`,"acknowledged_checks":[]}`, 400)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", updateCoding, 200)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", updateCoding, 409)
	slot, _ := e.g.lookupSlot("tollarch/coding")
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetKind: "model_slot", TargetID: slot.Name})
	if err != nil || len(events) != 2 || slot.PrimaryModel != "beta" || slot.Revision != 2 || len(slot.FallbackModels) > 0 {
		t.Fatalf("direct edit and creation only: %v, %d records, %+v", err, len(events), slot)
	}
}

func TestSlotReviewNoUnknownChecks(t *testing.T) {
	r := slotReview{Allowed: true, Token: "current", Checks: map[string]string{"tools": "verified", "streaming": "unused"}}
	if !r.confirms("current", nil) || !r.confirms("current", []string{}) || r.confirms("older", nil) || r.confirms("current", []string{"tools"}) {
		t.Fatal("unexpected confirmation with no unknown checks")
	}
}
