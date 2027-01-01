package gateway

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

type flowStatsResult struct {
	Flows     []flowRow      `json:"flows"`
	Failovers []flowFailover `json:"failovers"`
	Accounts  []flowAccount  `json:"accounts"`
	Alerts    []flowAlert    `json:"alerts"`
	ServedBy  []flowProvider `json:"served_by"`
}

func TestFlowStatsTraceRequesterModelAndAccount(t *testing.T) {
	t.Parallel()
	e := setup(t)
	addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
	})
	addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer kb")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	if w.Code != 200 {
		t.Fatalf("failover request: HTTP %d: %s", w.Code, w.Body)
	}
	// A refusal before dispatch, and a row outside the window.
	for _, row := range []meter.Row{
		{Time: now.Add(-time.Minute), RequestID: "refused", User: "carol", Capability: "model:pool", RequestedModel: "pool", Status: "denied", Error: "not entitled"},
		{Time: now.Add(-31 * 24 * time.Hour), RequestID: "old", User: "bob", Capability: "model:pool", RequestedModel: "pool", Status: "ok",
			Attempts: []meter.Attempt{{ConnectionID: "x", Status: "ok"}}},
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	statsSession(t, e)

	names := map[string]string{}
	for _, c := range e.g.listConnections() {
		names[c.Name] = c.ID
	}
	var got flowStatsResult
	getStats(t, e, "flows?window=30d", "alice", "", 200, &got)
	if len(got.Flows) != 2 {
		t.Fatalf("want two flows (served, refused), got %+v", got.Flows)
	}
	for _, f := range got.Flows {
		switch f.User {
		case "bob":
			if f.Group != "eng" || f.Model != "pool" || f.Connection != names["provider-b"] || f.Outcome != "ok" || f.Calls != 1 {
				t.Fatalf("served flow: %+v", f)
			}
		case "carol":
			if f.Group != "design" || f.Connection != "" || f.Outcome != "unsent" || f.Cause != causeAccess {
				t.Fatalf("refused flow: %+v", f)
			}
		default:
			t.Fatalf("unexpected flow: %+v", f)
		}
	}
	if len(got.Failovers) != 1 || got.Failovers[0] != (flowFailover{"pool", names["provider-a"], names["provider-b"], 1}) {
		t.Fatalf("failovers: %+v", got.Failovers)
	}
	if len(got.Alerts) != 1 {
		t.Fatalf("want one alert for the cooling account, got %+v", got.Alerts)
	}
	a := got.Alerts[0]
	if a.Connection != names["provider-a"] || a.Model != "pool" || a.State != HealthCooldown || a.MembersAffected ||
		len(a.Backups) != 1 || a.Backups[0].Connection != names["provider-b"] || a.RemainingSeconds <= 0 {
		t.Fatalf("alert: %+v", a)
	}
	// System health names the backup too.
	var events requestEvents
	getStats(t, e, "events", "alice", "", 200, &events)
	if len(events.Alerts) != 1 || !slices.Equal(events.Alerts[0].Backups, a.Backups) || a.Backups[0].Name != "provider-b" {
		t.Fatalf("backups on System health: %+v, want %+v", events.Alerts, a.Backups)
	}

	// Only the account that answered counts; the refusal reached no provider.
	if len(got.ServedBy) != 1 || got.ServedBy[0].Calls != 1 || got.ServedBy[0].Name == "" {
		t.Fatalf("served by: %+v", got.ServedBy)
	}

	getStats(t, e, "flows?window=1y", "alice", "", 400, nil)
	getStats(t, e, "flows", "bob", "", 403, nil)
}

func TestFlowGroupSkipsAdminGroups(t *testing.T) {
	admin := map[string]bool{"admins": true}
	for _, tc := range []struct {
		groups []string
		want   string
	}{
		{[]string{"admins", "eng"}, "eng"},
		{[]string{"admins"}, "admins"},
		{nil, ""},
	} {
		if got := flowGroup(tc.groups, admin); got != tc.want {
			t.Fatalf("flowGroup(%v) = %q, want %q", tc.groups, got, tc.want)
		}
	}
}

func TestFlowAlertWithoutStandbyAffectsMembers(t *testing.T) {
	t.Parallel()
	e := setup(t)
	addPoolDeployment(t, e, "solo", chatAPI, 10, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
	})
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer kb")
	e.requestHandler().ServeHTTP(httptest.NewRecorder(), r)
	e.g.Bus.Wait()
	statsSession(t, e)
	var got flowStatsResult
	getStats(t, e, "flows?window=24h", "alice", "", 200, &got)
	if len(got.Alerts) != 1 || !got.Alerts[0].MembersAffected || len(got.Alerts[0].Backups) != 0 {
		t.Fatalf("a lone cooling route must report members affected: %+v", got.Alerts)
	}
}

