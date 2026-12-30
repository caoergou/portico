package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/manifest"
)

// Calling the supplier spelling was a supported entry to the subscription.
// Changing what that spelling resolves to must not buy a different model.
func TestSubscriptionQualifiedSpendingAfterRename(t *testing.T) {
	for _, next := range []string{"fixed", "static"} {
		t.Run(next, func(t *testing.T) {
			e := newConsentEnv(t)
			e.g.setVisibilityCache(e.g.visibilityStore(), true, 1)
			e.account("team", "subscription_quota", "coding", 10)
			e.mustEnable("team", nil)
			e.account("paid", "paygo", "independent", 0)
			e.mustEnable("paid", nil)
			const asked = "team/coding"
			if model, supplier := e.g.resolveModelRef(asked); model != "coding" || supplier != "team" {
				t.Fatalf("missing qualified route: %q %q", model, supplier)
			}
			e.call(consentBob, asked, "team", http.StatusForbidden, 0)
			e.approve("team")
			e.call(consentBob, asked, "team", http.StatusOK, 1)
			e.revoke("team")
			e.call(consentBob, asked, "team", http.StatusForbidden, 0)
			body := e.conn("team")
			body["deployments"].([]any)[0].(map[string]any)["public_model"] = "other"
			e.admin(http.MethodPut, "/admin/api/connections/team", body, http.StatusOK)
			e.start()
			e.g.setVisibilityCache(e.g.visibilityStore(), true, 1)
			e.call(consentBob, "independent", "paid", http.StatusOK, 1)
			switch next {
			case "fixed":
				_, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: asked, PrimaryModel: "independent"}, e.g.defaultAuditActor())
				if err != nil {
					t.Fatal(err)
				}
				code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
					"model": asked, "messages": []map[string]string{{"role": "user", "content": "hi"}},
				})
				if code != http.StatusForbidden || e.calls("paid") != 1 || e.calls("team") != 1 {
					t.Errorf("renamed qualified route: HTTP %d, paid=%d (want only the independent call), subscription=%d", code, e.calls("paid"), e.calls("team"))
				}
			case "static":
				e.g.SetPlugins([]*manifest.Manifest{{
					ID: "model-team", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "team"},
					Models: []string{"coding", "other-static"}, Upstream: manifest.Upstream{Protocol: "mock"},
				}})
				p, err := e.g.Access.PrincipalFor("bob")
				if err != nil {
					t.Fatal(err)
				}
				if rows, err := e.g.candidates(p, "team/other-static", ProviderPrefs{}, ""); err != nil || len(rows) != 1 {
					t.Fatalf("lost independent static route: %d candidates, %v", len(rows), err)
				}
				if rows, err := e.g.candidates(p, asked, ProviderPrefs{}, ""); !errors.Is(err, access.ErrNotEntitled) || len(rows) != 0 {
					t.Errorf("former subscription became a static route: %d candidates, %v", len(rows), err)
				}
			}
			if e.lists(consentBob, asked) {
				t.Error("listed a replacement under the former subscription's qualified spelling")
			}
		})
	}
}

