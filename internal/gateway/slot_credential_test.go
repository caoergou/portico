package gateway

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestSharedCredentialAlertSlotReview(t *testing.T) {
	e := limitsFixture(t)
	clock := newHealthClock(e)
	slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	saveTestConnection(t, e.g, Connection{ID: "shared", Name: "Shared", BaseURL: "https://example.invalid/v1", Deployments: []Deployment{
		{ID: "first", Name: "First", Protocol: string(chatAPI), PublicModel: "gamma", UpstreamModel: "one", Enabled: true},
		{ID: "second", Name: "Second", Protocol: string(chatAPI), PublicModel: "beta", UpstreamModel: "two", Enabled: true},
	}}, secretUpdate{})
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	if before := getSlotDecision(t, e, updateCoding); len(before.Proposed) != 1 || slices.Contains(before.Reasons, "unavailable") {
		t.Fatalf("beta unavailable before the pause: %+v", before.Proposed)
	}
	for _, c := range e.g.channels.snapshot() {
		if c.PublicModel == "gamma" {
			for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
				e.g.router().finishAttempt(e.g, c.ConnectionID, c.ID, c.Revision, e.g.channelRuntimeTag(c), false, status, nil, "5", false)
			}
		}
	}
	clock.advance(6 * time.Second)
	if result := getSlotDecision(t, e, updateCoding); result.Allowed || len(result.Proposed) != 1 || !slices.Contains(result.Reasons, "unavailable") {
		t.Fatalf("cannot replace alpha with paused beta: %+v %v", result.Proposed, result.Reasons)
	}
}
