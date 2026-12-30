package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSubscriptionDecisionReceipt(t *testing.T) {
	for _, db := range []string{"sqlite", "postgres"} {
		t.Run(db, func(t *testing.T) {
			var e *consentEnv
			if db == "postgres" {
				e = newConsentEnvOn(t, postgresTestDSN(t))
			} else {
				e = newConsentEnv(t)
			}
			e.account("reviewed", "subscription_quota", "studio", 10)
			e.mustEnable("reviewed", nil)
			const path = "/admin/api/connections/reviewed"
			op := strings.Repeat("a", 32)
			url := path + "/subscription-operations/" + op
			check := func(addr, state string, revision int) {
				t.Helper()
				raw := e.admin("GET", addr, nil, 200)
				var result map[string]any
				if err := json.Unmarshal(raw, &result); err != nil || len(result) != 2 || result["status"] != state || result["revision"] != float64(revision) {
					t.Errorf("receipt=%s, want %s revision %d", raw, state, revision)
				}
			}
			check(url, "unconfirmed", 0)
			for _, actor := range []string{consentBob, consentCarol} {
				if code, _ := doWaveBJSON(t, e.srv, "GET", url, actor, nil); code != 403 {
					t.Fatalf("member read %d", code)
				}
			}
			e.admin("GET", path+"/subscription-operations/bad", nil, 400)
			approval := e.reviewed("reviewed")
			approval["operation_id"] = op
			body := e.decision("reviewed", approval)
			// The peer loses the response. A different process must see the outcome.
			e.admin("PUT", path, body, 200)
			e.start()
			check(url, access.SubscriptionApproved, 1)
			check(strings.Replace(url, "reviewed", "elsewhere", 1), "unconfirmed", 0)
			e.admin("PUT", path, body, 409)
			e.admin("PUT", path, e.decision("reviewed", map[string]any{"action": "revoke", "operation_id": op}), 409)
			if state, rev := e.consent("reviewed"); state != access.SubscriptionApproved || rev != 1 {
				t.Fatal("duplicate operation changed consent")
			}
			op2 := strings.Repeat("b", 32)
			denied := e.decision("reviewed", map[string]any{"action": "revoke", "operation_id": op2, "revision": 0})
			e.admin("PUT", path, denied, 409)
			check(path+"/subscription-operations/"+op2, "unconfirmed", 0)
			e.admin("PUT", path, e.decision("reviewed", map[string]any{"action": "revoke", "operation_id": op2}), 200)
			check(path+"/subscription-operations/"+op2, access.SubscriptionRevoked, 2)
			check(url, access.SubscriptionApproved, 1)
			if len(e.decisions(access.SubscriptionApproved)) != 1 || len(e.decisions(access.SubscriptionRevoked)) != 1 || e.calls("reviewed") != 0 {
				t.Fatal("unexpected audit or model call")
			}
		})
	}
}
