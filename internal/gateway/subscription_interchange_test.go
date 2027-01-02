package gateway

import (
	"net/http"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/subscription"
)

func TestSubscriptionInterchange(t *testing.T) {
	e, dir := verifiedSubscriptions(t)
	add := func(id string) string {
		e.account(id, "subscription_quota", "studio", 20)
		e.mustEnable(id, nil)
		return recordInstance(t, e, dir, id, id)
	}
	add("alpha")
	second := add("beta")
	old := e.decision("beta", e.reviewed("beta"))
	e.approve("alpha")
	if status, _ := doWaveBJSON(t, e.srv, http.MethodPut, "/admin/api/connections/beta", consentAdmin, old); status != 409 {
		t.Errorf("old single-account preview approved after a peer arrived: %d", status)
		if status == 200 {
			e.revoke("beta")
		}
	}
	for _, tt := range []struct {
		name   string
		change func(*subscription.Agreement)
	}{
		{"region", func(a *subscription.Agreement) { a.Region = "Elsewhere" }},
		{"organization", func(a *subscription.Agreement) { a.Instance.Organization = "other" }},
		{"issuer", func(a *subscription.Agreement) { a.Instance.Issuer = "other" }},
		{"no identity", func(a *subscription.Agreement) { a.Instance = nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			recordInstance(t, e, dir, "beta", "beta")
			editTestAgreement(t, dir, second, tt.change)
			body := e.decision("beta", e.reviewed("beta"))
			code, _ := doWaveBJSON(t, e.srv, http.MethodPut, "/admin/api/connections/beta", consentAdmin, body)
			if code != 400 {
				t.Errorf("unexpected approval result for incompatible %s: %d", tt.name, code)
				if code == 200 {
					e.revoke("beta")
				}
			}
		})
	}
	recordInstance(t, e, dir, "beta", "beta")
	e.approve("beta")
}

