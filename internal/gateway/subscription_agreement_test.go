package gateway

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/subscription"
)

func TestSubscriptionProofRequired(t *testing.T) {
	e := newConsentEnv(t)
	e.account("source", "subscription_quota", "studio", 10)
	e.mustEnable("source", nil)
	e.g.agreements = nil
	dir := t.TempDir()
	t.Setenv("TOLLARCH_SUBSCRIPTION_DIR", dir)
	conn := e.conn("source")
	binding := conn["subscription"].(map[string]any)["subscription_id"].(string)
	approved := func(want int) {
		t.Helper()
		e.admin("PUT", "/admin/api/connections/source", e.decision("source", e.reviewed("source")), want)
	}
	approved(400)
	fee := int64(12340000)
	a := subscription.Agreement{Schema: 1, Scope: subscription.Scope{Binding: binding, Targets: []subscription.Destination{{Endpoint: e.up.URL + "/v1", Protocol: "openai-chat", Upstream: "m"}}}, Terms: subscription.Terms{Product: "Studio", Region: "Local", TermsURL: "https://example.org/terms", Reviewed: "2026-01-01", Expires: time.Now().Add(time.Hour), Use: subscription.ServiceAPI, Overage: "provider_stop", Purchase: "off", Prepaid: "off", Fee: &subscription.Fee{Currency: "USD", Micros: &fee, Period: "month"}}}
	path := filepath.Join(dir, binding+".json")
	write := func() {
		t.Helper()
		raw, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		field  *string
		change string
	}{{&a.Purchase, "on"}, {&a.Prepaid, "on"}, {&a.Overage, "bill"}, {&a.Use, "personal"}, {&a.Binding, "different"}, {&a.Targets[0].Upstream, "other"}} {
		prev := *tc.field
		*tc.field = tc.change
		write()
		approved(400)
		*tc.field = prev
	}
	write()
	previous := e.decision("source", e.reviewed("source"))
	a.Region = "Another"
	write()
	e.admin("PUT", "/admin/api/connections/source", previous, 409)
	if len(e.decisions(access.SubscriptionApproved)) != 0 || e.calls("source") != 0 {
		t.Fatal("a denied decision wrote an approval or sent a request")
	}
	approved(200)
	e.call(consentBob, "studio", "source", 200, 1)
	e.g.Bus.Wait()
	sub := e.conn("source")["subscription"].(map[string]any)
	if sub["plan_fee"] == nil || sub["plan_fee"].(map[string]any)["micros"] != float64(fee) || *mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0].Microdollars != 0 {
		t.Fatal("separate contract fee missing or charged on request")
	}
	a.Prepaid = "on"
	write()
	if e.conn("source")["subscription"].(map[string]any)["attention"] != subscription.ExtraCost {
		t.Error("admin saw a ready source after a change to paid overflow")
	}
	if e.lists(consentBob, "studio") {
		t.Error("stale supplier stop advertised")
	}
	e.call(consentBob, "studio", "source", 403, 0)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	e.call(consentAdmin, "studio", "source", 403, 0)
	e.revoke("source")
	a.Prepaid = "off"
	a.Product = "Another plan"
	write()
	e.approve("source")
	if e.conn("source")["subscription"].(map[string]any)["subscription_id"] == sub["subscription_id"] {
		t.Fatal("same credential assigned a replacement plan to the original subscription")
	}
	before := len(e.decisions(access.SubscriptionApproved))
	e.mustEnable("source", map[string]any{"api_key": "replacement"})
	rebound := e.conn("source")["subscription"].(map[string]any)
	if rebound["subscription_id"] == binding || rebound["state"] != access.SubscriptionNone || rebound["plan_fee"] != nil || rebound["agreement_ref"] != nil || rebound["provider_authorized"] == true {
		t.Error("a replacement credential inherited the previous contract")
	}
	if before != 2 || len(e.decisions(access.SubscriptionApproved)) != before {
		t.Error("lost approval history on replacement")
	}
	e.call(consentBob, "studio", "source", 403, 0)
}

