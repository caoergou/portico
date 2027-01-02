package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/pricing"
)

func TestSharedCredentialAlertImpact(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	route := func(id, account, model string) reachRoute {
		return reachRoute{ID: id, Account: account, Model: model, Enabled: true}
	}
	// The triggering model has a backup. Another model shares its account,
	// including two formats, but no other account can answer for it.
	routes := []reachRoute{
		route("beta-msg", "shared", "beta"), route("beta-chat", "shared", "beta"),
		route("alpha-chat", "shared", "alpha"), route("alpha-other", "other", "alpha"),
		route("gamma-chat", "shared", "gamma"), route("gamma-other", "other", "gamma"),
	}
	slots := []modelSlot{{Name: "tollarch/coding", PrimaryModel: "beta", FallbackModels: []string{"gamma"}}}
	health := map[string]DeploymentHealth{"alpha-chat": {State: HealthCredentialPaused, CooldownUntil: now.Add(31500 * time.Millisecond), LastHTTPStatus: 401, Reason: "key_invalid"}}
	alerts := func() []flowAlert {
		return buildFlowAlerts(newRouteReach(routes, health, slots), map[string]string{"shared": "Shared"}, now, map[string]int{"alpha": 1, "beta": 3})
	}
	got := alerts()
	if len(got) != 2 || got[0].Model != "beta" || got[1].Model != "alpha" {
		t.Fatalf("want affected beta first, then alpha with standby, got %+v", got)
	}
	for _, a := range got {
		if a.Connection != "shared" || a.Name != "Shared" || a.State != HealthCredentialPaused || a.Reason != "key_invalid" ||
			a.Deployment != "alpha-chat" || a.LastHTTPStatus != 401 || a.RemainingSeconds != 32 || !a.NeedsAdmin {
			t.Errorf("lost the cause of the account pause: %+v", a)
		}
	}
	beta, alpha := got[0], got[1]
	if !beta.DirectFails || !beta.MembersAffected || beta.RecentFailures != 3 || len(beta.Backups) != 0 ||
		!slices.Equal(beta.FixedNames, []fixedNameReach{{"tollarch/coding", "gamma"}}) {
		t.Errorf("wrong impact on beta: %+v", beta)
	}
	if alpha.DirectFails || alpha.MembersAffected || alpha.RecentFailures != 1 || len(alpha.Backups) != 1 || alpha.Backups[0].Connection != "other" {
		t.Errorf("alpha is covered: %+v", alpha)
	}
	// If two in-flight calls lose the account, the longer pause wins
	// even if its route precedes the other one in the list.
	health["gamma-chat"] = DeploymentHealth{State: HealthCredentialPaused, CooldownUntil: now.Add(7 * time.Second), LastHTTPStatus: 403, Reason: "key_invalid"}
	if got := alerts(); len(got) != 3 || got[0].Model != "beta" || got[0].Deployment != "alpha-chat" || got[0].RemainingSeconds != 32 || got[0].LastHTTPStatus != 401 {
		t.Fatalf("wrong outstanding account pause: %+v", got)
	}
	delete(health, "gamma-chat")

	// A route-specific cooldown has no effect on other models.
	health["alpha-chat"] = DeploymentHealth{State: HealthCooldown, Reason: "rate_limited", CooldownUntil: now.Add(time.Minute)}
	if got := alerts(); len(got) != 1 || got[0].Model != "alpha" || got[0].State != HealthCooldown {
		t.Errorf("cooldown leaked to other models: %+v", got)
	}
}

