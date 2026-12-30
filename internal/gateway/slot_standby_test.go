package gateway

import (
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSlotReplacementPreservesStandbyPolicy(t *testing.T) {
	const start = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["gamma"],"revision":0}`
	const edit = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta"],"revision":1}`
	for _, tc := range []struct {
		name, reason string
	}{
		{"counter", "billing"}, {"waiver", "billing"}, {"grant", "access"}, {"shared", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			for _, name := range []string{"alpha", "beta", "gamma"} {
				slotRoute(t, e, name, 1_000_000, poolReply(chatAPI))
			}
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", start, 200)
			switch tc.name {
			case "counter", "shared":
				pattern := "model:managed/gamma"
				if tc.name == "shared" {
					pattern = "model:managed/*"
				}
				group := e.g.Cfg.Groups["eng"]
				group.Quota = map[string]map[string]float64{pattern: {"input_tokens": 1}}
				e.g.Cfg.Groups["eng"] = group
			case "waiver":
				// The primary is exempt. The standby is still metered.
				for _, name := range []string{"alpha", "beta"} {
					limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/"+name, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
				}
			case "grant":
				limitsRequest(t, e, "PUT", "/admin/api/model-access/gamma", "alice", "", `{"groups":["design"],"revision":0}`, 200)
			}
			review := getSlotDecision(t, e, edit)
			if tc.reason == "" {
				if !review.Allowed {
					t.Fatalf("shared counter blocked a compatible standby: %v", review.Reasons)
				}
				saveReviewedSlot(t, e, edit, review, 200)
				return
			}
			if review.Allowed || !slices.Contains(review.Reasons, tc.reason) {
				t.Fatalf("replacement dropped the old standby's %s check: %v", tc.reason, review.Reasons)
			}
			saveReviewedSlot(t, e, edit, review, 409)
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", edit, 200)
		})
	}
}

func TestSlotStandbyPreservesKeyScope(t *testing.T) {
	const start = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["gamma"],"revision":0}`
	const edit = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta"],"revision":1}`
	for _, tc := range []struct {
		name           string
		models         []string
		retired, allow bool
	}{
		{"live", []string{"alpha", "beta"}, false, false},
		{"removed", []string{"alpha", "beta"}, true, false},
		{"fixed-name", []string{"tollarch/coding"}, true, true},
		{"all-three", []string{"alpha", "beta", "gamma"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			for _, name := range []string{"alpha", "beta", "gamma"} {
				slotRoute(t, e, name, 1_000_000, poolReply(chatAPI))
			}
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", start, 200)
			key, _, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "scoped-standby", access.ScopedKeyOptions{AllowedModels: tc.models})
			if err != nil {
				t.Fatal(err)
			}
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 200)
			e.g.Bus.Wait()
			if tc.retired {
				limitsRequest(t, e, "POST", "/admin/api/channels/archive", "alice", "", `{"routes":[{"id":"gamma","revision":1}]}`, 200)
			}
			review := getSlotDecision(t, e, edit)
			if tc.allow {
				if !review.Allowed {
					t.Fatalf("compatible standby rejected: %v", review.Reasons)
				}
				saveReviewedSlot(t, e, edit, review, 200)
				return
			}
			if review.Allowed || !slices.Contains(review.Reasons, "access") {
				t.Fatalf("a key blocked on the previous standby gained fallback access: %v", review.Reasons)
			}
			saveReviewedSlot(t, e, edit, review, 409)
		})
	}
}
