package gateway

import "testing"

func TestSlotReviewCurrentSubscriptionPause(t *testing.T) {
	for _, tc := range []struct{ kind, id string }{{"model", "plan-m"}, {"account", "plan"}} {
		t.Run(tc.kind, func(t *testing.T) {
			e := newConsentEnv(t)
			e.account("plan", "subscription_quota", "plan-m", 0)
			e.mustEnable("plan", nil)
			e.account("next", "free_pool", "next-m", 0)
			e.mustEnable("next", nil)
			repo := e.g.configRepo()
			slot, _, err := e.g.saveModelSlot(t.Context(), repo, modelSlot{Name: "team/coding", PrimaryModel: "plan-m"}, e.g.defaultAuditActor())
			if err != nil {
				t.Fatal(err)
			}
			e.approve("plan")
			next := slot
			next.PrimaryModel = "next-m"
			check := func(ready bool) {
				t.Helper()
				review, err := e.g.reviewSlot(t.Context(), repo, slot, next, false)
				if err != nil {
					t.Fatal(err)
				}
				if len(review.Current) != 1 || len(review.Current[0].Routes) != 1 || review.Current[0].Ready != ready || review.Current[0].Routes[0].Ready != ready {
					t.Errorf("current route should be ready=%t, got %+v", ready, review.Current)
				}
				if len(review.Proposed) != 1 || !review.Proposed[0].Ready {
					t.Errorf("the unrelated free route must keep its own availability: %+v", review.Proposed)
				}
			}
			e.call(consentBob, slot.Name, "plan", 200, 1)
			e.g.Bus.Wait()
			check(true)
			controlRequest(e, "PUT", controlFor(t, e, tc.kind, tc.id).change(), 200)
			e.call(consentBob, slot.Name, "plan", 403, 0)
			e.g.Bus.Wait()
			check(false)
			controlRequest(e, "PUT", controlFor(t, e, tc.kind, tc.id).change(), 200)
			e.call(consentBob, slot.Name, "plan", 200, 1)
			e.g.Bus.Wait()
			check(true)
		})
	}
}
