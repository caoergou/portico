package gateway

import (
	"net/http"
	"testing"
)

func TestSharedCredentialAlertSubscriptionAvailability(t *testing.T) {
	e := newConsentEnv(t)
	e.account("alpha", "subscription_quota", "studio", 10)
	e.mustEnable("alpha", nil)
	e.approve("alpha")
	e.account("beta", "subscription_quota", "studio", 10)
	e.mustEnable("beta", nil)
	check := func(step string, wantBackup bool) {
		t.Helper()
		for _, c := range e.g.channels.snapshot() {
			if c.ConnectionID == "alpha" {
				e.g.router().finishAttempt(e.g, c.ConnectionID, c.ID, c.Revision, e.g.channelRuntimeTag(c), false, http.StatusUnauthorized, nil, "", false)
			}
		}
		alerts := e.g.flowAlerts(nil, e.g.channels.snapshot(), e.g.router().nowTime(), nil)
		if len(alerts) != 1 || alerts[0].Connection != "alpha" || alerts[0].State != HealthCredentialPaused {
			t.Fatalf("%s: expected a single paused key: %+v", step, alerts)
		}
		a := alerts[0]
		if a.DirectFails == wantBackup || a.MembersAffected == wantBackup ||
			(wantBackup && (len(a.Backups) != 1 || a.Backups[0].Connection != "beta")) ||
			(!wantBackup && len(a.Backups) != 0) {
			t.Errorf("%s: want backup %t, got %+v", step, wantBackup, a)
		}
	}
	check("unapproved", false)
	e.approve("beta")
	check("approved", true)
	for _, stop := range []struct{ kind, id string }{{"account", "beta"}, {"model", "studio"}} {
		controlRequest(e, http.MethodPut, controlFor(t, e, stop.kind, stop.id).change(), http.StatusOK)
		check(stop.kind+" paused", false)
		controlRequest(e, http.MethodPut, controlFor(t, e, stop.kind, stop.id).change(), http.StatusOK)
		check(stop.kind+" resumed", true)
	}
	// Dispatch checks compatible approvals before skipping the rejected key.
	e.exec(`UPDATE quota_settings SET value=json_remove(value,'$.routing_ref') WHERE kind='connection' AND target='beta'`)
	check("incompatible approvals", false)
}
