package gateway

import (
	"net/http"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSubscriptionFeeBoundarySurvivesConfigurationChanges(t *testing.T) {
	for _, action := range []string{"reprioritize", "renameModelAfterRevoking", "removeFromStore"} {
		t.Run(action, func(t *testing.T) {
			e := newConsentEnv(t)
			e.account("s17", "subscription_quota", "studio", 10)
			e.mustEnable("s17", nil)
			e.approve("s17")
			e.account("p", "paygo", "studio", 0)
			e.mustEnable("p", nil)
			e.call(consentBob, "studio", "s17", http.StatusOK, 1)
			if e.calls("p") != 0 {
				t.Fatal("unexpected paid call before change")
			}
			switch action {
			case "reprioritize":
				body := e.conn("p")
				body["deployments"].([]any)[0].(map[string]any)["priority"] = 20
				code, _ := doWaveBJSON(t, e.srv, http.MethodPut, "/admin/api/connections/p", consentAdmin, body)
				if code != 200 {
					t.Fatalf("%s edit failed: %d", action, code)
				}
			case "renameModelAfterRevoking":
				e.revoke("s17")
				e.call(consentBob, "studio", "p", http.StatusForbidden, 0)
				body := e.conn("s17")
				body["deployments"].([]any)[0].(map[string]any)["public_model"] = "different"
				code, _ := doWaveBJSON(t, e.srv, http.MethodPut, "/admin/api/connections/s17", consentAdmin, body)
				if code != 200 {
					t.Fatalf("%s edit failed: %d", action, code)
				}
			case "removeFromStore":
				e.revoke("s17")
				e.call(consentBob, "studio", "p", http.StatusForbidden, 0)
				var remaining []Connection
				for _, c := range e.g.listConnections() {
					if c.ID != "s17" {
						remaining = append(remaining, c)
					}
				}
				if len(remaining) != 1 {
					t.Fatal("expected one account left")
				}
				e.g.channels.mu.Lock()
				ev := access.AuditEvent{RequestID: "local-r", Actor: "admin", AuthMethod: "api_key", Action: "connection.update"}
				err := e.g.commitRoutingWithAudit(remaining, e.g.channels.proxies, &ev)
				e.g.channels.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				e.start()
			}
			if action == "reprioritize" {
				e.call(consentBob, "studio", "s17", 200, 1)
			} else {
				e.call(consentBob, "studio", "p", http.StatusForbidden, 0)
				if e.lists(consentBob, "studio") {
					t.Fatal("listed a paid replacement")
				}
			}
			if e.calls("p") != 0 {
				t.Fatal("unapproved spend after edit")
			}
			e.account("independent", "paygo", "other", 20)
			e.mustEnable("independent", nil)
			e.call(consentBob, "other", "independent", 200, 1)
		})
	}
}

func TestSubscriptionFixedNameCannotMoveToPaid(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "studio", 0)
	e.mustEnable("plan", nil)
	e.account("paid", "paygo", "other", 0)
	e.mustEnable("paid", nil)
	slot, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: "team/use", PrimaryModel: "studio"}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	e.approve("plan")
	e.call(consentBob, slot.Name, "plan", 200, 1)
	slot.PrimaryModel = "other"
	if _, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.call(consentBob, slot.Name, "paid", http.StatusForbidden, 0)
	e.call(consentBob, "other", "paid", 200, 1)
}

func TestSubscriptionEarlierPaidDecisionCannotOverrideNewPlan(t *testing.T) {
	e := newConsentEnv(t)
	e.account("old", "subscription_quota", "studio", 0)
	e.mustEnable("old", nil)
	e.approve("old")
	e.revoke("old")
	e.mustEnable("old", map[string]any{"billing_mode": "paygo"})
	e.call(consentBob, "studio", "old", 200, 1)
	e.account("current", "subscription_quota", "studio", 10)
	e.mustEnable("current", nil)
	e.approve("current")
	e.call(consentBob, "studio", "current", 200, 1)
	body := e.conn("old")
	body["deployments"].([]any)[0].(map[string]any)["priority"] = 20
	e.admin("PUT", "/admin/api/connections/old", body, 200)
	e.call(consentBob, "studio", "current", 200, 1)
	if e.calls("old") != 1 {
		t.Fatalf("old paid decision reused after a new subscription was approved: %d", e.calls("old"))
	}
}

func TestSubscriptionPathAndCredentialMustMatch(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "studio", 0)
	e.mustEnable("plan", nil)
	e.approve("plan")
	body := e.conn("plan")
	body["deployments"].([]any)[0].(map[string]any)["base_path"] = "/different"
	e.admin("PUT", "/admin/api/connections/plan", body, 200)
	e.call(consentBob, "studio", "plan", http.StatusForbidden, 0)
	e.approve("plan")
	e.call(consentBob, "studio", "plan", 200, 1)

	// A mutable environment variable cannot identify a specific plan.
	t.Setenv("TOLLARCH_CHANNEL_KEY_LOCAL", "fixture")
	e.admin("POST", "/admin/api/connections", map[string]any{
		"id": "external", "name": "external", "base_url": e.up.URL + "/v1", "credential_env": "TOLLARCH_CHANNEL_KEY_LOCAL",
		"proxy": "direct", "auto_sync": false, "billing_mode": "subscription_quota",
		"deployments": []map[string]any{{"id": "external-route", "name": "external", "protocol": "openai-chat", "public_model": "external-model", "upstream_model": "m", "enabled": false}},
	}, 201)
	e.mustEnable("external", nil)
	e.admin("PUT", "/admin/api/connections/external", e.decision("external", e.reviewed("external")), 400)
	e.call(consentBob, "external-model", "fixture", http.StatusForbidden, 0)
}

