package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestRouteReachNamesWhichRequestsFail(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	cool := DeploymentHealth{State: HealthCooldown, CooldownUntil: now.Add(time.Minute), Reason: "rate_limited", LastHTTPStatus: 429}
	route := func(id, account, model string) reachRoute {
		return reachRoute{ID: id, Account: account, Name: account, Model: model, Enabled: true}
	}
	routes := []reachRoute{route("alpha-1", "a", "alpha"), route("beta-1", "b", "beta"), route("gamma-1", "c", "gamma")}
	slots := []modelSlot{{Name: "tollarch/coding", PrimaryModel: "alpha", FallbackModels: []string{"beta"}}}
	alertFor := func(alerts []flowAlert, model string) flowAlert {
		t.Helper()
		for _, a := range alerts {
			if a.Model == model {
				return a
			}
		}
		t.Fatalf("no alert for %s in %+v", model, alerts)
		return flowAlert{}
	}

	// The fixed name is served by its backup; a direct call to the primary has no backup.
	reach := newRouteReach(routes, map[string]DeploymentHealth{"alpha-1": cool}, slots)
	alerts := buildFlowAlerts(reach, nil, now, nil)
	a := alertFor(alerts, "alpha")
	if len(alerts) != 1 || !a.DirectFails || len(a.FixedNames) != 1 || a.FixedNames[0] != (fixedNameReach{"tollarch/coding", "beta"}) ||
		!a.MembersAffected || len(a.Backups) != 0 || a.State != HealthCooldown || a.RemainingSeconds != 60 {
		t.Fatalf("fixed name on its backup, direct calls failing: %+v", alerts)
	}
	if reach.servedBy(slots[0]) != "beta" {
		t.Fatal("the fixed name must be answered by its backup")
	}

	// With the backup cooling too, requests through the fixed name fail.
	reach = newRouteReach(routes, map[string]DeploymentHealth{"alpha-1": cool, "beta-1": cool}, slots)
	a = alertFor(buildFlowAlerts(reach, nil, now, nil), "alpha")
	if len(a.FixedNames) != 1 || a.FixedNames[0] != (fixedNameReach{"tollarch/coding", ""}) || !a.MembersAffected {
		t.Fatalf("fixed name without a serving model: %+v", a)
	}
	// Cooling the backup alone leaves the fixed name on its primary: nothing fails.
	reach = newRouteReach(routes, map[string]DeploymentHealth{"beta-1": cool}, slots)
	if a = alertFor(buildFlowAlerts(reach, nil, now, nil), "beta"); !a.DirectFails || len(a.FixedNames) != 0 {
		t.Fatalf("a cooling backup only stops direct calls: %+v", a)
	}

	// Dispatch does not pass over a model without a route once an earlier one only rests.
	chain := []modelSlot{{Name: "tollarch/coding", PrimaryModel: "alpha", FallbackModels: []string{"beta", "gamma"}}}
	off := slices.Clone(routes)
	off[1].Enabled = false
	if by := newRouteReach(off, map[string]DeploymentHealth{"alpha-1": cool}, chain).servedBy(chain[0]); by != "" {
		t.Fatalf("a disabled backup after a cooling primary ends the request, got %q", by)
	}
	off[0].Enabled = false
	if by := newRouteReach(off, nil, chain).servedBy(chain[0]); by != "gamma" {
		t.Fatalf("the first model with a route starts the request, got %q", by)
	}

	// Another account serving the model: nobody is affected, and the route state agrees.
	withSibling := append([]reachRoute{route("alpha-2", "c", "alpha")}, routes...)
	reach = newRouteReach(withSibling, map[string]DeploymentHealth{"alpha-1": cool}, slots)
	if a = alertFor(buildFlowAlerts(reach, nil, now, nil), "alpha"); a.DirectFails || len(a.FixedNames) != 0 || a.MembersAffected ||
		len(a.Backups) != 1 || a.Backups[0].Connection != "c" {
		t.Fatalf("a standby account serves the model: %+v", a)
	}

	// A half-open route takes the next request: the route is ready and no alert says otherwise.
	reach = newRouteReach(routes, map[string]DeploymentHealth{"alpha-1": {State: HealthHalfOpen, ConsecutiveFails: 1}}, slots)
	if state, _ := reach.state(routes[0]); state != "ready" || len(buildFlowAlerts(reach, nil, now, nil)) != 0 {
		t.Fatalf("half-open route: state %q, alerts %+v", state, buildFlowAlerts(reach, nil, now, nil))
	}

	// A route stopped by its configuration is reported by the gateway, with its impact.
	broken := append([]reachRoute(nil), routes...)
	broken[0].Problem = "missing_credential"
	a = alertFor(buildFlowAlerts(newRouteReach(broken, nil, slots), nil, now, nil), "alpha")
	if a.State != "missing_credential" || !a.NeedsAdmin || !a.DirectFails || len(a.FixedNames) != 1 || a.FixedNames[0].ServedBy != "beta" {
		t.Fatalf("configuration problem: %+v", a)
	}
}

