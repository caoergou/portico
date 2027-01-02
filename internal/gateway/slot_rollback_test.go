package gateway

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestCheckedSlotRollback(t *testing.T) {
	for _, gone := range []bool{false, true} {
		name := "ready"
		if gone {
			name = "removed"
		}
		t.Run(name, func(t *testing.T) {
			e := limitsFixture(t)
			a := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
			b := slotRoute(t, e, "beta", 2_000_000, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) })
			slotRoute(t, e, "gamma", 2_000_000, poolReply(chatAPI))
			const original = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["gamma","beta"],"revision":0}`
			const next = `{"name":"tollarch/coding","primary_model":"beta","fallback_models":[],"revision":1}`
			const undo = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["gamma","beta"],"revision":2,"rollback":true}`
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", original, 200)
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
			before := getSlotDecision(t, e, next)
			if !before.Allowed || len(before.Current) != 3 || before.Current[1].Model != "gamma" || before.Current[2].Model != "beta" || len(before.Proposed) != 1 {
				t.Fatalf("wrong order %+v", before)
			}
			saveReviewedSlot(t, e, next, before, 200)
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 400)
			rollback := getSlotDecision(t, e, undo)
			if rollback.Traffic.Failures != 1 || rollback.Traffic.LastFailure != w.Header().Get("X-Tollarch-Request-Id") || !rollback.Allowed {
				t.Fatalf("wrong result or rollback evidence: %+v", rollback)
			}
			fake := getSlotDecision(t, e, strings.Replace(undo, `"gamma","beta"`, `"beta","gamma"`, 1))
			if fake.Allowed || !slices.Contains(fake.Reasons, "rollback_unverified") {
				t.Fatal("accepted a different backup order as a rollback")
			}
			if gone {
				ch, _ := e.g.findChannel("alpha")
				ch.Enabled = false
				if _, err := e.g.saveChannel(ch, false); err != nil {
					t.Fatal(err)
				}
				saveReviewedSlot(t, e, undo, rollback, 409)
				if current := getSlotDecision(t, e, undo); current.Allowed || !slices.Contains(current.Reasons, "unavailable") {
					t.Fatalf("offered removed model: %+v", current)
				}
			} else {
				saveReviewedSlot(t, e, undo, rollback, 200)
				slot, _ := e.g.lookupSlot("tollarch/coding")
				if slot.Revision != 3 || slot.PrimaryModel != "alpha" || !slices.Equal(slot.FallbackModels, []string{"gamma", "beta"}) {
					t.Fatalf("failed to restore order %+v", slot)
				}
			}
			if a.Load() != 1 || b.Load() != 1 {
				t.Fatalf("replayed a call %d %d", a.Load(), b.Load())
			}
		})
	}
}

func TestReviewedSlotRejectsPolicyRace(t *testing.T) {
	e := limitsFixture(t)
	slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	slotRoute(t, e, "beta", 1_000_000, poolReply(chatAPI))
	repo := e.g.configRepo()
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	old, _ := e.g.lookupSlot("tollarch/coding")
	wm, err := repo.ConfigRevisionWatermark(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"different","primary_model":"alpha","revision":0}`, 200)
	next := old
	next.PrimaryModel = "beta"
	next.ReviewSequence = &wm.Sequence
	_, err = repo.WriteModelSlot(t.Context(), next, access.AuditEvent{Actor: "alice", RequestID: "stale"})
	if !errors.Is(err, access.ErrSlotConflict) {
		t.Fatalf("accepted stale configuration snapshot: %v", err)
	}
	slots, err := repo.ModelSlots(t.Context())
	if err != nil || len(slots) != 2 || slots[1].PrimaryModel != "alpha" || slots[1].Revision != old.Revision {
		t.Fatalf("partially saved: %v %v", slots, err)
	}
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{RequestID: "stale"})
	if err != nil || len(events) != 0 {
		t.Fatalf("stale write audited as success: %v %v", events, err)
	}
}