func TestSubscriptionImpactOfSecondAccount(t *testing.T) {
	e, dir := verifiedSubscriptions(t)
	for _, id := range []string{"alpha", "beta"} {
		e.account(id, "subscription_quota", "studio", 20)
		e.mustEnable(id, nil)
		recordInstance(t, e, dir, id, id)
	}
	e.approve("alpha")
	c, _ := e.g.findConnection("beta")
	current, err := e.g.subscriptionConsent(c.ID, c.subscriptionPlan())
	if err != nil {
		t.Fatal(err)
	}
	binding := subscriptionID(c.ID, c.subscriptionPlan())
	read := func() subscriptionPreview {
		t.Helper()
		next := access.SubscriptionConsent{State: access.SubscriptionApproved, Plan: c.subscriptionPlan(), Revision: current.Revision}
		v, err := e.g.reviewSubscription(t.Context(), c, current, &next, e.g.channels.snapshot())
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	check := func(accounts, limits int) {
		t.Helper()
		v := read()
		if !v.CanApprove || len(v.Routing) != 1 {
			t.Fatalf("approval unavailable: %q", v.Blocked)
		}
		r := v.Routing[0]
		if r.Model != "studio" || r.Before != 1 || r.After != accounts || r.LimitsBefore == nil || *r.LimitsBefore != 1 || r.LimitsAfter == nil || *r.LimitsAfter != limits {
			t.Fatalf("unexpected summary %+v", r)
		}
	}
	check(2, 1)
	editTestAgreement(t, dir, binding, func(a *subscription.Agreement) { a.Instance.Allowances = []string{"independent"} })
	check(2, 2)
	editTestAgreement(t, dir, binding, func(a *subscription.Agreement) { a.Instance.Account = "private-alpha" })
	check(1, 2)
	editTestAgreement(t, dir, binding, func(a *subscription.Agreement) { a.Instance.Allowances = nil })
	if row := read().Routing[0]; row.LimitsAfter != nil {
		t.Fatal("unknown resources counted")
	}
	for _, change := range []func(*subscription.Agreement){
		func(a *subscription.Agreement) { a.SharedRouting.Authorized = false },
		func(a *subscription.Agreement) { a.SharedRouting.DataPolicy = "different" },
		func(a *subscription.Agreement) { a.SharedRouting = nil },
	} {
		recordInstance(t, e, dir, c.ID, "beta")
		editTestAgreement(t, dir, binding, change)
		v := read()
		if v.CanApprove || v.Blocked != "incompatible_accounts" || len(v.Routing) != 0 {
			t.Fatalf("ignored different data handling: %q", v.Blocked)
		}
	}
}

func TestSubscriptionInterchangeWhileRouteIsEdited(t *testing.T) {
	e, dir := verifiedSubscriptions(t)
	for _, id := range []string{"alpha", "beta"} {
		e.account(id, "subscription_quota", "studio", 20)
		e.mustEnable(id, nil)
		binding := recordInstance(t, e, dir, id, id)
		if id == "beta" {
			editTestAgreement(t, dir, binding, func(a *subscription.Agreement) { a.Instance.Organization = "another" })
		}
	}
	e.approve("alpha")
	rename := func(to string) {
		body := e.conn("alpha")
		body["deployments"].([]any)[0].(map[string]any)["upstream_model"] = to
		e.admin("PUT", "/admin/api/connections/alpha", body, 200)
	}
	rename("changed")
	attempt := e.decision("beta", e.reviewed("beta"))
	code, _ := doWaveBJSON(t, e.srv, http.MethodPut, "/admin/api/connections/beta", consentAdmin, attempt)
	if code != 400 {
		t.Errorf("lost scope reserved by active consent after editing the live target: %d", code)
	}
	rename("m")
	if state, _ := e.consent("beta"); state == access.SubscriptionApproved {
		t.Error("restoring a target brought incompatible accounts together")
	}
	e.revoke("alpha")
	e.approve("beta")
}

func TestSubscriptionOneShareAcrossListeners(t *testing.T) {
	proof := access.SubscriptionConsent{RoutingRef: "verified", Attribution: &subscription.Attribution{Account: "one", Project: "team", Subscription: "plan"}}
	left := Channel{ID: "one", ConnectionID: "first", BaseURL: "https://example.org:9443/v1", UpstreamModel: "m", Protocol: "openai-chat"}
	right := left
	right.BaseURL = "https://example.org:8443/v1"
	a, b := subscriptionRouteFor(left, proof), subscriptionRouteFor(right, proof)
	if a.account != b.account || a.history == b.history {
		t.Error("approved listeners must share one turn but keep their histories separate")
	}
}

func TestSubscriptionInterchangeConflictingDecisions(t *testing.T) {
	e := newConsentEnv(t)
	for _, id := range []string{"alpha", "beta"} {
		e.account(id, "subscription_quota", "studio", 10)
		e.mustEnable(id, nil)
		e.approve(id)
	}
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	model := func() changePreview { return controlFor(t, e, "model", "studio") }
	routes := func() int { return len(e.g.memberSubscriptionRoutes(p, e.g.channels.snapshot(), "studio")) }
	if routes() != 2 || model().Models[0].Available != 2 {
		t.Fatal("bad fixture")
	}
	// Deliberately remove the permission to combine B with A. Both
	// single-account approvals are otherwise independently readable.
	e.exec(`UPDATE quota_settings SET value=json_remove(value,'$.routing_ref') WHERE kind='connection' AND target='beta'`)
	if c, err := e.g.candidatesForVisibility(p, "studio", ProviderPrefs{}, "", false); err == nil || len(c) != 0 {
		t.Fatal("accepted inconsistent approvals")
	}
	if n := routes(); n != 0 {
		t.Errorf("member saw %d routes that dispatch refuses", n)
	}
	preview := model()
	if preview.Models[0].Available != 0 {
		t.Error("conflicting sources counted as available")
	}
	pauseAccount := controlFor(t, e, "account", "alpha")
	if dest := pauseAccount.Models[0].Restoring; len(dest) != 1 || dest[0] != "beta" {
		t.Errorf("omitted an account indirectly restored by a pause: %v", dest)
	}
	controlRequest(e, http.MethodPut, preview.change(), 200)
	if resume := model(); resume.CanResume || resume.Models[0].After != 0 {
		t.Error("resume advertised unusable accounts")
	}
}

func TestSubscriptionInterchangeResumeCannotBreakOtherModels(t *testing.T) {
	e := newConsentEnv(t)
	e.account("paid", "paygo", "studio", 30)
	e.mustEnable("paid", nil)
	e.account("alpha", "subscription_quota", "studio", 10)
	body := e.conn("alpha")
	rows := body["deployments"].([]any)
	rows[0].(map[string]any)["enabled"] = true
	body["deployments"] = append(rows, map[string]any{"id": "alpha-extra", "name": "extra", "protocol": "openai-chat", "public_model": "extra", "upstream_model": "more", "enabled": false, "priority": 10})
	e.admin(http.MethodPut, "/admin/api/connections/alpha", body, 200)
	body = e.conn("alpha")
	for _, d := range body["deployments"].([]any) {
		d.(map[string]any)["enabled"] = true
	}
	e.admin(http.MethodPut, "/admin/api/connections/alpha", body, 200)
	e.approve("alpha")
	e.account("beta", "subscription_quota", "studio", 10)
	e.mustEnable("beta", nil)
	e.approve("beta")
	e.exec(`UPDATE quota_settings SET value=json_remove(value,'$.routing_ref') WHERE kind='connection' AND target='beta'`)
	stop := controlFor(t, e, "account", "alpha")
	controlRequest(e, http.MethodPut, stop.change(), 200)
	resume := controlFor(t, e, "account", "alpha")
	if len(resume.Models) != 2 || !resume.Paused {
		t.Fatal("bad fixture")
	}
	for _, model := range resume.Models {
		if model.Model == "studio" && (!model.Incompatible || len(model.Independent) > 0) {
			t.Error("advertised an independent paid route that a conflict would also block")
		}
	}
	if resume.CanResume {
		t.Error("a healthy second model permitted a conflicting resume")
	}
	controlRequest(e, http.MethodPut, resume.change(), http.StatusConflict)
}