func TestSubscriptionFixedFallbackProtectsFreePrimary(t *testing.T) {
	e := newConsentEnv(t)
	for _, item := range []struct{ name, mode string }{{"free", "free_pool"}, {"plan", "subscription_quota"}, {"paid", "paygo"}} {
		e.account(item.name, item.mode, item.name+"-m", 0)
		e.mustEnable(item.name, nil)
	}
	slot, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: "team/use", PrimaryModel: "free-m", FallbackModels: []string{"plan-m"}}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	e.onCall["free"] = func() bool { return true }
	e.approve("plan")
	e.call(consentBob, slot.Name, "plan", 200, 1)
	slot.PrimaryModel = "paid-m"
	slot.FallbackModels = nil
	if _, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.call(consentBob, slot.Name, "paid", http.StatusForbidden, 0)
	e.call(consentBob, "paid-m", "paid", 200, 1)
}

func TestPostgresSubscriptionFreeModeChangeBeforeSend(t *testing.T) {
	e := newConsentEnvOn(t, postgresTestDSN(t))
	e.account("plan", "subscription_quota", "studio", 5)
	e.mustEnable("plan", nil)
	e.approve("plan")
	e.account("free", "free_pool", "studio", 10)
	e.mustEnable("free", nil)
	stale := e.replica()
	e.mustEnable("free", map[string]any{"billing_mode": "paygo"})
	doWaveBJSON(t, stale.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{"model": "studio", "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	if e.calls("free") != 0 {
		t.Fatal("a free candidate changed to paid before dispatch")
	}
}

func TestPostgresSubscriptionUnrelatedStaleSave(t *testing.T) {
	e := newConsentEnvOn(t, postgresTestDSN(t))
	e.account("plan", "subscription_quota", "studio", 5)
	e.mustEnable("plan", nil)
	e.approve("plan")
	e.account("other", "paygo", "other-m", 0)
	stale := e.replica()
	e.mustEnable("plan", map[string]any{"api_key": "replacement"})
	if code, _ := stale.enable("other", nil); code != http.StatusConflict {
		t.Errorf("stale save: %d", code)
	}
	e.start()
	e.call(consentBob, "studio", "plan", http.StatusForbidden, 0)
	e.approve("plan")
	e.call(consentBob, "studio", "replacement", 200, 1)
}

func TestSubscriptionRemovalKeepsOnlyTheReviewedPaidRoutes(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "fixed"}[fixed], func(t *testing.T) {
			e := newConsentEnv(t)
			primary, asked := "studio", "studio"
			if fixed {
				primary, asked = "independent", "team/studio"
			}
			e.account("first", "paygo", primary, 30)
			e.mustEnable("first", nil)
			e.account("plan", "subscription_quota", "studio", 20)
			e.mustEnable("plan", nil)
			if fixed {
				if _, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: asked, PrimaryModel: primary, FallbackModels: []string{"studio"}}, e.g.defaultAuditActor()); err != nil {
					t.Fatal(err)
				}
			}
			e.approve("plan")
			e.account("backup", "paygo", "studio", 10)
			e.mustEnable("backup", nil)
			e.call(consentBob, asked, "first", 200, 1)
			e.revoke("plan")
			body := e.conn("plan")
			body["deployments"].([]any)[0].(map[string]any)["public_model"] = "renamed"
			e.admin("PUT", "/admin/api/connections/plan", body, 200)
			e.start()
			e.call(consentBob, asked, "first", 200, 1)
			e.onCall["first"] = func() bool { return true }
			code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
				"model": asked, "messages": []map[string]string{{"role": "user", "content": "hi"}},
			})
			if e.calls("backup") != 0 || e.calls("plan") != 0 || e.calls("first") != 3 || code == http.StatusOK {
				t.Fatalf("paid fallback after removal: HTTP %d, first=%d, plan=%d, backup=%d", code, e.calls("first"), e.calls("plan"), e.calls("backup"))
			}
			if fixed {
				slot, _ := e.g.lookupSlot(asked)
				slot.PrimaryModel = "other"
				slot.FallbackModels = nil
				e.account("other", "paygo", "other", 0)
				e.mustEnable("other", nil)
				if _, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
					t.Fatal(err)
				}
				e.call(consentBob, asked, "other", http.StatusForbidden, 0)
				e.call(consentBob, "other", "other", 200, 1)
			}
		})
	}
}

func TestSubscriptionDeletedSlotCannotBecomePaidQualifier(t *testing.T) {
	e := newConsentEnv(t)
	e.g.setVisibilityCache(e.g.configRepo(), true, 1)
	e.account("plan", "subscription_quota", "studio", 10)
	e.mustEnable("plan", nil)
	slot, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: "team/coding", PrimaryModel: "studio"}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	e.approve("plan")
	e.call(consentBob, slot.Name, "plan", 200, 1)
	e.revoke("plan")
	slot.PrimaryModel = ""
	if _, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.account("team", "paygo", "coding", 0)
	e.mustEnable("team", nil)
	if model, supplier := e.g.resolveModelRef(slot.Name); model != "coding" || supplier != "team" {
		t.Fatalf("qualified route missing: %s %s", model, supplier)
	}
	e.call(consentBob, "coding", "team", 200, 1)
	e.call(consentBob, slot.Name, "team", 403, 0)
}
