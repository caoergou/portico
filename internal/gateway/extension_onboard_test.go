package gateway

import (
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
)

func TestHostPresetAccountDraft(t *testing.T) {
	x := presetLab(t)
	o := x.stage("1.0.0", false)
	x.change("install", o, nil, 200)
	e := x.e
	e.g.hostPreset = func(item extension.Entry) (extension.HostPreset, bool) {
		spec, ok := item.HostPreset()
		spec.Plan, spec.Endpoint = "simulator/local", e.up.URL+"/v1"
		return spec, ok
	}
	const id = "north"
	selector := presetData{"id": presetAddress, "activation": 2}
	draft := presetData{
		"id": id, "name": id, "provider": "simulator", "proxy": "direct", "base_url": e.up.URL + "/v1", "api_key": id, "auto_sync": false,
		"prepare_subscription": true, "subscription_preset": selector, "billing_mode": "subscription_quota", "default_groups": []string{},
		"deployments": []presetData{{"id": "north-route", "name": id, "protocol": "openai-chat", "public_model": "studio", "upstream_model": "m", "enabled": false}},
	}
	const path = "/admin/api/connections"
	e.admin("POST", path, draft, 400)
	selector["activation"] = 1
	e.admin("POST", path, draft, 201)
	// A browser can close between creating the draft and enabling its
	// first deployment. The console rejects a preset without a scope.
	c, _ := e.g.findConnection(id)
	current, err := e.g.subscriptionConsent(id, c.subscriptionPlan())
	if err != nil || current.Plugin == nil || current.Plugin.ID != presetAddress {
		t.Fatalf("missing saved preset on draft: %v", err)
	}
	next := access.SubscriptionConsent{State: access.SubscriptionApproved, Plan: c.subscriptionPlan(), Revision: current.Revision}
	preview, err := e.g.reviewSubscription(t.Context(), c, current, &next, e.g.channels.snapshot())
	if err != nil || preview.CanApprove || preview.Binding != nil || preview.Plugin != nil || preview.Blocked != "" {
		t.Fatalf("draft with no targets: approve=%t scope=%t plugin=%t blocked=%q err=%v", preview.CanApprove, preview.Binding != nil, preview.Plugin != nil, preview.Blocked, err)
	}
	e.mustEnable(id, nil)
	read := func() map[string]any {
		sub := e.conn(id)["subscription"].(map[string]any)
		if sub["state"] != "none" || sub["provider_plugin"].(map[string]any)["id"] != presetAddress {
			t.Fatal("lost the requested plugin")
		}
		c, _ := e.g.findConnection(id)
		curr, err := e.g.subscriptionConsent(id, c.subscriptionPlan())
		if err != nil {
			t.Fatal(err)
		}
		next := access.SubscriptionConsent{State: access.SubscriptionApproved, Plan: c.subscriptionPlan(), Revision: curr.Revision}
		v, err := e.g.reviewSubscription(t.Context(), c, curr, &next, e.g.channels.snapshot())
		if err != nil || v.CanApprove || v.Blocked != "preset_unavailable" || v.Plugin == nil {
			t.Fatalf("silently dropped a plugin: approve=%v reason=%q err=%v", v.CanApprove, v.Blocked, err)
		}
		return presetData{"id": v.Plugin.ID, "activation": v.Plugin.Activation}
	}
	if read()["activation"] != int64(1) {
		t.Fatal("wrong activation")
	}
	e.admin("PUT", path+"/"+id, e.decision(id, e.reviewed(id)), 400)
	x.change("disable", o, nil, 200)
	x.change("enable", o, nil, 200)
	if read()["activation"] != int64(3) {
		t.Fatal("download still references an old activation")
	}
	standalone := e.g.agreements
	without := func(label string) {
		e.revoke(id)
		e.g.agreements = standalone
		code, _ := doWaveBJSON(e.t, e.srv, "PUT", path+"/"+id, consentAdmin, e.decision(id, e.reviewed(id)))
		if code != 400 {
			t.Errorf("%s: approved as a standalone connection after revocation, status %d", label, code)
		}
	}
	without("unapproved draft")
	x.agreement(o, 3)
	e.approve(id)
	e.call(consentBob, "studio", id, 200, 1)
	without("approved account")
}

func TestHostPresetAuditReceipt(t *testing.T) {
	x := presetLab(t)
	o := x.activate(t)
	c, _ := x.e.g.findConnection("primary")
	grant, err := x.e.g.subscriptionConsent(c.ID, c.subscriptionPlan())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, change := range auditSubscription(access.SubscriptionConsent{}, grant).List {
		seen[change.To] = true
	}
	for _, value := range []string{o.ID, o.Digest, o.Origin, o.Version} {
		if !seen[value] {
			t.Fatal("approval revision cannot identify the dispatched plugin artifact")
		}
	}
}
