package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
)

const previewPath = "/admin/api/connections/plan/subscription-preview"

func TestSubscriptionPreview(t *testing.T) {
	e, admin, member := newVaultTestEnv(t, "", true)
	type obj = map[string]any
	call := func(method, path string, in obj, want int) obj {
		t.Helper()
		code, v, raw := e.doAdminCookie(method, path, admin, in)
		if code != want {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
		return v
	}
	if code, _, _ := e.doAdminCookie("POST", previewPath, member, obj{}); code != 403 {
		t.Fatalf("member: %d", code)
	}
	for key, want := range map[string]int{"": 401, "ka": 403, "kb": 403} {
		if code, _, _ := e.do("POST", previewPath, key, obj{}); code != want {
			t.Errorf("preview=%d, want %d", code, want)
		}
	}
	const path = "/admin/api/connections/plan"
	call("POST", "/admin/api/connections", obj{"id": "plan", "name": "Review", "base_url": "https://relay.invalid/v1", "billing_mode": "subscription_quota", "revision": 0,
		"deployments": []obj{{"id": "review-route", "name": "Example", "public_model": "studio-model", "upstream_model": "remote-id", "protocol": "openai-chat", "enabled": false}}}, 201)
	review := func() obj {
		t.Helper()
		return call("POST", previewPath, obj{"revision": 1, "consent_revision": 0}, 200)
	}
	out := review()
	if out["can_approve"] != false || out["preview"] == nil || out["preview"] == "" {
		t.Fatal(out)
	}
	decision := approval(obj{"revision": 0, "preview": out["preview"]})
	call("PUT", path, obj{"revision": 1, "id": "plan", "subscription_consent": decision}, 400)
	call("POST", previewPath, obj{"revision": 1, "consent_revision": 7}, 409)
	call("POST", previewPath, obj{"revision": 1, "consent_revision": 0, "members": []string{"gone"}}, 400)
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "remote-id") || strings.Contains(string(raw), "relay.invalid") {
		t.Fatal("exposed supplier fields")
	}
}

func TestSubscriptionPreviewBindsExactAudience(t *testing.T) {
	e := newConsentEnv(t)
	e.cfg.Groups["ops"] = config.Group{}
	e.start()
	e.account("plan", "subscription_quota", "studio-model", 0)
	e.mustEnable("plan", nil)
	service, _ := e.serviceKey()
	req := map[string]any{}
	preview := func() map[string]any {
		t.Helper()
		var result map[string]any
		_, rev := e.consent("plan")
		input := map[string]any{"revision": e.conn("plan")["revision"], "consent_revision": rev}
		for k, v := range req {
			input[k] = v
		}
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		// This fixture uses keys. Exercise the projection here and the session boundary separately.
		request := httptest.NewRequest("POST", previewPath, bytes.NewReader(body))
		request.SetPathValue("id", "plan")
		w := httptest.NewRecorder()
		e.g.handleSubscriptionPreview(w, request)
		if w.Code != 200 {
			t.Fatalf("preview: %d %s", w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	check := func(result map[string]any, current, eligible int) {
		t.Helper()
		if result["can_approve"] != (eligible > 0) || len(result["current"].([]any)) != current || len(result["eligible"].([]any)) != eligible || result["excluded"] != nil || result["directory"] != nil {
			t.Fatalf("wrong preview: %v", result)
		}
	}
	first := preview()
	check(first, 0, 3)
	for _, entry := range first["eligible"].([]any) {
		reader := entry.(map[string]any)
		if reader["id"] == service && reader["owner"] != "admin" {
			t.Errorf("service owner missing from decision: %v", reader)
		}
		if reader["service"] == false && reader["owner"] != nil {
			t.Errorf("member displayed as an owned service: %v", reader)
		}
	}
	if len(e.decisions("approved")) != 0 || e.lists(consentBob, "studio-model") {
		t.Fatal("preview changed access")
	}
	e.cfg.Users["dave"] = config.User{Name: "Dave", Groups: []string{"eng"}}
	e.start()
	const path = "/admin/api/connections/plan"
	req["preview"] = first["preview"]
	e.admin("PUT", path, e.decision("plan", approval(req)), 409)
	delete(req, "preview")
	fresh := preview()
	check(fresh, 0, 4)
	req["preview"] = fresh["preview"]
	e.admin("PUT", path, e.decision("plan", approval(map[string]any{"automation": true, "preview": fresh["preview"]})), 200)
	delete(req, "preview")
	same := preview()
	if same["changed_slots"] != nil || same["changed_targets"] != nil {
		t.Fatalf("reported changes for identical configuration: %v", same)
	}
	slot := modelSlot{Name: "team/additional", PrimaryModel: "studio-model"}
	if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	changed := preview()
	check(changed, 4, 4)
	if b, _ := json.Marshal(changed["changed_slots"]); string(b) != `["team/additional"]` || changed["changed_targets"] != nil {
		t.Errorf("new fixed name was hidden behind unchanged recipients and model: %s", b)
	}
	// Named grants cannot turn an outdated or partial review into an approval.
	req = map[string]any{"members": []string{"carol"}, "preview": changed["preview"], "automation": true}
	e.admin("PUT", path, e.decision("plan", approval(req)), 400)
	if len(e.decisions("approved")) != 1 || !e.lists(consentBob, "studio-model") || e.calls("plan") != 0 {
		t.Fatal("preview changed approval or caused a billable call")
	}
}

func TestSubscriptionPreviewRequiresSession(t *testing.T) {
	e, _, _ := newVaultTestEnv(t, "", false)
	if code, _, _ := e.do("POST", previewPath, "ka", map[string]any{}); code != 403 {
		t.Fatalf("preview requires an administrator session, got %d", code)
	}
}

func TestSubscriptionPreviewChangedBindings(t *testing.T) {
	old := access.SubscriptionTarget{Model: "chat", Upstream: "first", Protocol: "openai-chat", Slots: map[string]int64{"team/fast": 1}}
	next := access.SubscriptionTarget{Model: "chat", Upstream: "second", Protocol: "openai-chat", Slots: map[string]int64{"team/fast": 2}}
	var preview subscriptionPreview
	preview.compareTarget(Channel{PublicModel: next.Model, UpstreamModel: next.Upstream, Protocol: next.Protocol}, old, next)
	if len(preview.ChangedTargets) != 1 || preview.ChangedTargets[0] != "chat" || len(preview.ChangedSlots) != 1 || preview.ChangedSlots[0] != "team/fast" {
		t.Fatalf("same public name hid changed bindings: %+v", preview)
	}
}