func TestSharedCredentialAlertOnBothPages(t *testing.T) {
	e := setup(t)
	clock := newHealthClock(e)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	}))
	defer server.Close()
	saveTestConnection(t, e.g, Connection{ID: "shared", Name: "Shared", BaseURL: server.URL + "/v1", Deployments: []Deployment{
		{ID: "first", Name: "First", Protocol: string(chatAPI), PublicModel: "alpha", UpstreamModel: "one", Enabled: true},
		{ID: "second", Name: "Second", Protocol: string(chatAPI), PublicModel: "beta", UpstreamModel: "two", Enabled: true},
	}}, secretUpdate{})
	call := func(model string) int {
		return pinCall(e, "kb", "/v1/chat/completions", `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`, nil).Code
	}
	if code := call("alpha"); code != http.StatusBadGateway || calls.Load() != 1 {
		t.Fatalf("alpha returned %d, upstream calls %d", code, calls.Load())
	}
	clock.advance(time.Second)
	if code := call("beta"); code != http.StatusBadGateway || calls.Load() != 1 {
		t.Fatalf("beta returned %d, upstream calls %d", code, calls.Load())
	}
	statsSession(t, e)
	check := func(want []string) {
		t.Helper()
		for _, path := range []string{"flows?window=24h", "events"} {
			var result struct {
				Alerts []requestAlert `json:"alerts"`
			}
			getStats(t, e, path, "alice", "", http.StatusOK, &result)
			var models []string
			for _, a := range result.Alerts {
				models = append(models, a.Model)
				if a.Connection != "shared" || a.State != HealthCredentialPaused || a.Reason == "" || !a.MembersAffected || !a.DirectFails ||
					a.RemainingSeconds != int64(DefaultCredentialPause/time.Second)-1 {
					t.Errorf("%s: unexpected alert %+v", path, a)
				}
			}
			if !slices.Equal(models, want) {
				t.Errorf("%s: got models %v, want %v", path, models, want)
			}
		}
	}
	check([]string{"alpha", "beta"})
	clock.advance(DefaultCredentialPause)
	check(nil)
}

func TestSharedCredentialAlertOutstandingPause(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	routes := []reachRoute{
		{ID: "alpha-chat", Account: "shared", Model: "alpha", Enabled: true},
		{ID: "alpha-msg", Account: "shared", Model: "alpha", Enabled: true},
		{ID: "beta-chat", Account: "shared", Model: "beta", Enabled: true},
	}
	health := map[string]DeploymentHealth{
		"alpha-chat": {State: HealthCredentialPaused, CooldownUntil: now.Add(3 * time.Second), LastHTTPStatus: 401, Reason: "key_invalid"},
		"alpha-msg":  {State: HealthCredentialPaused, CooldownUntil: now.Add(45 * time.Second), LastHTTPStatus: 403, Reason: "access_denied"},
	}
	for range 2 {
		got := buildFlowAlerts(newRouteReach(routes, health, nil), nil, now, nil)
		if len(got) != 2 {
			t.Fatalf("want both models, got %+v", got)
		}
		for _, a := range got {
			if a.Deployment != "alpha-msg" || a.RemainingSeconds != 45 || a.Reason != "access_denied" || a.LastHTTPStatus != 403 {
				t.Errorf("%s reported a different account pause: %+v", a.Model, a)
			}
		}
		slices.Reverse(routes)
	}
}

func TestSharedCredentialAlertWithoutPermittedPaidBackup(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "beta", 10)
	e.account("paid", "paygo", "beta", 0)
	e.mustEnable("plan", nil)
	e.mustEnable("paid", nil)
	e.approve("plan")
	e.call(consentBob, "beta", "plan", http.StatusOK, 1)
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	rows := e.g.channels.snapshot()
	candidates, known, err := e.g.channelCandidates(p, "beta", "beta", false, rows)
	if err != nil || !known || len(candidates) != 1 || candidates[0].connectionID != "plan" || e.calls("paid") != 0 {
		t.Fatalf("unexpected paid standby: %d candidates, known=%t, err=%v", len(candidates), known, err)
	}
	// Another model shares the subscription account and lost its credential.
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	routes := append(channelRoutes(rows), reachRoute{ID: "alpha-chat", Account: "plan", Model: "alpha", Enabled: true})
	health := map[string]DeploymentHealth{"alpha-chat": {State: HealthCredentialPaused, CooldownUntil: now.Add(time.Minute)}}
	got := buildFlowAlerts(newRouteReach(routes, health, nil), nil, now, nil)
	for _, a := range got {
		if a.Model == "beta" && a.MembersAffected && a.DirectFails && len(a.Backups) == 0 {
			return
		}
	}
	t.Fatalf("a paid route blocked by the subscription cannot serve beta: %+v", got)
}