// Adding a static catalog can introduce a new spelling after a review. The
// old decision cannot authorize a name whose spending boundary was never saved.
func TestSubscriptionNestedQualifierAfterCatalogRefresh(t *testing.T) {
	e := newConsentEnv(t)
	e.g.setVisibilityCache(e.g.visibilityStore(), false, 1)
	e.account("team", "subscription_quota", "studio", 10)
	e.mustEnable("team", nil)
	slot, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: "team/use", PrimaryModel: "studio"}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	e.approve("team")
	catalog := func(names ...string) {
		e.g.SetPlugins([]*manifest.Manifest{{
			ID: "model-static", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "staticvendor"},
			Models: names, Upstream: manifest.Upstream{Protocol: "mock"},
		}})
	}
	catalog("studio", "managed/studio")
	const asked = "managed/managed/studio"
	if e.g.hiddenManagedQualifier("studio") != asked {
		t.Fatal("missing nested qualifier")
	}
	if e.lists(consentBob, asked) {
		t.Error("offered an unreviewed name after catalog refresh")
	}
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := e.g.candidates(p, asked, ProviderPrefs{}, ""); err == nil || len(rows) != 0 {
		t.Error("an unreviewed spelling could serve a subscription without preserving its spending decision")
	}
	// A reviewed fixed name is independent of the new direct spelling.
	e.call(consentBob, slot.Name, "team", http.StatusOK, 1)
	if !e.lists(consentBob, slot.Name) {
		t.Error("existing fixed name disappeared while its target was being reviewed")
	}
	checkPortal := func(direct, fixed bool) {
		t.Helper()
		status, raw := doWaveBJSON(t, e.srv, http.MethodGet, "/portal/api/models", consentBob, nil)
		var directory struct {
			Models []portalModelCard `json:"models"`
		}
		if status != 200 || json.Unmarshal(raw, &directory) != nil {
			t.Fatalf("model directory status %d", status)
		}
		hasDirect := slices.ContainsFunc(directory.Models, func(c portalModelCard) bool { return c.ID == asked })
		hasFixed := slices.ContainsFunc(directory.Models, func(c portalModelCard) bool {
			return c.ID == slot.Name && c.FixedName && c.Availability == "ready" && len(c.ClientProtocols) > 0
		})
		if hasDirect != direct || hasFixed != fixed {
			t.Errorf("portal direct %v, fixed %v, want %v, %v", hasDirect, hasFixed, direct, fixed)
		}
	}
	checkPortal(false, true)
	account, _ := e.g.findConnection("team")
	current, err := e.g.subscriptionConsent("team", account.subscriptionPlan())
	if err != nil {
		t.Fatal(err)
	}
	next := access.SubscriptionConsent{State: access.SubscriptionApproved, Plan: account.subscriptionPlan(), Revision: current.Revision}
	preview, err := e.g.reviewSubscription(t.Context(), account, current, &next, e.g.channels.snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(preview.Current, func(r subscriptionReader) bool { return r.ID == "bob" }) {
		t.Error("withdrawal omitted a member who can still call the fixed name")
	}
	e.approve("team")
	for i, show := range []bool{false, true, false} {
		e.g.setVisibilityCache(e.g.visibilityStore(), show, int64(i+2))
		checkPortal(true, true)
		if !e.lists(consentBob, asked) {
			t.Errorf("missing approved qualifier, show suppliers %v", show)
		}
		e.call(consentBob, asked, "team", http.StatusOK, 1)
		if show {
			if rows, err := e.g.candidates(p, "managed/studio", ProviderPrefs{}, ""); err == nil || len(rows) != 0 {
				t.Error("the old spelling is outside the reviewed subscription")
			}
		}
		if !e.lists(consentBob, slot.Name) {
			t.Errorf("fixed model not listed, show suppliers %v", show)
		}
		e.call(consentBob, slot.Name, "team", http.StatusOK, 1)
	}
	e.revoke("team")
	checkPortal(false, false)
	body := e.conn("team")
	body["deployments"].([]any)[0].(map[string]any)["public_model"] = "other"
	e.admin(http.MethodPut, "/admin/api/connections/team", body, http.StatusOK)
	catalog("studio", "managed/studio", asked, "unrelated")
	if rows, err := e.g.candidates(p, asked, ProviderPrefs{}, ""); err == nil || len(rows) != 0 || e.lists(consentBob, asked) {
		t.Error("stale qualified client could select a later static model")
	}
	if rows, err := e.g.candidates(p, "unrelated", ProviderPrefs{}, ""); err != nil || len(rows) != 1 {
		t.Error("independent model unavailable")
	}
}

func TestSubscriptionDedicatedEndpointCannotBeLabeledFree(t *testing.T) {
	e := newConsentEnv(t)
	e.admin("POST", "/admin/api/connections", map[string]any{
		"id": "test-plan", "name": "test-plan", "base_url": "https://tokenhub.tencentmaas.com/plan/v3", "api_key": "synthetic", "proxy": "direct",
		"auto_sync": false, "billing_mode": "free_pool", "default_groups": []string{},
		"deployments": []map[string]any{{"id": "plan-route", "name": "studio", "protocol": "openai-chat", "public_model": "studio", "upstream_model": "m", "enabled": false}},
	}, 201)
	e.mustEnable("test-plan", nil)
	if e.lists(consentBob, "studio") {
		t.Error("dedicated plan offered without approval")
	}
	if e.conn("test-plan")["subscription"] == nil {
		t.Error("administrator cannot see the dedicated endpoint restriction")
	}
	for _, ch := range e.g.channels.snapshot() {
		if ch.ConnectionID != "test-plan" {
			continue
		}
		if !restrictedEndpoint(ch) {
			t.Error("free label bypassed the supplier restriction")
		}
		ch.BaseURL = "https://tokenhub.tencentmaas.com/v1"
		if !restrictedEndpoint(ch) {
			t.Error("deployment path bypassed the supplier restriction")
		}
		ch.plan.BaseURL = ch.BaseURL
		if restrictedEndpoint(ch) {
			t.Error("ordinary API with a free grant was blocked")
		}
	}
}

