package gateway

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

const reviewSlotURL = adminSlotsPath + "/review"

type slotDecision struct {
	Allowed           bool              `json:"allowed"`
	Token             string            `json:"token"`
	Reasons           []string          `json:"reasons"`
	Checks            map[string]string `json:"checks"`
	Traffic           slotTraffic       `json:"traffic"`
	Current, Proposed []struct {
		Model  string
		Routes []struct{ Price *adminModelPrice }
	}
}

func getSlotDecision(t *testing.T, e *env, body string) slotDecision {
	t.Helper()
	w := limitsRequest(t, e, "POST", reviewSlotURL, "alice", "", body, 200)
	var decision slotDecision
	if err := json.Unmarshal(w.Body.Bytes(), &decision); err != nil || decision.Token == "" || decision.Reasons == nil || decision.Traffic.Callers == nil || strings.Contains(w.Body.String(), "private_") || strings.Contains(w.Body.String(), "127.0.0.1") {
		t.Fatalf("invalid review %v %s", err, w.Body)
	}
	return decision
}

func reviewedSlotRequest(body string, review slotDecision) string {
	req := strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"review_token":%q`, review.Token)
	var names []string
	for key, verdict := range review.Checks {
		if verdict == "unknown" {
			names = append(names, key)
		}
	}
	if len(names) != 0 {
		slices.Sort(names)
		data, _ := json.Marshal(names)
		req += `,"acknowledged_checks":` + string(data)
	}
	return req + "}"
}

func saveReviewedSlot(t *testing.T, e *env, body string, review slotDecision, status int) {
	t.Helper()
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", reviewedSlotRequest(body, review), status)
}

func requireSlotConfirmation(t *testing.T, e *env, body, key string) slotDecision {
	t.Helper()
	review := getSlotDecision(t, e, body)
	if !review.Allowed || review.Checks[key] != "unknown" {
		t.Fatalf("expected %s confirmation: %v, %v", key, review.Checks, review.Reasons)
	}
	// Confirm all other unknowns, withholding just this one.
	delete(review.Checks, key)
	saveReviewedSlot(t, e, body, review, 409)
	review.Checks[key] = "unknown"
	return review
}

func slotToolEvidence(t *testing.T, e *env, id, status, detail string) {
	t.Helper()
	saveSlotProbe(t, e, id, "tool_call", status, detail)
}

func saveSlotProbe(t *testing.T, e *env, id, feature, status, detail string) {
	t.Helper()
	c, ok := e.g.findChannel(id)
	if !ok {
		t.Fatal(id)
	}
	k := featureProbeKey{id, "openai-chat", feature}
	selected, binding, err := e.g.beginFeatureProbe(k, c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer e.g.endFeatureProbe(k)
	result := featureProbeResult{ChannelID: id, Revision: c.Revision, Protocol: k.protocol, Feature: k.feature, Status: status, Detail: detail, CheckedAt: time.Now().UTC(), RequestIDs: []string{"aabb000000000001", "aabb000000000002"}}
	if _, err = e.g.saveFeatureProbe(selected, binding, result); err != nil {
		t.Fatal(err)
	}
}

func TestSlotReviewScopeAndCompatibility(t *testing.T) {
	e := limitsFixture(t)
	a := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	b := slotRoute(t, e, "beta", 2_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	for _, who := range []struct {
		user, key string
		status    int
	}{{"", "", 401}, {"bob", "", 403}, {"", "kb", 403}, {"alice", "ka", 403}} {
		w := limitsRequest(t, e, "POST", reviewSlotURL, who.user, who.key, updateCoding, who.status)
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatal("missing review boundary")
		}
	}
	limitsRequest(t, e, "GET", adminSlotsPath, "alice", "", "", 200)
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", `{"tools":[{"type":"function","function":{"name":"private_tool","parameters":{"type":"object"}}}],`+slotChat[1:], 200)
	// A healthy text call does not establish support for an agent's tools.
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", strings.Replace(slotChat, "tollarch/coding", "beta", 1), 200)
	first := requireSlotConfirmation(t, e, updateCoding, "tools")
	if first.Traffic.Members != 1 {
		t.Fatalf("unverified tools: %+v", first)
	}
	slotToolEvidence(t, e, "beta", "unsupported", "no_tools")
	denied := getSlotDecision(t, e, updateCoding)
	if denied.Allowed || denied.Checks["tools"] != "incompatible" || !slices.Contains(denied.Reasons, "tools") {
		t.Fatalf("unsupported tools: %+v", denied)
	}
	saveReviewedSlot(t, e, updateCoding, denied, 409)
	saveReviewedSlot(t, e, updateCoding, first, 409)
	slotToolEvidence(t, e, "beta", "passed", "tool_roundtrip_ok")
	good := getSlotDecision(t, e, updateCoding)
	if !good.Allowed || good.Checks["tools"] != "verified" || len(good.Current) != 1 || len(good.Proposed) != 1 || *good.Current[0].Routes[0].Price.Input != 1 || *good.Proposed[0].Routes[0].Price.Input != 2 {
		t.Fatalf("review: %+v", good)
	}
	saveReviewedSlot(t, e, updateCoding, first, 409)
	saveReviewedSlot(t, e, updateCoding, good, 200)
	saveReviewedSlot(t, e, updateCoding, good, 409)
	if a.Load() != 1 || b.Load() != 1 {
		t.Fatalf("review sent a billable call %d/%d", a.Load(), b.Load())
	}
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetKind: "model_slot", TargetID: "tollarch/coding"})
	if err != nil || len(events) != 2 {
		t.Fatalf("expected one creation and one change: %v %v", events, err)
	}
}