func TestSharedCredentialAlertPaidPriorityAndFallback(t *testing.T) {
	routes := []reachRoute{
		{ID: "plan", Account: "plan", Model: "beta", Enabled: true, mode: pricing.BillingSubscriptionQuota, priority: 10},
		{ID: "paid", Account: "paid", Model: "beta", Enabled: true, mode: pricing.BillingPayGo, priority: 11},
		{ID: "other", Account: "paid", Model: "gamma", Enabled: true, mode: pricing.BillingPayGo},
	}
	health := map[string]DeploymentHealth{"plan": {State: HealthCredentialPaused}}
	slot := modelSlot{PrimaryModel: "beta", FallbackModels: []string{"gamma"}}
	r := newRouteReach(routes, health, nil)
	if !r.modelServed("beta") || r.servedBy(slot) != "beta" {
		t.Fatal("a paid primary above the subscription tier still serves beta")
	}
	routes[1].priority = 10
	r = newRouteReach(routes, health, nil)
	if r.modelServed("beta") || r.servedBy(slot) != "" || !r.modelServed("gamma") {
		t.Fatal("neither a tied paid route nor a paid fallback may take over the subscription")
	}
}

func TestSharedCredentialAlertDuringOverlappingCooldown(t *testing.T) {
	e := setup(t)
	clock := newHealthClock(e)
	saveTestConnection(t, e.g, Connection{ID: "shared", Name: "Shared", BaseURL: "https://example.invalid/v1", Deployments: []Deployment{
		{ID: "first", Name: "First", Protocol: string(chatAPI), PublicModel: "alpha", UpstreamModel: "one", Enabled: true},
		{ID: "second", Name: "Second", Protocol: string(chatAPI), PublicModel: "beta", UpstreamModel: "two", Enabled: true},
	}}, secretUpdate{})
	rs := e.g.router()
	acquire := func(model string) (func(int, error, string, bool), *attemptSkip) {
		for _, ch := range e.g.channels.snapshot() {
			if ch.PublicModel == model {
				return rs.acquireAttempt(e.g, candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision, connectionID: ch.ConnectionID})
			}
		}
		t.Fatalf("missing %s", model)
		return nil, nil
	}
	first, skip := acquire("alpha")
	second, skip2 := acquire("alpha")
	if skip != nil || skip2 != nil {
		t.Fatalf("healthy route skipped: %+v %+v", skip, skip2)
	}
	first(http.StatusUnauthorized, nil, "", false)
	second(http.StatusTooManyRequests, nil, "5", false)
	statsSession(t, e)
	check := func(left time.Duration) {
		t.Helper()
		if _, skip := acquire("beta"); skip == nil || skip.state != HealthCredentialPaused {
			t.Fatalf("beta was not blocked by the account: %+v", skip)
		}
		for _, path := range []string{"flows?window=24h", "events"} {
			var response struct {
				Alerts []requestAlert `json:"alerts"`
			}
			getStats(t, e, path, "alice", "", http.StatusOK, &response)
			if !slices.ContainsFunc(response.Alerts, func(a requestAlert) bool {
				return a.Model == "beta" && a.State == HealthCredentialPaused && a.MembersAffected && a.RemainingSeconds == int64(left/time.Second) && a.Reason == upstreamHealthReason(http.StatusUnauthorized)
			}) {
				t.Errorf("%s: missing account pause with %s left: %+v", path, left, response.Alerts)
			}
		}
	}
	clock.advance(6 * time.Second)
	check(DefaultCredentialPause - 6*time.Second)
	clock.advance(DefaultCredentialPause - 6*time.Second)
	retry, skip := acquire("alpha")
	if skip != nil {
		t.Fatalf("recovery skipped: %+v", skip)
	}
	retry(http.StatusTooManyRequests, nil, "5", false)
	check(DefaultInitialBackoff)
	clock.advance(DefaultInitialBackoff)
	done, skip := acquire("beta")
	if skip != nil {
		t.Fatalf("beta did not recover: %+v", skip)
	}
	done(http.StatusOK, nil, "", false)
	if got := e.g.flowAlerts(nil, e.g.channels.snapshot(), clock.at(), nil); len(got) != 0 {
		t.Fatalf("alerts after recovery: %+v", got)
	}
}