// The status page says a fixed name is served by its backup while the primary
// cools down; dispatch must then send the request there.
func TestFixedNameServedByBackupWhilePrimaryCools(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	alpha := slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
	})
	beta := slotRoute(t, e, "beta", 1_000_000, poolReply(chatAPI))
	slotRoute(t, e, "gamma", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)

	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	// The primary is cooling now: the next request is never sent to it and goes to the backup.
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	row := limitsLedgerEvent(t, e, w)
	if alpha.Load() != 1 || beta.Load() != 2 || row.Capability != "model:managed/beta" || row.RequestedModel != "tollarch/coding" {
		t.Fatalf("calls %d/%d, row %+v", alpha.Load(), beta.Load(), row)
	}
	// A direct call to the primary has no backup.
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", `{"model":"alpha","max_tokens":10,"messages":[{"role":"user","content":"test"}]}`, 503)
	if alpha.Load() != 1 {
		t.Fatal("a cooling route must not be called")
	}

	var flows flowStatsResult
	getStats(t, e, "flows?window=24h", "alice", "", 200, &flows)
	var events requestEvents
	getStats(t, e, "events", "alice", "", 200, &events)
	if len(flows.Alerts) != 1 || len(events.Alerts) != 1 {
		t.Fatalf("want one alert on both pages: %+v %+v", flows.Alerts, events.Alerts)
	}
	fa, ea := flows.Alerts[0], events.Alerts[0]
	want := []fixedNameReach{{"tollarch/coding", "beta"}}
	for _, got := range []struct {
		model         string
		state         HealthState
		direct, hurts bool
		fixed         []fixedNameReach
	}{{fa.Model, fa.State, fa.DirectFails, fa.MembersAffected, fa.FixedNames}, {ea.Model, ea.State, ea.DirectFails, ea.MembersAffected, ea.FixedNames}} {
		if got.model != "alpha" || got.state != HealthCooldown || !got.direct || !got.hurts || len(got.fixed) != 1 || got.fixed[0] != want[0] {
			t.Fatalf("alert must say the fixed name is on its backup and direct calls fail: %+v", got)
		}
	}
	var routes struct {
		ChannelStatus map[string]channelStatusEntry `json:"channel_status"`
	}
	limitsJSON(t, e, "/admin/api/channels", &routes)
	if routes.ChannelStatus["alpha"].State != "cooldown" || routes.ChannelStatus["beta"].State != "ready" {
		t.Fatalf("route state must agree with the alert: %+v", routes.ChannelStatus)
	}

	// With the first backup off, dispatch does not pass over it to the healthy third model.
	i := slices.IndexFunc(e.g.channels.snapshot(), func(c Channel) bool { return c.ID == "beta" })
	off := e.g.channels.snapshot()[i]
	off.Enabled = false
	if _, err := e.g.saveChannel(off, false); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 503)
	var after requestEvents // an absent served_by would keep the value of an earlier answer
	getStats(t, e, "events", "alice", "", 200, &after)
	i = slices.IndexFunc(after.Alerts, func(a requestAlert) bool { return a.Model == "alpha" })
	if i < 0 || !slices.Equal(after.Alerts[i].FixedNames, []fixedNameReach{{"tollarch/coding", ""}}) {
		t.Fatalf("the fixed name fails: %+v", after.Alerts)
	}
}