func TestBuildFlowAlertsReportsWorstStateAndSiblings(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	dep := func(id, proto string, enabled bool) Deployment {
		return Deployment{ID: id, Protocol: proto, PublicModel: "m", Enabled: enabled}
	}
	conns := []Connection{
		{ID: "a", Name: "Alpha", Deployments: []Deployment{dep("a-chat", "openai-chat", true), dep("a-msg", "anthropic", true), dep("a-off", "openai-responses", false)}},
		{ID: "b", Name: "Beta", Deployments: []Deployment{dep("b-chat", "openai-chat", true)}},
	}
	cool := func(state HealthState, secs int) DeploymentHealth {
		return DeploymentHealth{State: state, CooldownUntil: now.Add(time.Duration(secs) * time.Second)}
	}

	// A half-open sibling listed first must not hide the rejected credential.
	got := buildFlowAlerts(connReach(conns, map[string]DeploymentHealth{
		"a-chat": cool(HealthHalfOpen, 0), "a-msg": cool(HealthCredentialPaused, 300), "b-chat": cool(HealthCooldown, 30),
	}, nil), connNames(conns), now, nil)
	if len(got) != 2 {
		t.Fatalf("want one alert per account, got %+v", got)
	}
	var alpha flowAlert
	for _, a := range got {
		if a.Connection == "a" {
			alpha = a
		}
	}
	if alpha.State != HealthCredentialPaused || !alpha.NeedsAdmin || alpha.Deployment != "a-msg" || alpha.RemainingSeconds != 300 {
		t.Fatalf("alert must report the worst state: %+v", alpha)
	}
	// Nothing healthy serves the model, so both alerts say members are affected; the disabled deployment never counts.
	for _, a := range got {
		if !a.MembersAffected || len(a.Backups) != 0 {
			t.Fatalf("no healthy route left: %+v", a)
		}
	}

	// A healthy sibling protocol on the same account carries the model when the failure is per deployment.
	got = buildFlowAlerts(connReach(conns, map[string]DeploymentHealth{"a-chat": cool(HealthCooldown, 20), "b-chat": cool(HealthCooldown, 20)}, nil), connNames(conns), now, nil)
	for _, a := range got {
		if a.Connection == "a" && (a.MembersAffected || len(a.Backups) != 1 || a.Backups[0].Connection != "a") {
			t.Fatalf("same-account sibling should stand in: %+v", a)
		}
		if a.Connection == "b" && (a.MembersAffected || len(a.Backups) != 1 || a.Backups[0].Connection != "a") {
			t.Fatalf("other account should stand in: %+v", a)
		}
	}

	// A rejected credential stops every deployment on the account, so its siblings do not count.
	got = buildFlowAlerts(connReach(conns, map[string]DeploymentHealth{"a-chat": cool(HealthCredentialPaused, 300), "b-chat": cool(HealthCooldown, 20)}, nil), connNames(conns), now, nil)
	for _, a := range got {
		if a.Connection == "a" && (len(a.Backups) != 0 || !a.MembersAffected) {
			t.Fatalf("paused account siblings must not count: %+v", a)
		}
	}
}

// connReach builds the routing rule from accounts the way the gateway builds it
// from its route snapshot.
func connReach(conns []Connection, health map[string]DeploymentHealth, slots []modelSlot) *routeReach {
	var routes []reachRoute
	for _, c := range conns {
		for _, d := range c.Deployments {
			routes = append(routes, reachRoute{ID: d.ID, Account: c.ID, Name: c.Name, Model: d.PublicModel, Enabled: d.Enabled})
		}
	}
	return newRouteReach(routes, health, slots)
}

func connNames(conns []Connection) map[string]string {
	names := map[string]string{}
	for _, c := range conns {
		names[c.ID] = c.Name
	}
	return names
}

func TestFlowOutcome(t *testing.T) {
	for _, tc := range []struct {
		row  meter.Row
		want string
	}{
		{meter.Row{Status: "denied"}, "unsent"},
		{meter.Row{Status: "error"}, "unsent"},
		{meter.Row{Status: "aborted"}, "unsent"},
		{meter.Row{Status: "unknown"}, "error"},   // a crash during the call: the provider may have it
		{meter.Row{Status: "pending"}, "running"}, // its call is recorded when it ends
		{meter.Row{Status: "pending", Attempts: []meter.Attempt{{ConnectionID: "a", Status: "error"}}}, "running"},
		{meter.Row{Status: "error", Attempts: []meter.Attempt{{ConnectionID: "a", Status: "error"}}}, "error"},
		{meter.Row{Status: "unknown", Attempts: []meter.Attempt{{ConnectionID: "a", Status: "error"}}}, "error"},
		{meter.Row{Status: "ok", Attempts: []meter.Attempt{{ConnectionID: "a", Status: "ok"}}}, "ok"},
	} {
		if got := flowOutcome(tc.row); got != tc.want {
			t.Fatalf("flowOutcome(%+v) = %q, want %q", tc.row, got, tc.want)
		}
	}
}

