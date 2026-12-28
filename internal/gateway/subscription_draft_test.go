package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func TestSubscriptionDraftLeavesAPIAvailable(t *testing.T) {
	checkDraftIsolation(t, newConsentEnv(t))
}

func TestPostgresSubscriptionDraftLeavesAPIAvailable(t *testing.T) {
	checkDraftIsolation(t, newConsentEnvOn(t, postgresTestDSN(t)))
}

func stageDraft(e *consentEnv, id, name string) (int, []byte) {
	e.t.Helper()
	return doWaveBJSON(e.t, e.srv, http.MethodPost, "/admin/api/connections", consentAdmin, map[string]any{
		"id": id, "name": id, "base_url": e.up.URL + "/v1", "api_key": id, "proxy": "direct", "auto_sync": false,
		"prepare_subscription": true, "billing_mode": "subscription_quota", "default_groups": []string{},
		"deployments": []map[string]any{{"id": id + "-route", "name": id, "protocol": "openai-chat",
			"public_model": name, "upstream_model": "studio", "priority": 0, "enabled": false}},
	})
}

func checkDraftIsolation(t *testing.T, e *consentEnv) {
	e.account("metered", "paygo", "studio", 0)
	e.mustEnable("metered", nil)
	paid := func() {
		e.call(consentBob, "studio", "metered", http.StatusOK, 1)
		e.g.Bus.Wait()
	}
	paid()
	if status, raw := stageDraft(e, "draft", "studio"); status != http.StatusConflict || !strings.Contains(string(raw), "independent model name") {
		t.Fatalf("overlapping draft = %d %s", status, raw)
	}
	paid()
	for _, id := range []string{"draft", "second"} {
		if status, raw := stageDraft(e, id, "studio-pro"); status != http.StatusCreated {
			t.Fatalf("separate model = %d %s", status, raw)
		}
		paid()
		e.mustEnable(id, map[string]any{"prepare_subscription": true})
		paid()
		if e.lists(consentBob, "studio-pro") || e.calls(id) != 0 {
			t.Fatal("a pending account became usable or was probed")
		}
	}
	e.start()
	paid()
}

func TestPostgresSubscriptionDraftStaleGateway(t *testing.T) {
	e := newConsentEnvOn(t, postgresTestDSN(t))
	other := e.replica()
	e.account("metered", "paygo", "studio", 0)
	e.mustEnable("metered", nil)
	if status, _ := stageDraft(other, "draft", "studio"); status != http.StatusConflict {
		t.Fatalf("a stale gateway changed the model set, status %d", status)
	}
	e.call(consentBob, "studio", "metered", http.StatusOK, 1)
}
