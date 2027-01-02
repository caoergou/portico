package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

// Only the account metadata uses the reserved plan address. Keep the test
// transport on the local simulator even when the check regresses.
func TestSubscriptionRestrictedProbeStopsBeforeEgress(t *testing.T) {
	e := newConsentEnv(t)
	e.account("team", "subscription_quota", "studio", 10)
	e.mustEnable("team", nil)
	admin, err := e.g.Access.PrincipalFor("admin")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), ctxKey{}, admin)
	channel := e.g.channels.snapshot()[0]
	channel.plan.BaseURL = "https://api.stepfun.com/step_plan/v1"
	if channel.BaseURL != e.up.URL+"/v1" {
		t.Fatal("probe must use the local upstream")
	}
	_, _, err = e.g.runProbe(ctx, channel, newProbeCall(ctx, channel), false)
	if !errors.Is(err, access.ErrNotEntitled) || e.calls("team") != 0 {
		t.Error("restricted test reached an upstream or lost the refusal")
	}
	_, status, reason, _ := e.g.sendProbeStep(ctx, channel, &probeChallenge{api: chatAPI, feature: "streaming", body: map[string]any{"messages": []any{map[string]any{"role": "user", "content": "test"}}}})
	if status != "denied" || reason != "subscription_restricted" || e.calls("team") != 0 {
		t.Errorf("restricted feature probe: %s %s", status, reason)
	}
}

func TestSubscriptionFeatureProbePreservesRefusal(t *testing.T) {
	e := newConsentEnv(t)
	e.account("team", "subscription_quota", "studio", 10)
	e.mustEnable("team", nil)
	e.g.channels.mu.Lock()
	c := e.g.channels.rows[0]
	e.g.channels.rows[0].plan.BaseURL = "https://api.stepfun.com/step_plan/v1"
	e.g.channels.mu.Unlock()
	if c.BaseURL != e.up.URL+"/v1" {
		t.Fatal("unexpected transport")
	}
	e.admin("POST", "/admin/api/channels/"+c.ID+"/feature-probes", map[string]any{
		"feature": "streaming", "protocol": "openai-chat", "revision": c.Revision,
	}, 403)
	if e.calls("team") != 0 {
		t.Error("restricted probe made an upstream request")
	}
}
