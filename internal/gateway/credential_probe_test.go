package gateway

import (
	"slices"
	"testing"
	"time"
)

func TestSharedCredentialAlertWhileBackupProbeIsBusy(t *testing.T) {
	now := time.Unix(100, 0)
	routes := []reachRoute{
		{ID: "one", Account: "shared", Model: "one", Enabled: true},
		{ID: "two", Account: "shared", Model: "two", Enabled: true},
		{ID: "peer", Account: "spare", Model: "two", Enabled: true},
		{ID: "last", Account: "independent", Model: "last", Enabled: true},
	}
	slots := []modelSlot{{Name: "team/coding", PrimaryModel: "two", FallbackModels: []string{"last"}}}
	health := map[string]DeploymentHealth{
		"one":  {State: HealthCredentialPaused, CooldownUntil: now.Add(time.Minute), LastHTTPStatus: 401},
		"peer": {State: HealthHalfOpen, HalfOpenInFlight: true},
	}
	reach := newRouteReach(routes, health, slots)
	alerts := buildFlowAlerts(reach, nil, now, nil)
	i := slices.IndexFunc(alerts, func(a flowAlert) bool { return a.Model == "two" })
	if i < 0 || !alerts[i].DirectFails || !alerts[i].MembersAffected || len(alerts[i].Backups) != 0 ||
		!slices.Equal(alerts[i].FixedNames, []fixedNameReach{{"team/coding", "last"}}) {
		t.Fatalf("a busy probe cannot answer a second call, but the fixed name can still fall back: %+v", alerts)
	}
	health["peer"] = DeploymentHealth{State: HealthHalfOpen}
	reach = newRouteReach(routes, health, slots)
	if !reach.modelServed("two") || reach.servedBy(slots[0]) != "two" {
		t.Fatal("the next request can use an unclaimed recovery probe")
	}
}