// A provider that has only running requests has not answered any yet.
func TestServedByLeavesOutRunningRequests(t *testing.T) {
	conns := []Connection{{ID: "a", Name: "First"}, {ID: "b", Name: "Second"}}
	got := servedBy([]flowRow{{Connection: "a", Outcome: "ok", Calls: 3}, {Connection: "a", Outcome: "running", Calls: 2}, {Connection: "b", Outcome: "running", Calls: 1}}, conns)
	if want := []flowProvider{{"First", 3}}; !slices.Equal(got, want) {
		t.Errorf("served by %v, want %v", got, want)
	}
}

func TestFlowStatsWindowsAndFinalFailure(t *testing.T) {
	t.Parallel()
	e := setup(t)
	// The window filter runs in SQL when a store is attached.
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	for _, row := range []meter.Row{
		{Time: now.Add(-2 * time.Hour), RequestID: "recent-fail", User: "bob", Capability: "model:m", RequestedModel: "m", Status: "error",
			Attempts: []meter.Attempt{{ConnectionID: "x", Status: "error"}, {ConnectionID: "y", Status: "error"}}},
		{Time: now.Add(-3 * 24 * time.Hour), RequestID: "days-ago", User: "bob", Capability: "model:m", RequestedModel: "m", Status: "ok",
			Attempts: []meter.Attempt{{ConnectionID: "y", Status: "ok"}}},
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	statsSession(t, e)
	count := func(window string) (calls int, last flowRow) {
		var got flowStatsResult
		getStats(t, e, "flows?window="+window, "alice", "", 200, &got)
		for _, f := range got.Flows {
			calls += f.Calls
			last = f
		}
		return calls, last
	}
	if calls, f := count("24h"); calls != 1 || f.Outcome != "error" || f.Connection != "y" {
		t.Fatalf("24h should hold only the final failure on y: %d %+v", calls, f)
	}
	if calls, _ := count("7d"); calls != 2 {
		t.Fatalf("7d should hold both requests, got %d", calls)
	}
}

func TestFlowStatsRangeInsteadOfWindow(t *testing.T) {
	t.Parallel()
	e := setup(t)
	addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
	})
	addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	// A live request trips the breaker on provider-a and fails over to provider-b.
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer kb")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	if w.Code != 200 {
		t.Fatalf("failover request: HTTP %d: %s", w.Code, w.Body)
	}
	for _, row := range []meter.Row{
		{Time: time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC), RequestID: "before", User: "bob", Capability: "model:pool", RequestedModel: "pool", Status: "ok",
			Attempts: []meter.Attempt{{ConnectionID: "old", Status: "ok"}}},
		{Time: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), RequestID: "in-range", User: "bob", Capability: "model:pool", RequestedModel: "pool", Status: "ok",
			Attempts: []meter.Attempt{{ConnectionID: "in", Status: "ok"}}},
		{Time: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), RequestID: "after", User: "bob", Capability: "model:pool", RequestedModel: "pool", Status: "ok",
			Attempts: []meter.Attempt{{ConnectionID: "late", Status: "ok"}}},
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	statsSession(t, e)

	var got struct {
		flowStatsResult
		Window string `json:"window"`
	}
	getStats(t, e, "flows?from=2026-12-01&to=2026-12-03", "alice", "", 200, &got)
	if len(got.Flows) != 1 || got.Flows[0].Calls != 1 || got.Flows[0].Connection != "in" {
		t.Fatalf("only the rows inside the range count: %+v", got.Flows)
	}
	if got.Window != "" {
		t.Fatalf("a range answers without a window name: %q", got.Window)
	}
	if len(got.Alerts) != 1 || got.Alerts[0].State != HealthCooldown || got.Alerts[0].RemainingSeconds <= 0 {
		t.Fatalf("alerts describe the current moment, not the range: %+v", got.Alerts)
	}

	for _, query := range []string{
		"flows?window=7d&from=2026-12-01&to=2026-12-03",
		"flows?from=2026-12-01",
		"flows?to=2026-12-03",
		"flows?from=2026-12-03&to=2026-12-01",
		"flows?from=2026-12-01&to=nonsense",
		"flows?window=1y&from=2026-12-01&to=2026-12-03",
	} {
		getStats(t, e, query, "alice", "", 400, nil)
	}

	var monthly flowStatsResult
	getStats(t, e, "flows", "alice", "", 200, &monthly)
	if len(monthly.Flows) != 3 {
		t.Fatalf("without parameters the window is still the month: %+v", monthly.Flows)
	}
	getStats(t, e, "flows?window=24h", "alice", "", 200, &monthly)
	if len(monthly.Flows) != 1 || monthly.Flows[0].Connection == "in" {
		t.Fatalf("a window still answers on its own: %+v", monthly.Flows)
	}
}

