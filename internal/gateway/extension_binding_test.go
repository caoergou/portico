package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
	"github.com/caoergou/tollarch/internal/subscription"
)

func (x *presetFixture) agreement(o extension.Offer, activation int64) {
	// Tests supply the verified organization contract. No test ever contacts
	// the named provider. The ordinary consent environment uses a loopback server.
	x.e.g.agreements = func(scope subscription.Scope, _ string) subscription.Agreement {
		a := simulatedAgreement(scope, o.Terms)
		a.Product = o.Product
		a.Region = o.Regions[0]
		a.Instance.Issuer = o.Vendor
		fields, _ := json.Marshal(presetData{"provider_plugin": presetData{"id": o.ID, "origin": o.Origin, "digest": o.Digest, "version": o.Version, "activation": activation}})
		if err := json.Unmarshal(fields, &a); err != nil {
			panic(err)
		}
		return a
	}
}

func TestHostPresetRejectsWrongTarget(t *testing.T) {
	x := presetLab(t)
	o := x.stage("1.0.0", false)
	x.change("install", o, nil, 200)
	e := x.e
	e.account("primary", "subscription_quota", "studio", 10)
	e.mustEnable("primary", nil)
	x.agreement(o, 1)
	c, ok := e.g.findConnection("primary")
	if !ok {
		t.Fatal("missing fixture")
	}
	current, err := e.g.subscriptionConsent("primary", c.subscriptionPlan())
	if err != nil {
		t.Fatal(err)
	}
	next := access.SubscriptionConsent{State: access.SubscriptionApproved, Plan: c.subscriptionPlan(), Revision: current.Revision}
	v, err := e.g.reviewSubscription(t.Context(), c, current, &next, e.g.channels.snapshot())
	if err != nil || v.Blocked != "preset_unavailable" || v.CanApprove {
		t.Errorf("granted a vendor preset to an unrelated endpoint: blocked=%q can_approve=%v err=%v", v.Blocked, v.CanApprove, err)
	}
	if e.calls("primary") != 0 {
		t.Fatal("review sent inference")
	}
}

func (x *presetFixture) activate(t *testing.T) extension.Offer {
	t.Helper()
	o := x.stage("1.0.0", false)
	x.change("install", o, nil, 200)
	e := x.e
	// Replace the host's transport target with the local simulator only.
	// Nothing in the signed artifact can specify a target.
	e.g.hostPreset = func(item extension.Entry) (extension.HostPreset, bool) {
		spec, ok := item.HostPreset()
		spec.Plan = "simulator/local"
		spec.Endpoint = e.up.URL + "/v1"
		return spec, ok
	}
	e.account("primary", "subscription_quota", "studio", 10)
	e.mustEnable("primary", map[string]any{"provider": "simulator"})
	x.agreement(o, 1)
	e.approve("primary")
	return o
}

func TestHostPresetDisableDuringCall(t *testing.T) {
	x := presetLab(t)
	o := x.activate(t)
	e := x.e
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	queued, err := e.g.candidatesForVisibility(p, "studio", ProviderPrefs{}, "", false)
	if err != nil || len(queued) != 1 {
		t.Fatalf("no approved route: %v", err)
	}
	started, finish := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(finish) })
	e.mu.Lock()
	e.onCall["primary"] = func() bool { close(started); <-finish; return false }
	e.mu.Unlock()
	done := make(chan int, 1)
	go func() {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"studio","messages":[{"role":"user","content":"ok"}]}`))
		r.Header.Set("Authorization", "Bearer "+consentBob)
		w := httptest.NewRecorder()
		e.g.Handler().ServeHTTP(w, r)
		done <- w.Code
	}()
	select {
	case <-started:
	case code := <-done:
		t.Fatalf("call never sent: %d", code)
	case <-time.After(10 * time.Second):
		t.Fatal("no simulated call")
	}
	x.change("disable", o, nil, 200)
	if err := e.g.checkRoute(p, &queued[0], "studio"); err == nil {
		t.Error("disable missed a queued request")
	}
	once.Do(func() { close(finish) })
	if code := <-done; code != 200 || e.calls("primary") != 1 {
		t.Fatalf("accepted call: %d", code)
	}
	e.mu.Lock()
	delete(e.onCall, "primary")
	e.mu.Unlock()
	e.call(consentBob, "studio", "primary", 403, 0)
	x.change("enable", o, nil, 200)
	e.call(consentBob, "studio", "primary", 403, 0)
	x.agreement(o, 3)
	e.call(consentBob, "studio", "primary", 403, 0)
	e.approve("primary")
	e.call(consentBob, "studio", "primary", 200, 1)
	e.revoke("primary")
	v2 := x.stage("2.0.0", false)
	x.change("replace", v2, presetData{"previous": o.Digest}, 200)
	old := x.stage("1.0.0", false)
	x.change("replace", old, presetData{"previous": v2.Digest}, 200)
	e.call(consentBob, "studio", "primary", 403, 0)
}
