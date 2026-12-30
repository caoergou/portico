package gateway

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

func TestSlotReviewSubscription(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
		fallbacks      []string
		allowed        bool
	}{
		{name: "approved public model only", from: "first", to: "plan"},
		{name: "protected primary", from: "plan", to: "next"},
		{name: "protected paid destination", from: "first", to: "next", fallbacks: []string{"plan-m"}},
		{name: "independent paid models", from: "first", to: "next", allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newConsentEnv(t)
			for _, id := range []string{"first", "next", "plan"} {
				mode := "paygo"
				if id == "plan" {
					mode = "subscription_quota"
				}
				e.account(id, mode, id+"-m", 0)
				e.mustEnable(id, nil)
			}
			slot, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{
				Name: "team/coding", PrimaryModel: tc.from + "-m", FallbackModels: tc.fallbacks,
			}, e.g.defaultAuditActor())
			if err != nil {
				t.Fatal(err)
			}
			e.approve("plan")
			e.call(consentBob, slot.Name, tc.from, 200, 1)
			e.g.Bus.Wait()

			// Use the administrator session for review and save, then verify the
			// actual member request still reaches the approved destination.
			admin := &env{g: e.g}
			e.g.Cfg.PublicURL = "http://tollarch.test"
			statsSession(t, admin)
			body := fmt.Sprintf(`{"name":%q,"revision":%d,"primary_model":%q,"fallback_models":[]`, slot.Name, slot.Revision, tc.to+"-m")
			w := limitsRequest(t, admin, "POST", reviewSlotURL, "admin", "", body+"}", 200)
			var review slotDecision
			if err := json.Unmarshal(w.Body.Bytes(), &review); err != nil || review.Traffic.Members != 1 || review.Token == "" {
				t.Fatalf("review of active fixed name: %+v, %v", review, err)
			}
			status, expected := 409, tc.from
			if tc.allowed {
				if !review.Allowed {
					t.Fatalf("unrelated subscription blocked a paid change: %+v", review)
				}
				status, expected = 200, tc.to
			} else if review.Allowed || review.Checks["access"] == "verified" || !slices.Contains(review.Reasons, "subscription") {
				t.Errorf("approval does not cover the proposed revision: %+v", review)
			}
			limitsRequest(t, admin, "PUT", adminSlotsPath, "admin", "", reviewedSlotRequest(body+"}", review), status)
			if e.calls(tc.from) != 1 || e.calls(tc.to) != 0 {
				t.Fatal("review or save sent an upstream request")
			}
			e.call(consentBob, slot.Name, expected, 200, 1)
			if !tc.allowed && e.calls(tc.to) != 0 {
				t.Fatal("rejected destination received a member request")
			}
		})
	}
}

func TestSlotUnchangedWriteKeepsSubscriptionApproval(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	slot, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: "team/coding", PrimaryModel: "plan-m"}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	e.approve("plan")
	e.call(consentBob, slot.Name, "plan", 200, 1)
	e.g.Bus.Wait()
	admin := &env{g: e.g}
	e.g.Cfg.PublicURL = "http://tollarch.test"
	statsSession(t, admin)
	body := fmt.Sprintf(`{"name":%q,"revision":%d,"primary_model":%q}`, slot.Name, slot.Revision, slot.PrimaryModel)
	w := limitsRequest(t, admin, "PUT", adminSlotsPath, "admin", "", body, 200)
	var saved modelSlot
	if json.Unmarshal(w.Body.Bytes(), &saved) != nil || saved.Revision != slot.Revision {
		t.Fatal("an unchanged save replaced the approved revision")
	}
	e.call(consentBob, slot.Name, "plan", 200, 1)
}

func TestSlotReviewedNoopKeepsLastChange(t *testing.T) {
	e := replacementFixture(t)
	saveReviewedSlot(t, e, updateCoding, getSlotDecision(t, e, updateCoding), 200)
	const same = `{"name":"tollarch/coding","primary_model":"beta","fallback_models":[],"revision":2}`
	review := getSlotDecision(t, e, same)
	tampered := review
	tampered.Token = "different-review"
	saveReviewedSlot(t, e, same, tampered, 409)
	saveReviewedSlot(t, e, same, review, 200)
	current, ok := e.g.lookupSlot("tollarch/coding")
	previous, err := e.g.Access.PreviousSlotBindings(t.Context(), []modelSlot{current})
	if err != nil || !ok || current.Revision != 2 || previous[current.Name].PrimaryModel != "alpha" {
		t.Fatalf("unchanged save lost the last replacement: rev=%d, previous=%v, err=%v", current.Revision, previous, err)
	}
}

func TestSlotUnavailableRollbackStillShowsApproval(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.account("paid", "paygo", "paid-m", 0)
	e.mustEnable("paid", nil)
	repo := e.g.configRepo()
	initial, _, err := e.g.saveModelSlot(t.Context(), repo, modelSlot{Name: "team/coding", PrimaryModel: "plan-m"}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	next := initial
	next.PrimaryModel = "paid-m"
	current, _, err := e.g.saveModelSlot(t.Context(), repo, next, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	initial.Revision = current.Revision
	result, err := e.g.reviewSlot(t.Context(), repo, current, initial, true)
	if err != nil || result.Allowed || !slices.Contains(result.Reasons, "subscription") || !slices.Contains(result.Reasons, "unavailable") {
		t.Fatalf("disabled subscription needs separate approval on restoration: %v, %v", result.Reasons, err)
	}
}