func TestServedByGroupsAccountsOfOneProvider(t *testing.T) {
	t.Parallel()
	openai, custom := "openai", "custom-lab"
	conns := []Connection{
		{ID: "c1", Name: "Team key", ProviderID: &openai},
		{ID: "c2", Name: "Backup key", ProviderID: &openai},
		{ID: "c3", Name: "Lab", ProviderID: &custom},
		{ID: "c4", Name: "Idle", ProviderID: &custom},
		{ID: "c5", Name: "Old account"},
	}
	flows := []flowRow{
		{Connection: "c1", Outcome: "ok", Calls: 3},
		{Connection: "c2", Outcome: "error", Calls: 2},
		{Connection: "", Outcome: "unsent", Calls: 9},
		{Connection: "gone", Outcome: "ok", Calls: 7},
	}
	got := servedBy(flows, conns)
	if len(got) != 1 || got[0].Calls != 5 || got[0].Name != "OpenAI" {
		t.Fatalf("two accounts of one provider are one provider: %+v", got)
	}
	flows = append(flows, flowRow{Connection: "c3", Outcome: "ok", Calls: 1}, flowRow{Connection: "c5", Outcome: "ok", Calls: 5})
	got = servedBy(flows, conns)
	want := []flowProvider{{"Old account", 5}, {"OpenAI", 5}, {"Lab", 1}} // ties by name
	if len(got) != len(want) {
		t.Fatalf("served by: %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("served by: got %+v, want %+v", got, want)
		}
	}
}

func TestPausedProviderAndDisabledModelSurfaceFlowAlertsAndProbeHealth(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	conns := []Connection{
		{
			ID:   "demo-anthropic",
			Name: "Demo Anthropic Primary",
			Deployments: []Deployment{
				{ID: "dep-sonnet", Protocol: "anthropic", PublicModel: "demo-sonnet-4-5", Enabled: false},
				{ID: "dep-haiku", Protocol: "anthropic", PublicModel: "demo-haiku-4-5", Enabled: false},
			},
		},
		{
			ID:   "demo-openai",
			Name: "Demo OpenAI Backup",
			Deployments: []Deployment{
				{ID: "dep-gpt5", Protocol: "openai-chat", PublicModel: "demo-gpt-5", Enabled: true},
			},
		},
	}
	slots := []modelSlot{{Name: "tollarch/coding", PrimaryModel: "demo-sonnet-4-5", FallbackModels: []string{"demo-gpt-5"}}}
	alerts := buildFlowAlerts(connReach(conns, nil, slots), connNames(conns), now, nil)
	if len(alerts) != 2 {
		t.Fatalf("expected 2 alerts for paused provider models, got %d: %+v", len(alerts), alerts)
	}
	if alerts[0].Connection != "demo-anthropic" || alerts[0].Model != "demo-haiku-4-5" || alerts[0].State != "disabled" || !alerts[0].DirectFails {
		t.Fatalf("unexpected haiku paused alert: %+v", alerts[0])
	}
	if alerts[1].Connection != "demo-anthropic" || alerts[1].Model != "demo-sonnet-4-5" || alerts[1].State != "disabled" || !alerts[1].DirectFails || !alerts[1].MembersAffected {
		t.Fatalf("unexpected sonnet paused alert: %+v", alerts[1])
	}
	if len(alerts[1].FixedNames) != 1 || alerts[1].FixedNames[0] != (fixedNameReach{Name: "tollarch/coding", ServedBy: "demo-gpt-5"}) {
		t.Fatalf("expected fixed name fallback impact on paused alert, got %+v", alerts[1].FixedNames)
	}

	// Enabled route failing a manual probe with 401 enters credential_paused in RouterHealth.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid api key"}`))
	}))
	defer up.Close()
	e := setup(t)
	c := testChannel(up.URL)
	c.Enabled, c.CredentialEnv = true, ""
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	code, _, _ := e.do("POST", "/admin/api/channels/east/probe", "ka", nil)
	if code != http.StatusBadGateway {
		t.Fatalf("expected 502 on failed probe, got %d", code)
	}
	if h := e.g.RouterHealth()["east"]; h.State != HealthCredentialPaused {
		t.Fatalf("expected enabled route probe 401 to mark HealthCredentialPaused, got %+v", h)
	}
}