func TestSubscriptionSupplierQualifierAfterCatalogRefresh(t *testing.T) {
	e := newConsentEnv(t)
	e.g.setVisibilityCache(e.g.visibilityStore(), true, 1)
	e.account("team", "subscription_quota", "coding", 10)
	e.mustEnable("team", nil)
	static := []*manifest.Manifest{{
		ID: "model-team", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "team"},
		Models: []string{"coding"}, Upstream: manifest.Upstream{Protocol: "mock"},
	}}
	e.g.SetPlugins(static)
	e.approve("team")
	e.g.SetPlugins(nil)
	const name = "team/coding"
	e.call(consentBob, name, "team", http.StatusForbidden, 0)
	e.call(consentBob, "coding", "team", http.StatusOK, 1)
	e.approve("team")
	e.call(consentBob, name, "team", http.StatusOK, 1)
	e.revoke("team")
	body := e.conn("team")
	body["deployments"].([]any)[0].(map[string]any)["public_model"] = "other"
	e.admin(http.MethodPut, "/admin/api/connections/team", body, http.StatusOK)
	e.g.SetPlugins(static)
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := e.g.candidates(p, name, ProviderPrefs{}, ""); !errors.Is(err, access.ErrNotEntitled) || len(rows) != 0 {
		t.Error("supplier name passed to an independent paid model")
	}
}

func TestSubscriptionFixedNameSharesAccountHealth(t *testing.T) {
	e := newConsentEnv(t)
	e.account("team", "subscription_quota", "studio", 10)
	e.mustEnable("team", nil)
	slot, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: "team/use", PrimaryModel: "studio"}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	e.approve("team")
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	routes := append(channelRoutes(e.g.channels.snapshot()), reachRoute{ID: "other-route", Account: "team", Model: "other", Enabled: true})
	check := func(state HealthState, want bool) {
		t.Helper()
		reach := newRouteReach(routes, map[string]DeploymentHealth{"other-route": {State: state}}, []modelSlot{slot})
		got := e.g.visibleSlotsAt(p, e.g.channelCapabilities(p), reach)
		if (len(got) == 1) != want {
			t.Errorf("fixed name available %t, want %t when sibling is %s", len(got) == 1, want, state)
		}
	}
	check(HealthCooldown, true)
	check(HealthCredentialPaused, false)
}

// Provider-qualified static models cannot claim the old managed spelling
// while providers are visible. Both forms still need the original entitlement.
func TestShownManagedRouteAfterStaticCollision(t *testing.T) {
	e := newConsentEnv(t)
	e.g.setVisibilityCache(e.g.visibilityStore(), true, 1)
	e.account("paid", "paygo", "studio", 10)
	e.mustEnable("paid", nil)
	e.g.SetPlugins([]*manifest.Manifest{{
		ID: "model-static", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "staticvendor"},
		Models: []string{"studio", "managed/studio"}, Upstream: manifest.Upstream{Protocol: "mock"},
	}})
	e.call(consentBob, "managed/studio", "paid", http.StatusOK, 1)
	e.call(consentBob, "managed/managed/studio", "paid", http.StatusOK, 1)
	e.g.setVisibilityCache(e.g.visibilityStore(), false, 2)
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	if _, known, _ := e.g.channelCandidates(p, "managed/studio", "managed/studio", false, e.g.channels.snapshot()); known {
		t.Fatal("hidden providers routed a static model to the paid deployment")
	}
}

// A static provider may actually be named "managed". The API cannot
// substitute a metered deployment for that provider's existing model.
func TestShownManagedRouteKeepsStaticProvider(t *testing.T) {
	e := newConsentEnv(t)
	e.g.setVisibilityCache(e.g.visibilityStore(), true, 1)
	e.account("paid", "paygo", "studio", 10)
	e.mustEnable("paid", nil)
	e.g.SetPlugins([]*manifest.Manifest{{
		ID: "model-managed", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "managed"},
		Models: []string{"studio", "managed/studio"}, Upstream: manifest.Upstream{Protocol: "mock"},
	}})
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := e.g.candidates(p, "managed/studio", ProviderPrefs{}, "")
	if err != nil || len(rows) != 1 || rows[0].m.ID != "model-managed" || rows[0].connectionID != "" {
		t.Fatalf("static model redirected to a managed deployment, candidates=%d, err=%v", len(rows), err)
	}
	e.call(consentBob, "managed/studio", "paid", http.StatusOK, 0)
	e.call(consentBob, "managed/managed/studio", "paid", http.StatusOK, 1)
}
