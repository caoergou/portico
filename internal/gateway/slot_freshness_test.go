package gateway

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSlotEvidenceRecoveryPerClient(t *testing.T) {
	e := replacementFixture(t)
	now := time.Now().UTC()
	a := meter.Attempt{Status: "ok", DeploymentID: "alpha", Revision: 1, UpstreamModel: "alpha", ClientProtocol: string(chatAPI), Stream: new(false), Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 16}}}
	add := func(id, client, key string, delta time.Duration) {
		t.Helper()
		row := meter.Row{Time: now.Add(delta), RequestID: id, Origin: meter.OriginClient, User: "bob", KeyID: key, Client: client, Capability: "model:managed/alpha", RequestedModel: "tollarch/coding", SlotRevision: 1, Status: "ok", Attempts: []meter.Attempt{a}}
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	add("legacy", "codex", "one", -30*24*time.Hour+time.Minute)
	a.SlotNeeds = &meter.SlotNeeds{}
	add("different-client", "openai-sdk", "one", -4*time.Minute)
	add("different-key", "codex", "two", -3*time.Minute)
	if v := getSlotDecision(t, e, updateCoding); !v.Allowed || v.Checks["tools"] != "unknown" {
		t.Fatal("different client or key cleared missing evidence")
	}
	add("observed", "codex", "one", -2*time.Minute)
	if v := getSlotDecision(t, e, updateCoding); !v.Allowed || v.Checks["tools"] != "unknown" {
		t.Fatal("a text call cleared unknown tool history")
	}
	e.g.DemoTime = now.Add(2 * time.Minute)
	if v := getSlotDecision(t, e, updateCoding); !v.Allowed || v.Checks["tools"] != "unused" {
		t.Fatalf("new evidence ignored: %v", v.Reasons)
	}
}

func TestSlotNewTrafficInvalidatesSave(t *testing.T) {
	e := replacementFixture(t)
	current, _ := e.g.lookupSlot("tollarch/coding")
	next := current
	next.PrimaryModel = "beta"
	repo := e.g.configRepo()
	review, err := e.g.reviewSlot(t.Context(), repo, current, next, false)
	if err != nil || !review.Allowed {
		t.Fatalf("review: %v %v", review.Reasons, err)
	}
	next.ReviewSequence = &review.sequence
	// Simulate a whole request arriving between the last review scan and commit.
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", `{"tools":[{"type":"function","function":{"name":"private_tool","parameters":{"type":"object"}}}],`+slotChat[1:], 200)
	if _, _, err := e.g.commitModelSlot(t.Context(), repo, next, e.g.defaultAuditActor(), &review.activity); !errors.Is(err, access.ErrSlotConflict) {
		t.Fatalf("new request omitted from review: %v", err)
	}
	slot, _ := e.g.lookupSlot(current.Name)
	if slot.Revision != current.Revision || slot.PrimaryModel != current.PrimaryModel {
		t.Fatal("stale review made a write")
	}
}

func TestSlotReopenFallbackOnly(t *testing.T) {
	e := replacementFixture(t)
	const edit = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta"],"revision":1}`
	saveReviewedSlot(t, e, edit, getSlotDecision(t, e, edit), 200)
	list := limitsRequest(t, e, "GET", adminSlotsPath, "alice", "", "", 200)
	var got struct {
		Slots []struct{ Previous *modelSlot }
	}
	if json.Unmarshal(list.Body.Bytes(), &got) != nil || len(got.Slots) != 1 || got.Slots[0].Previous == nil || got.Slots[0].Previous.PrimaryModel != "alpha" || got.Slots[0].Previous.FallbackModels == nil || len(got.Slots[0].Previous.FallbackModels) != 0 {
		t.Fatalf("lost empty backup chain: %s", list.Body)
	}
}

func TestSlotReviewCountsPersonalGrants(t *testing.T) {
	e := replacementFixture(t)
	add := func(capability string) {
		t.Helper()
		_, err := e.g.Access.SQLiteStore().DB().Exec("INSERT INTO capability_grants (user_id,capability,granted_by,granted_at,request_id) VALUES (?,?,?,?,?)", "carol", capability, "alice", time.Now().UTC().Format(time.RFC3339Nano), "grant-"+capability)
		if err != nil {
			t.Fatal(err)
		}
	}
	add("model:managed/beta")
	if v := getSlotDecision(t, e, updateCoding); v.Allowed || !slices.Contains(v.Reasons, "access") {
		t.Fatal("a dormant personal grant widened the fixed name")
	}
	add("model:managed/alpha")
	if v := getSlotDecision(t, e, updateCoding); !v.Allowed {
		t.Fatal("equal personal grants blocked", v.Reasons)
	}
}
