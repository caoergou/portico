package gateway

import (
	"net/http"
	"testing"
)

func TestSubscriptionSpellingAndSpending(t *testing.T) {
	for _, asked := range []string{"studio", "managed/studio", "team/studio", "work/default"} {
		t.Run(asked, func(t *testing.T) {
			e := newConsentEnv(t)
			e.g.setVisibilityCache(e.g.visibilityStore(), true, 1)
			e.account("team", "subscription_quota", "studio", 10)
			e.account("meter", "paygo", "studio", 0)
			e.mustEnable("meter", nil)
			e.account("independent", "paygo", "other", 0)
			e.mustEnable("independent", nil)
			if _, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: "work/default", PrimaryModel: "studio", FallbackModels: []string{"other"}}, e.g.defaultAuditActor()); err != nil {
				t.Fatal(err)
			}
			noSend := func(phase string) {
				t.Helper()
				before := e.calls("team")
				code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
					"model": asked, "messages": []map[string]string{{"role": "user", "content": "hi"}},
				})
				if code == http.StatusOK || e.calls("team") != before || e.calls("meter")+e.calls("independent") != 0 {
					t.Fatalf("%s: HTTP %d, new subscription calls=%d, same-name meter=%d, fixed fallback=%d", phase, code, e.calls("team")-before, e.calls("meter"), e.calls("independent"))
				}
			}
			noSend("imported")
			e.mustEnable("team", nil)
			_ = e.reviewed("team") // leave the review without confirming
			noSend("abandoned review")
			e.approve("team")
			e.call(consentBob, asked, "team", http.StatusOK, 1)
			body := e.conn("team")
			body["deployments"].([]any)[0].(map[string]any)["enabled"] = false
			e.admin(http.MethodPut, "/admin/api/connections/team", body, http.StatusOK)
			noSend("paused")
			e.mustEnable("team", nil)
			e.onCall["team"] = func() bool { return true }
			code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
				"model": asked, "messages": []map[string]string{{"role": "user", "content": "hi"}},
			})
			if code == http.StatusOK || e.calls("team") != 2 || e.calls("meter")+e.calls("independent") != 0 {
				t.Fatalf("provider refusal: HTTP %d, subscription=%d, same-name meter=%d, fixed fallback=%d", code, e.calls("team"), e.calls("meter"), e.calls("independent"))
			}
			e.revoke("team")
			noSend("withdrawn")
			e.call(consentBob, "other", "independent", http.StatusOK, 1)
		})
	}
}

func TestSubscriptionExistingPaidSpellingsRemainAvailable(t *testing.T) {
	e := newConsentEnv(t)
	e.g.setVisibilityCache(e.g.visibilityStore(), true, 1)
	e.account("meter", "paygo", "studio", 20)
	e.mustEnable("meter", nil)
	e.account("team", "subscription_quota", "studio", 10)
	e.mustEnable("team", nil)
	e.approve("team")
	permitted := func() {
		t.Helper()
		for _, asked := range []string{"studio", "managed/studio", "meter/studio"} {
			e.call(consentBob, asked, "meter", http.StatusOK, 1)
		}
	}
	permitted()
	e.call(consentBob, "team/studio", "team", http.StatusOK, 1)
	e.revoke("team")
	permitted()
	if e.calls("team") != 1 || e.calls("meter") != 6 {
		t.Fatalf("unexpected requests, subscription=%d, paid=%d", e.calls("team"), e.calls("meter"))
	}
}
