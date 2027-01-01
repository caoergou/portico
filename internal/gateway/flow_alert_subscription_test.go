package gateway

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"
)

// An alert says who answers a model now. Each case asks the model as a member
// too, so the alert and routing cannot disagree about a subscription.
func TestAlertNamesOnlyABackupThatRoutingUses(t *testing.T) {
	disable := func(e *consentEnv, id string) {
		body := e.conn(id)
		body["deployments"].([]any)[0].(map[string]any)["enabled"] = false
		e.admin(http.MethodPut, "/admin/api/connections/"+id, body, http.StatusOK)
	}
	add := func(e *consentEnv, id, billing, model string, priority int) {
		e.account(id, billing, model, priority)
		e.mustEnable(id, nil)
	}
	slot := func(e *consentEnv, revision int64, primary string, fallback ...string) {
		s := modelSlot{Name: "team/test", PrimaryModel: primary, FallbackModels: fallback, Revision: revision}
		if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), s, e.g.defaultAuditActor()); err != nil {
			e.t.Fatal(err)
		}
	}
	// check compares the alert of the account with what a request of Bob meets.
	check := func(e *consentEnv, account, model string, directFails bool, backups []string, fixed ...fixedNameReach) {
		e.t.Helper()
		alerts := e.g.flowAlerts(e.g.listConnections(), e.g.channels.snapshot(), time.Now(), nil)
		i := slices.IndexFunc(alerts, func(a flowAlert) bool { return a.Connection == account && a.Model == model })
		if i < 0 {
			e.t.Fatalf("no alert for %s: %+v", account, alerts)
		}
		a := alerts[i]
		var names []string
		for _, b := range a.Backups {
			names = append(names, b.Connection)
		}
		affected := directFails || slices.ContainsFunc(fixed, func(f fixedNameReach) bool { return f.ServedBy == "" })
		if a.DirectFails != directFails || !slices.Equal(names, backups) || !slices.Equal(a.FixedNames, fixed) || a.MembersAffected != affected {
			e.t.Fatalf("alert of %s: %+v, want direct_fails %v, backups %v, fixed names %+v", account, a, directFails, backups, fixed)
		}
	}
	cools := func() bool { return true }

	t.Run("a paid route behind a cooling subscription", func(t *testing.T) {
		e := newConsentEnv(t)
		add(e, "plan", "subscription_quota", "m", 10)
		add(e, "paid", "paygo", "m", 5)
		e.approve("plan")
		e.onCall["plan"] = cools
		e.call(consentBob, "m", "plan", http.StatusTooManyRequests, 1)
		e.call(consentBob, "m", "paid", http.StatusServiceUnavailable, 0)
		check(e, "plan", "m", true, nil)
	})
	t.Run("a paid route behind a disabled subscription", func(t *testing.T) {
		e := newConsentEnv(t)
		add(e, "plan", "subscription_quota", "m", 10)
		add(e, "paid", "paygo", "m", 5)
		disable(e, "plan")
		e.call(consentBob, "m", "paid", http.StatusServiceUnavailable, 0)
		check(e, "plan", "m", true, nil)
	})
	t.Run("a subscription counts from its approval to its withdrawal", func(t *testing.T) {
		e := newConsentEnv(t)
		add(e, "paid", "paygo", "m", 10)
		add(e, "plan", "subscription_quota", "m", 5)
		disable(e, "paid")
		e.call(consentBob, "m", "plan", http.StatusForbidden, 0)
		check(e, "paid", "m", true, nil)
		e.approve("plan")
		e.call(consentBob, "m", "plan", http.StatusOK, 1)
		check(e, "paid", "m", false, []string{"plan"})
		e.revoke("plan")
		e.call(consentBob, "m", "plan", http.StatusForbidden, 0)
		check(e, "paid", "m", true, nil)
	})
	t.Run("a fixed name does not pay after its subscription", func(t *testing.T) {
		e := newConsentEnv(t)
		add(e, "plan", "subscription_quota", "m", 0)
		add(e, "paid", "paygo", "paid-m", 0)
		add(e, "free", "free_pool", "free-m", 0)
		slot(e, 0, "m", "paid-m")
		e.approve("plan")
		e.onCall["plan"] = cools
		e.call(consentBob, "m", "plan", http.StatusTooManyRequests, 1)
		e.call(consentBob, "team/test", "paid", http.StatusServiceUnavailable, 0)
		check(e, "plan", "m", true, nil, fixedNameReach{"team/test", ""})
	})
	t.Run("a fixed name goes to the free model behind a cooling subscription", func(t *testing.T) {
		e := newConsentEnv(t)
		add(e, "plan", "subscription_quota", "m", 0)
		add(e, "free", "free_pool", "free-m", 0)
		slot(e, 0, "m", "free-m")
		e.approve("plan")
		e.onCall["plan"] = cools
		e.call(consentBob, "m", "plan", http.StatusTooManyRequests, 1)
		e.call(consentBob, "team/test", "free", http.StatusOK, 1)
		check(e, "plan", "m", true, nil, fixedNameReach{"team/test", "free-m"})
	})
	t.Run("a paid model in between ends it while the subscription cools, and not when it is off", func(t *testing.T) {
		e := newConsentEnv(t)
		add(e, "plan", "subscription_quota", "m", 0)
		add(e, "paid", "paygo", "paid-m", 0)
		add(e, "free", "free_pool", "free-m", 0)
		slot(e, 0, "m", "paid-m", "free-m")
		e.approve("plan")
		e.onCall["plan"] = cools
		e.call(consentBob, "m", "plan", http.StatusTooManyRequests, 1)
		e.call(consentBob, "team/test", "free", http.StatusServiceUnavailable, 0)
		check(e, "plan", "m", true, nil, fixedNameReach{"team/test", ""})
		disable(e, "plan")
		e.call(consentBob, "team/test", "free", http.StatusOK, 1)
		check(e, "plan", "m", true, nil, fixedNameReach{"team/test", "free-m"})
	})
	t.Run("a refused primary ends the fixed name", func(t *testing.T) {
		e := newConsentEnv(t)
		add(e, "paid", "paygo", "m", 10)
		add(e, "plan", "subscription_quota", "m", 5)
		add(e, "free", "free_pool", "free-m", 0)
		slot(e, 0, "m", "free-m")
		disable(e, "paid")
		e.call(consentBob, "team/test", "free", http.StatusForbidden, 0)
		check(e, "paid", "m", true, nil, fixedNameReach{"team/test", ""})
	})
	t.Run("an approval older than the fixed name covers only direct calls", func(t *testing.T) {
		e := newConsentEnv(t)
		add(e, "free", "free_pool", "m", 10)
		add(e, "plan", "subscription_quota", "m", 5)
		e.approve("plan")
		slot(e, 0, "m")
		disable(e, "free")
		e.call(consentBob, "m", "plan", http.StatusOK, 1)
		e.call(consentBob, "team/test", "plan", http.StatusForbidden, 0)
		check(e, "free", "m", false, []string{"plan"}, fixedNameReach{"team/test", ""})
	})
}