// A request that was never sent reads "not billed" on the status page, in the
// request record and in My usage, by one rule.
func TestUnsentRequestReadsTheSameEverywhere(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	now := time.Now().UTC()
	if err := e.g.Ledger.Record(meter.Row{Time: now.Add(-time.Minute), RequestID: "no-route", User: "bob", Capability: "model:managed/alpha",
		RequestedModel: "alpha", Status: "error", Error: "no vendor available: all deployments for \"alpha\" are temporarily unavailable", CostPending: true}); err != nil {
		t.Fatal(err)
	}
	e.g.Bus.Wait()
	var events requestEvents
	getStats(t, e, "events", "alice", "", 200, &events)
	if len(events.Events) != 1 || !events.Events[0].Unbilled || events.Events[0].Pending {
		t.Fatalf("status page: %+v", events.Events)
	}
	var audit struct {
		Rows []struct {
			RequestID string `json:"request_id"`
			Charge    string `json:"charge"`
		} `json:"rows"`
	}
	limitsJSON(t, e, "/admin/api/audit?request_id=no-route&limit=1", &audit)
	if len(audit.Rows) != 1 || audit.Rows[0].Charge != chargeNotBilled {
		t.Fatalf("request record: %+v", audit.Rows)
	}
	if got := memberCharge(mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]); got != chargeNotBilled {
		t.Fatalf("my usage: %q", got)
	}
}

func limitsJSON(t *testing.T, e *env, path string, out any) {
	t.Helper()
	w := limitsResponse(e, "GET", path, "alice", "", "")
	if w.Code != 200 {
		t.Fatalf("%s: HTTP %d %s", path, w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// The live block and the spend block count a request that switched to a backup
// and succeeded the same way: one request, not failed.
func TestLiveRequestsCountLikeTheOverview(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	for _, row := range []meter.Row{
		{Time: now.Add(-time.Minute), RequestID: "switched", User: "bob", Capability: "model:pool", Status: "ok", Attempts: []meter.Attempt{
			{ConnectionID: "a", Status: "error", HTTPStatus: 429}, {ConnectionID: "b", Status: "ok"}}},
		{Time: now.Add(-time.Minute), RequestID: "failed", User: "bob", Capability: "model:pool", Status: "error", Attempts: []meter.Attempt{
			{ConnectionID: "a", Status: "error", HTTPStatus: 500}}},
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	var live struct {
		liveStatsResult
		Requests []statsBucket `json:"requests"`
	}
	getStats(t, e, "upstreams?window=1h&bucket=1m", "alice", "", 200, &live)
	var requests, attempts statsBucket
	for i := range live.Requests {
		requests.Requests += live.Requests[i].Requests
		requests.Errors += live.Requests[i].Errors
		requests.Failovers += live.Requests[i].Failovers
		attempts.Requests += live.Overall[i].Requests
		attempts.Errors += live.Overall[i].Errors
	}
	if len(live.Requests) != 60 || requests != (statsBucket{2, 1, 1}) || attempts != (statsBucket{Requests: 3, Errors: 2}) {
		t.Fatalf("requests %+v, attempts %+v", requests, attempts)
	}
	w := limitsResponse(e, "GET", "/admin/api/overview?from="+now.Format("2006-01-02")+"&to="+now.Format("2006-01-02"), "alice", "", "")
	var overview struct{ Calls, Errors int }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &overview) != nil || overview.Calls != requests.Requests || overview.Errors != requests.Errors {
		t.Fatalf("overview %d %+v: %s", w.Code, overview, w.Body)
	}
}