func TestSubscriptionMemberOnlyAgreementBlocksMixedModel(t *testing.T) {
	e := newConsentEnv(t)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("reader%d", i)
		e.cfg.Users[id] = config.User{Name: id, Groups: []string{"eng"}}
	}
	e.start()
	e.account("source", "subscription_quota", "studio", 10)
	e.mustEnable("source", nil)
	e.g.agreements = nil
	t.Setenv("TOLLARCH_SUBSCRIPTION_DIR", t.TempDir())
	binding := e.conn("source")["subscription"].(map[string]any)["subscription_id"].(string)
	raw, _ := json.Marshal(subscription.Agreement{Schema: 1, Scope: subscription.Scope{Binding: binding, Targets: []subscription.Destination{{Endpoint: e.up.URL + "/v1", Protocol: "openai-chat", Upstream: "m"}}}, Terms: subscription.Terms{Product: "Studio", Region: "local", TermsURL: "https://example.org/terms", Reviewed: "2026-01-01", Expires: time.Now().Add(time.Hour), Use: subscription.MemberAPI, Overage: "provider_stop", Purchase: "off", Prepaid: "off"}})
	if err := os.WriteFile(filepath.Join(os.Getenv("TOLLARCH_SUBSCRIPTION_DIR"), binding+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	e.approve("source")
	e.call(consentBob, "studio", "source", 200, 1)
	id, key := e.serviceKey()
	mixed := func() {
		t.Helper()
		readers, err := e.g.currentCallers(t.Context(), map[string]string{})
		if err != nil || len(readers) != 9 {
			t.Fatalf("expected eight people and one service, got %d", len(readers))
		}
		if e.conn("source")["subscription"].(map[string]any)["attention"] != subscription.AutomationConflict {
			t.Error("missing service account warning")
		}
		policy := e.admin("GET", "/admin/api/model-access/studio", nil, 200)
		var grants struct {
			Stops []string `json:"subscription_stop_groups"`
		}
		if err := json.Unmarshal(policy, &grants); err != nil || len(grants.Stops) != 1 || grants.Stops[0] != "eng" {
			t.Errorf("missing effect before granting group access: %s", policy)
		}
		next := e.reviewed("source")
		if next["automation"] != true {
			t.Fatal("build account missing")
		}
		e.admin("PUT", "/admin/api/connections/source", e.decision("source", next), 400)
		for _, actor := range []string{consentAdmin, consentBob, key} {
			e.call(actor, "studio", "source", 403, 0)
			if e.lists(actor, "studio") {
				t.Error("incompatible model listed")
			}
		}
	}
	mixed()
	accounts, err := e.g.Access.ServiceAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a := accounts[0]
	_, err = e.g.Access.TransferServiceAccount(t.Context(), id, access.ServiceAccountChange{Revision: &a.Revision, Owner: "bob"}, access.AuditEvent{RequestID: "update", Actor: "admin", AuthMethod: "api_key", Action: "service_account.update"})
	if err != nil {
		t.Fatal(err)
	}
	mixed()
	e.revoke("source")
}

func TestSubscriptionFixedNameImpactBeforeAnyEdit(t *testing.T) {
	e := newConsentEnv(t)
	e.account("private-source", "subscription_quota", "studio", 10)
	e.mustEnable("private-source", nil)
	e.approve("private-source")
	e.account("paid", "paygo", "api", 5)
	e.mustEnable("paid", nil)
	var list struct {
		Models []string `json:"subscription_models"`
	}
	e.admin("GET", adminSlotsPath, nil, 403) // The admin API key cannot read console-only metadata.
	w := httptest.NewRecorder()
	e.g.handleAdminSlots(w, httptest.NewRequest("GET", adminSlotsPath, nil))
	raw := w.Body.Bytes()
	if err := json.Unmarshal(raw, &list); err != nil || len(list.Models) != 1 || list.Models[0] != "studio" {
		t.Fatalf("expected only the subscription model before creating a fixed name, got %v", list.Models)
	}
}

func TestSubscriptionPreviewChecksEachAgreementOncePerRoute(t *testing.T) {
	e := newConsentEnv(t)
	e.account("team", "subscription_quota", "studio", 10)
	e.mustEnable("team", nil)
	e.serviceKey()
	e.approve("team")
	checks := 0
	e.g.agreements = func(scope subscription.Scope, terms string) subscription.Agreement {
		checks++
		return simulatedAgreement(scope, terms)
	}
	e.reviewed("team")
	if checks != 2 {
		t.Errorf("expected one current and one proposed agreement read, got %d", checks)
	}
}

func TestSubscriptionPlanPathOverride(t *testing.T) {
	const endpoint = "https://tokenhub.tencentmaas.com/plan/v3"
	for _, mode := range []string{"free_pool", "subscription_quota"} {
		t.Run(mode, func(t *testing.T) {
			e := newConsentEnv(t)
			e.admin("POST", "/admin/api/connections", map[string]any{
				"id": "plan", "name": "plan", "base_url": "https://tokenhub.tencentmaas.com/v1", "api_key": "synthetic", "proxy": "direct",
				"auto_sync": false, "billing_mode": mode, "default_groups": []string{},
				"deployments": []map[string]any{{"id": "plan-route", "name": "studio", "protocol": "openai-chat", "public_model": "studio", "upstream_model": "m", "base_path": "/plan/v3", "enabled": false}},
			}, 201)
			e.mustEnable("plan", nil)
			v, ok := e.conn("plan")["subscription"].(map[string]any)
			terms := subscriptionTermsURL(access.SubscriptionPlan{BaseURL: endpoint})
			if !ok || terms == "" || v["terms_url"] != terms {
				t.Error("admin cannot see the registered plan terms")
			}
			if mode == "free_pool" {
				if v["restricted"] == nil || e.lists(consentBob, "studio") {
					t.Error("dedicated endpoint not marked restricted")
				}
				return
			}
			e.g.agreements = func(scope subscription.Scope, _ string) subscription.Agreement {
				return simulatedAgreement(scope, "https://example.org/other")
			}
			e.admin("PUT", "/admin/api/connections/plan", e.decision("plan", e.reviewed("plan")), 400)
			e.g.agreements = func(scope subscription.Scope, _ string) subscription.Agreement {
				return simulatedAgreement(scope, terms)
			}
			e.approve("plan")
		})
	}
}