func TestSharedCredentialAlertAfterPaidReprioritization(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "studio", 10)
	e.mustEnable("plan", nil)
	e.approve("plan")
	e.account("paid", "paygo", "studio", 0)
	e.mustEnable("paid", nil)
	body := e.conn("paid")
	body["deployments"].([]any)[0].(map[string]any)["priority"] = 20
	if code, _ := doWaveBJSON(t, e.srv, http.MethodPut, "/admin/api/connections/paid", consentAdmin, body); code != http.StatusOK {
		t.Fatalf("edit failed: %d", code)
	}
	e.call(consentBob, "studio", "plan", http.StatusOK, 1)
	for _, ch := range e.g.channels.snapshot() {
		if ch.ConnectionID == "plan" {
			e.g.router().finishAttempt(e.g, ch.ConnectionID, ch.ID, ch.Revision, e.g.channelRuntimeTag(ch), false, http.StatusUnauthorized, nil, "", false)
		}
	}
	got := e.g.flowAlerts(nil, e.g.channels.snapshot(), e.g.router().nowTime(), nil)
	if len(got) != 1 || got[0].Model != "studio" || !got[0].DirectFails || !got[0].MembersAffected || len(got[0].Backups) > 0 || e.calls("paid") != 0 {
		t.Fatalf("a priority edit cannot approve paid standby: %+v", got)
	}
}

func TestSharedCredentialAlertWhenOnlyDirectCallsAreApproved(t *testing.T) {
	e := newConsentEnv(t)
	e.account("old", "subscription_quota", "studio", 10)
	e.mustEnable("old", nil)
	e.approve("old")
	slot := modelSlot{Name: "team/new", PrimaryModel: "studio"}
	if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.call(consentBob, slot.Name, "old", http.StatusForbidden, 0)
	e.account("latest", "subscription_quota", "studio", 20)
	e.mustEnable("latest", nil)
	e.approve("latest")
	e.call(consentBob, slot.Name, "latest", http.StatusOK, 1)
	for _, ch := range e.g.channels.snapshot() {
		if ch.ConnectionID == "latest" {
			e.g.router().finishAttempt(e.g, ch.ConnectionID, ch.ID, ch.Revision, e.g.channelRuntimeTag(ch), false, http.StatusUnauthorized, nil, "", false)
		}
	}
	e.call(consentBob, "studio", "old", http.StatusOK, 1)
	got := e.g.flowAlerts(nil, e.g.channels.snapshot(), e.g.router().nowTime(), nil)
	if len(got) != 1 || got[0].DirectFails || !got[0].MembersAffected || !slices.Equal(got[0].FixedNames, []fixedNameReach{{Name: slot.Name}}) {
		t.Fatalf("approval for a direct call cannot cover the fixed name: %+v", got)
	}
}

func TestSharedCredentialAlertFixedNameBoundaries(t *testing.T) {
	for _, paused := range []bool{false, true} {
		name := "disabled subscription can fall through to a free backup"
		if paused {
			name = "active dispatch cannot skip an ineligible first backup"
		}
		t.Run(name, func(t *testing.T) {
			e := newConsentEnv(t)
			e.account("plan", "subscription_quota", "plan-m", 10)
			e.account("backup", "free_pool", "free-m", 0)
			e.mustEnable("backup", nil)
			slot := modelSlot{Name: "team/test", PrimaryModel: "plan-m", FallbackModels: []string{"free-m"}}
			if paused {
				e.mustEnable("plan", nil)
				e.account("meter", "paygo", "paid-m", 0)
				e.mustEnable("meter", nil)
				slot.FallbackModels = []string{"paid-m", "free-m"}
			}
			if _, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
				t.Fatal(err)
			}
			want := "free-m"
			if paused {
				e.approve("plan")
				for _, ch := range e.g.channels.snapshot() {
					if ch.ConnectionID == "plan" {
						e.g.router().finishAttempt(e.g, ch.ConnectionID, ch.ID, ch.Revision, e.g.channelRuntimeTag(ch), false, http.StatusUnauthorized, nil, "", false)
					}
				}
				code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{"model": slot.Name, "messages": []map[string]string{{"role": "user", "content": "hi"}}})
				if code == http.StatusOK || e.calls("plan")+e.calls("backup")+e.calls("meter") != 0 {
					t.Fatalf("unexpected dispatch: %d", code)
				}
				want = ""
			} else {
				e.call(consentBob, slot.Name, "backup", http.StatusOK, 1)
			}
			alerts := e.g.flowAlerts(nil, e.g.channels.snapshot(), e.g.router().nowTime(), nil)
			if len(alerts) != 1 || !slices.Equal(alerts[0].FixedNames, []fixedNameReach{{Name: slot.Name, ServedBy: want}}) {
				t.Errorf("expected %q to answer %s, got %+v", want, slot.Name, alerts)
			}
		})
	}
}
