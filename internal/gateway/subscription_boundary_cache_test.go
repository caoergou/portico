package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caoergou/tollarch/internal/pricing"
)

func TestSubscriptionGateDoesNotPoisonAliasOnCorruptSibling(t *testing.T) {
	e := setup(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	fallback := Channel{
		ID:            "fallback-dep",
		Name:          "Fallback",
		Protocol:      string(chatAPI),
		BaseURL:       upstream.URL + "/v1",
		PublicModel:   "fallback-model",
		UpstreamModel: "fb-up",
		Enabled:       true,
	}
	primary := Channel{
		ID:            "primary-dep",
		Name:          "Primary",
		Protocol:      string(chatAPI),
		BaseURL:       upstream.URL + "/v1",
		PublicModel:   "primary-model",
		UpstreamModel: "pr-up",
		Enabled:       true,
	}
	for _, ch := range []Channel{fallback, primary} {
		if status, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); status != http.StatusCreated {
			t.Fatalf("create channel %s: %d %s", ch.ID, status, raw)
		}
	}

	// Corrupt only the fallback model's subscription_only boundary row.
	if _, err := e.g.Access.SQLiteStore().DB().Exec(
		`INSERT INTO quota_settings(kind, target, revision, value) VALUES ('subscription_only', 'fallback-model', 1, '{bad')`,
	); err != nil {
		t.Fatalf("insert corrupt boundary: %v", err)
	}

	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatalf("PrincipalFor(bob): %v", err)
	}
	// Put fallback BEFORE primary to reproduce alias error poisoning on asked="team/coding".
	rows := e.g.channels.snapshot()
	var ordered []Channel
	for _, want := range []string{"fallback-model", "primary-model"} {
		for _, ch := range rows {
			if ch.PublicModel == want {
				ordered = append(ordered, ch)
			}
		}
	}
	if len(ordered) != 2 {
		t.Fatalf("expected 2 channels, got %d", len(ordered))
	}

	visible := e.g.memberSubscriptionRoutes(p, ordered, "team/coding")
	if len(visible) != 1 || visible[0].PublicModel != "primary-model" {
		t.Fatalf("healthy primary-model poisoned by corrupt fallback sibling: visible=%+v", visible)
	}

	// A free_pool route sharing a corrupt subscription_only row remains visible.
	freeCh := Channel{
		ID:            "free-dep",
		Name:          "Free",
		Protocol:      string(chatAPI),
		BaseURL:       upstream.URL + "/v1",
		PublicModel:   "fallback-model",
		UpstreamModel: "fb-up",
		Enabled:       true,
	}
	freeCh.billingPolicy.Mode = pricing.BillingFreePool
	if allowed, err := e.g.subscriptionGate(p, "team/coding")(freeCh); err != nil || !allowed {
		t.Fatalf("free_pool route blocked by corrupt boundary: allowed=%v err=%v", allowed, err)
	}
}
