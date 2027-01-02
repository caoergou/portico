package gateway

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

type overviewGroupTotalsResp struct {
	ByGroupIncomplete *bool              `json:"by_group_incomplete"`
	Calls             int                `json:"calls"`
	Cost              map[string]float64 `json:"cost"`
	PendingCostRows   int                `json:"pending_cost_rows"`
	ByGroup           []struct {
		Group           string             `json:"group"`
		People          int                `json:"people"`
		Calls           int                `json:"calls"`
		Cost            map[string]float64 `json:"cost"`
		PendingCostRows int                `json:"pending_cost_rows"`
	} `json:"by_group"`
}

func overviewDayQuery(now time.Time) string {
	day := now.UTC().Format(dayLayout)
	return "from=" + day + "&to=" + day
}

func createTestServiceAccount(t *testing.T, e *env, name string, groups []string) access.ServiceAccount {
	t.Helper()
	rawGroups, err := json.Marshal(groups)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"revision":0,"name":%q,"owner":"alice","groups":%s}`, name, rawGroups)
	w := limitsRequest(t, e, http.MethodPost, svcPath, "alice", "", body, http.StatusCreated)
	return svcJSON[access.ServiceAccount](t, w)
}

func recordOverviewModelRow(t *testing.T, e *env, at time.Time, id, user string, kind, team *string, usd float64) {
	t.Helper()
	micros := int64(math.Round(usd * 1e6))
	dims := []meter.Dim{
		{Dim: "input_tokens", Quantity: 10, Currency: "USD", Cost: usd, PriceStatus: "known"},
		{Dim: "output_tokens", Quantity: 5, Currency: "USD", PriceStatus: "known"},
	}
	if err := e.g.Ledger.RecordDurable(meter.Row{
		Time: at.UTC(), RequestID: id, User: user, PrincipalKind: kind, BillingGroupID: team,
		Capability: "model:managed/chat", RequestedModel: "chat", Status: "ok",
		Microdollars: &micros, Currency: "USD", PriceSource: "rate_card", Dims: dims,
		Attempts: []meter.Attempt{{ConnectionID: "conn-a", Status: "ok", HTTPStatus: 200, Dims: dims}},
	}); err != nil {
		t.Fatal(err)
	}
}

func fetchOverviewGroups(t *testing.T, e *env, now time.Time) overviewGroupTotalsResp {
	t.Helper()
	w := limitsRequest(t, e, http.MethodGet, "/admin/api/overview?"+overviewDayQuery(now), "alice", "", "", http.StatusOK)
	return svcJSON[overviewGroupTotalsResp](t, w)
}

func fetchFlows(t *testing.T, e *env, now time.Time) flowStatsResult {
	t.Helper()
	w := limitsRequest(t, e, http.MethodGet, "/admin/api/stats/flows?"+overviewDayQuery(now), "alice", "", "", http.StatusOK)
	return svcJSON[flowStatsResult](t, w)
}

func assertUSDNear(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s: got %.9f, want %.9f", label, got, want)
	}
}

func TestOverviewMemberAndServiceAccountSameGroup(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	svc := createTestServiceAccount(t, e, "Weekly report", []string{"admins", "eng"})
	svcKind, humanKind := access.PrincipalKindService, "human"

	// Neither record carries a billing group, so both resolve via the shared directory lookup.
	recordOverviewModelRow(t, e, now.Add(-2*time.Minute), "req-bob", "bob", &humanKind, nil, 0.25)
	recordOverviewModelRow(t, e, now.Add(-time.Minute), "req-svc", svc.ID, &svcKind, nil, 0.40)

	flows := fetchFlows(t, e, now)
	if len(flows.Flows) != 2 {
		t.Fatalf("want 2 flows, got %+v", flows.Flows)
	}
	seen := map[string]flowRow{}
	for _, f := range flows.Flows {
		seen[f.User] = f
	}
	if f := seen["bob"]; f.Group != "eng" || f.GroupUnknown {
		t.Fatalf("member flow = %+v, want group=eng", f)
	}
	if f := seen[svc.ID]; f.Group != "eng" || f.GroupUnknown || f.ServiceAccount == nil || f.ServiceAccount.Name != "Weekly report" {
		t.Fatalf("service account flow = %+v, want group=eng via non-admin flowGroup rule", f)
	}

	ov := fetchOverviewGroups(t, e, now)
	found := false
	for _, g := range ov.ByGroup {
		if g.Group == "eng" {
			found = true
			if g.Calls != 2 {
				t.Fatalf("by_group[eng].calls = %d, want 2", g.Calls)
			}
			assertUSDNear(t, "by_group[eng].cost.USD", g.Cost["USD"], 0.65)
		}
	}
	if !found {
		t.Fatalf("eng missing from by_group: %+v", ov.ByGroup)
	}
}

func TestOverviewRecordedBillingGroupOverridesCurrentGroup(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	svc := createTestServiceAccount(t, e, "Nightly sync", []string{"eng"})
	svcKind, humanKind := access.PrincipalKindService, "human"
	design, retired := "design", "retired-team"

	// Recorded billing groups override current directory groups; records without one fall back.
	recordOverviewModelRow(t, e, now.Add(-5*time.Minute), "bob-recorded", "bob", &humanKind, &design, 0.30)
	recordOverviewModelRow(t, e, now.Add(-4*time.Minute), "bob-fallback", "bob", &humanKind, nil, 0.10)
	recordOverviewModelRow(t, e, now.Add(-3*time.Minute), "svc-recorded", svc.ID, &svcKind, &design, 0.50)
	recordOverviewModelRow(t, e, now.Add(-2*time.Minute), "svc-fallback", svc.ID, &svcKind, nil, 0.20)
	recordOverviewModelRow(t, e, now.Add(-time.Minute), "svc-retired", svc.ID, &svcKind, &retired, 0.15)

	flows := fetchFlows(t, e, now)
	byUserGroup := map[[2]string]flowRow{}
	for _, f := range flows.Flows {
		if f.GroupUnknown {
			t.Fatalf("unexpected group_unknown on %+v", f)
		}
		byUserGroup[[2]string{f.User, f.Group}] = f
	}
	for key, wantUSD := range map[[2]string]float64{
		{"bob", "design"}: 0.30, {"bob", "eng"}: 0.10,
		{svc.ID, "design"}: 0.50, {svc.ID, "eng"}: 0.20, {svc.ID, retired}: 0.15,
	} {
		f, ok := byUserGroup[key]
		if !ok || f.Calls != 1 {
			t.Fatalf("missing flow %v in %+v", key, flows.Flows)
		}
		assertUSDNear(t, fmt.Sprintf("flow %v USD", key), f.USD, wantUSD)
	}

	ov := fetchOverviewGroups(t, e, now)
	gotGroups := map[string]struct {
		calls int
		usd   float64
	}{}
	for _, g := range ov.ByGroup {
		gotGroups[g.Group] = struct {
			calls int
			usd   float64
		}{g.Calls, g.Cost["USD"]}
	}
	for name, want := range map[string]struct {
		calls int
		usd   float64
	}{"design": {2, 0.80}, "eng": {2, 0.30}, retired: {1, 0.15}} {
		if gotGroups[name].calls != want.calls {
			t.Fatalf("by_group[%s] = %+v, want %d calls", name, gotGroups[name], want.calls)
		}
		assertUSDNear(t, "by_group["+name+"].cost.USD", gotGroups[name].usd, want.usd)
	}
}

func TestOverviewServiceAccountWithoutGroup(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	svc := createTestServiceAccount(t, e, "Ungrouped bot", []string{})
	svcKind := access.PrincipalKindService
	recordOverviewModelRow(t, e, now.Add(-time.Minute), "req-ungrouped", svc.ID, &svcKind, nil, 0.30)

	flows := fetchFlows(t, e, now)
	if len(flows.Flows) != 1 {
		t.Fatalf("want 1 flow, got %+v", flows.Flows)
	}
	f := flows.Flows[0]
	if f.Group != "" || f.GroupUnknown {
		t.Fatalf("ungrouped service account flow = %+v, want empty group with group_unknown=false", f)
	}
	if f.ServiceAccount == nil || f.ServiceAccount.Name != "Ungrouped bot" || f.ServiceAccount.Deleted {
		t.Fatalf("service_account metadata = %+v", f.ServiceAccount)
	}

	ov := fetchOverviewGroups(t, e, now)
	if ov.ByGroupIncomplete == nil || *ov.ByGroupIncomplete != false {
		t.Fatalf("by_group_incomplete should be false for a known absence of group membership")
	}
	assertUSDNear(t, "overview.cost.USD", ov.Cost["USD"], 0.30)
	for _, g := range ov.ByGroup {
		if g.Calls != 0 || g.Cost["USD"] != 0 {
			t.Fatalf("ungrouped service account leaked into by_group: %+v", g)
		}
	}
}

func TestOverviewDeletedServiceAccount(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	svc := createTestServiceAccount(t, e, "Old worker", []string{"eng"})
	svcKind, eng := access.PrincipalKindService, "eng"
	recordOverviewModelRow(t, e, now.Add(-3*time.Minute), "req-del-unattributed", svc.ID, &svcKind, nil, 0.22)
	recordOverviewModelRow(t, e, now.Add(-2*time.Minute), "req-del-legacy-kind", svc.ID, nil, nil, 0.08)
	recordOverviewModelRow(t, e, now.Add(-time.Minute), "req-del-recorded", svc.ID, &svcKind, &eng, 0.15)

	// Remove the service account to simulate a deleted account.
	execOverviewSQL(t, e, `DELETE FROM service_accounts WHERE id = ?`, svc.ID)
	execOverviewSQL(t, e, `DELETE FROM principals WHERE id = ?`, svc.ID)

	flows := fetchFlows(t, e, now)
	byGroup := map[string]flowRow{}
	for _, f := range flows.Flows {
		byGroup[f.Group] = f
	}
	if f, ok := byGroup[""]; !ok || f.GroupUnknown || f.Calls != 2 || f.ServiceAccount == nil || !f.ServiceAccount.Deleted {
		t.Fatalf("deleted service account unattributed flow = %+v, want group='', group_unknown=false, calls=2, deleted=true", f)
	}
	assertUSDNear(t, "deleted unattributed flow USD", byGroup[""].USD, 0.30)
	if f, ok := byGroup["eng"]; !ok || f.GroupUnknown || f.Calls != 1 || f.ServiceAccount == nil || !f.ServiceAccount.Deleted {
		t.Fatalf("deleted service account recorded flow = %+v, want group=eng, group_unknown=false", f)
	}

	ov := fetchOverviewGroups(t, e, now)
	assertUSDNear(t, "overview.cost.USD", ov.Cost["USD"], 0.45)
	for _, g := range ov.ByGroup {
		if g.Group == "eng" {
			if g.Calls != 1 {
				t.Fatalf("by_group[eng].calls = %d, want 1", g.Calls)
			}
			assertUSDNear(t, "by_group[eng].cost.USD", g.Cost["USD"], 0.15)
		} else if g.Calls != 0 {
			t.Fatalf("unexpected group calls: %+v", g)
		}
	}
}

func TestOverviewUnreadableServiceAccountStore(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) (*env, time.Time, string) {
		t.Helper()
		e := limitsFixture(t)
		now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		e.g.SetRouterClock(func() time.Time { return now })
		svc := createTestServiceAccount(t, e, "Report job", []string{"eng"})
		svcKind, humanKind, design := access.PrincipalKindService, "human", "design"
		recordOverviewModelRow(t, e, now.Add(-3*time.Minute), "req-bob", "bob", &humanKind, nil, 0.10)
		recordOverviewModelRow(t, e, now.Add(-2*time.Minute), "req-svc-no-team", svc.ID, &svcKind, nil, 0.25)
		recordOverviewModelRow(t, e, now.Add(-time.Minute), "req-svc-team", svc.ID, &svcKind, &design, 0.35)
		return e, now, svc.ID
	}

	t.Run("missing service_accounts table marks flows unknown", func(t *testing.T) {
		t.Parallel()
		e, now, svcID := seed(t)
		execOverviewSQL(t, e, `ALTER TABLE service_accounts RENAME TO service_accounts_away`)
		t.Cleanup(func() { execOverviewSQL(t, e, `ALTER TABLE service_accounts_away RENAME TO service_accounts`) })

		flows := fetchFlows(t, e, now)
		if len(flows.Flows) != 3 {
			t.Fatalf("want 3 flows, got %+v", flows.Flows)
		}
		var sawBob, sawUnknown, sawRecorded bool
		for _, f := range flows.Flows {
			switch {
			case f.User == "bob":
				sawBob = true
				if f.Group != "eng" || f.GroupUnknown {
					t.Fatalf("member flow affected by service_accounts outage: %+v", f)
				}
			case f.User == svcID && f.Group == "design":
				sawRecorded = true
				if f.GroupUnknown {
					t.Fatalf("recorded billing group should not be unknown: %+v", f)
				}
			case f.User == svcID && f.Group == "":
				sawUnknown = true
				if !f.GroupUnknown {
					t.Fatalf("unreadable service account store must set group_unknown=true, got %+v", f)
				}
			default:
				t.Fatalf("unexpected flow: %+v", f)
			}
		}
		if !sawBob || !sawUnknown || !sawRecorded {
			t.Fatalf("missing expected flows: bob=%v unknown=%v recorded=%v", sawBob, sawUnknown, sawRecorded)
		}
	})

	t.Run("damaged service account groups_json marks flows unknown and stays out of by_group", func(t *testing.T) {
		t.Parallel()
		e, now, svcID := seed(t)
		execOverviewSQL(t, e, `UPDATE principals SET groups_json = '{' WHERE id = ?`, svcID)

		flows := fetchFlows(t, e, now)
		var sawUnknown bool
		for _, f := range flows.Flows {
			if f.User == svcID && f.Group == "" {
				sawUnknown = true
				if !f.GroupUnknown {
					t.Fatalf("damaged service account groups_json must set group_unknown=true, got %+v", f)
				}
			}
		}
		if !sawUnknown {
			t.Fatalf("missing unknown flow for service account: %+v", flows.Flows)
		}

		ov := fetchOverviewGroups(t, e, now)
		if ov.ByGroupIncomplete == nil || *ov.ByGroupIncomplete != true {
			t.Fatalf("by_group_incomplete should be true for a failure to read group membership")
		}
		assertUSDNear(t, "overview.cost.USD", ov.Cost["USD"], 0.70)
		for _, g := range ov.ByGroup {
			switch g.Group {
			case "eng":
				if g.Calls != 1 {
					t.Fatalf("by_group[eng].calls = %d, want 1", g.Calls)
				}
				assertUSDNear(t, "by_group[eng].cost.USD", g.Cost["USD"], 0.10)
			case "design":
				if g.Calls != 1 {
					t.Fatalf("by_group[design].calls = %d, want 1", g.Calls)
				}
				assertUSDNear(t, "by_group[design].cost.USD", g.Cost["USD"], 0.35)
			default:
				if g.Calls != 0 {
					t.Fatalf("unexpected group calls: %+v", g)
				}
			}
		}
	})
}

func TestOverviewByGroupPlusUngroupedEqualsTotal(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	e.g.Cfg.Users["solo"] = config.User{Name: "Solo Member"}
	svcEng := createTestServiceAccount(t, e, "Eng worker", []string{"eng"})
	svcNone := createTestServiceAccount(t, e, "Standalone bot", []string{})
	svcDeleted := createTestServiceAccount(t, e, "Gone bot", []string{"design"})
	execOverviewSQL(t, e, `DELETE FROM service_accounts WHERE id = ?`, svcDeleted.ID)
	execOverviewSQL(t, e, `DELETE FROM principals WHERE id = ?`, svcDeleted.ID)

	humanKind, svcKind, design := "human", access.PrincipalKindService, "design"

	// Grouped requests: bob (eng fallback + pending), bob (design recorded), svcEng (eng + design), admin probe.
	recordOverviewModelRow(t, e, now.Add(-10*time.Minute), "r1", "bob", &humanKind, nil, 0.20)
	if err := e.g.Ledger.RecordDurable(meter.Row{
		Time: now.Add(-9 * time.Minute), RequestID: "r2", User: "bob", PrincipalKind: &humanKind,
		Capability: "model:managed/chat", RequestedModel: "chat", Status: "aborted", CostPending: true,
		Dims:     []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "USD", Cost: 0.03, PriceStatus: "known"}},
		Attempts: []meter.Attempt{{ConnectionID: "conn-a", Status: "error"}},
	}); err != nil {
		t.Fatal(err)
	}
	recordOverviewModelRow(t, e, now.Add(-8*time.Minute), "r3", "bob", &humanKind, &design, 0.15)
	recordOverviewModelRow(t, e, now.Add(-7*time.Minute), "r4", svcEng.ID, &svcKind, nil, 0.30)
	recordOverviewModelRow(t, e, now.Add(-6*time.Minute), "r5", svcEng.ID, &svcKind, &design, 0.25)
	probeMicros := int64(500_000)
	if err := e.g.Ledger.RecordDurable(meter.Row{
		Time: now.Add(-5 * time.Minute), RequestID: "r-probe", User: "alice", PrincipalKind: &humanKind,
		Capability: meter.ProbeCapability + "dep", Status: "ok", Microdollars: &probeMicros, Currency: "USD", PriceSource: "rate_card",
	}); err != nil {
		t.Fatal(err)
	}

	// Ungrouped requests: member without a group (+ pending), service account without a group, deleted service account.
	recordOverviewModelRow(t, e, now.Add(-4*time.Minute), "u1", "solo", &humanKind, nil, 0.12)
	if err := e.g.Ledger.RecordDurable(meter.Row{
		Time: now.Add(-3 * time.Minute), RequestID: "u2", User: "solo", PrincipalKind: &humanKind,
		Capability: "model:managed/chat", RequestedModel: "chat", Status: "unknown", CostPending: true,
		Dims:     []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "USD", Cost: 0.04, PriceStatus: "known"}},
		Attempts: []meter.Attempt{{ConnectionID: "conn-a", Status: "error"}},
	}); err != nil {
		t.Fatal(err)
	}
	recordOverviewModelRow(t, e, now.Add(-2*time.Minute), "u3", svcNone.ID, &svcKind, nil, 0.18)
	recordOverviewModelRow(t, e, now.Add(-time.Minute), "u4", svcDeleted.ID, &svcKind, nil, 0.09)

	const (
		ungroupedCalls   = 4
		ungroupedUSD     = 0.12 + 0.04 + 0.18 + 0.09
		ungroupedPending = 1
	)

	ov := fetchOverviewGroups(t, e, now)
	var groupedCalls, groupedPending int
	var groupedUSD float64
	for _, g := range ov.ByGroup {
		groupedCalls += g.Calls
		groupedPending += g.PendingCostRows
		groupedUSD += g.Cost["USD"]
	}
	if groupedCalls+ungroupedCalls != ov.Calls {
		t.Fatalf("by_group calls (%d) + ungrouped (%d) != total (%d)", groupedCalls, ungroupedCalls, ov.Calls)
	}
	assertUSDNear(t, "by_group USD + ungrouped USD == overview.cost.USD", groupedUSD+ungroupedUSD, ov.Cost["USD"])
	if groupedPending+ungroupedPending != ov.PendingCostRows {
		t.Fatalf("by_group pending (%d) + ungrouped (%d) != total (%d)", groupedPending, ungroupedPending, ov.PendingCostRows)
	}

	// Flow totals for grouped and ungrouped model requests agree with the overview.
	flows := fetchFlows(t, e, now)
	var flowGroupedUSD, flowUngroupedUSD float64
	for _, f := range flows.Flows {
		if f.GroupUnknown {
			t.Fatalf("unexpected group_unknown flow: %+v", f)
		}
		if f.Group == "" {
			flowUngroupedUSD += f.USD
		} else {
			flowGroupedUSD += f.USD
		}
	}
	assertUSDNear(t, "flows grouped USD == by_group USD", flowGroupedUSD, groupedUSD)
	assertUSDNear(t, "flows ungrouped USD == ungrouped USD", flowUngroupedUSD, ungroupedUSD)
}

// A caller whose rows disagree about the kind lands in the same group in the
// flow map and in by_group: both take one kind per caller.
func TestOverviewAndFlowsAgreeWhenRowsDisagreeOnKind(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	svcKind, design := access.PrincipalKindService, "design"
	recordOverviewModelRow(t, e, now.Add(-5*time.Minute), "bob-no-kind", "bob", nil, nil, 1)
	recordOverviewModelRow(t, e, now.Add(-4*time.Minute), "bob-service", "bob", &svcKind, &design, 2)

	flowCalls := map[string]int{}
	for _, f := range fetchFlows(t, e, now).Flows {
		flowCalls[f.Group] += f.Calls
	}
	groupCalls := map[string]int{}
	for _, g := range fetchOverviewGroups(t, e, now).ByGroup {
		if g.Calls > 0 {
			groupCalls[g.Group] = g.Calls
		}
	}
	// The row without a kind falls back to the caller's current group as a
	// service account that no longer exists: no group in either answer.
	if flowCalls["design"] != 1 || flowCalls[""] != 1 || len(flowCalls) != 2 {
		t.Fatalf("flows = %v, want one call under design and one under no group", flowCalls)
	}
	if groupCalls["design"] != 1 || len(groupCalls) != 1 {
		t.Fatalf("by_group = %v, want one call under design only", groupCalls)
	}
	for group, calls := range flowCalls {
		if group != "" && groupCalls[group] != calls {
			t.Fatalf("group %q: flows have %d calls, by_group has %d (flows %v, by_group %v)", group, calls, groupCalls[group], flowCalls, groupCalls)
		}
	}
	for group, calls := range groupCalls {
		if flowCalls[group] != calls {
			t.Fatalf("group %q: by_group has %d calls, flows have %d (flows %v, by_group %v)", group, calls, flowCalls[group], flowCalls, groupCalls)
		}
	}
}

func TestOverviewPartiallyReadableMemberGroups(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		e.g.SetRouterClock(func() time.Time { return now })
		e.g.Cfg.OIDC = &config.OIDC{GroupsClaim: "groups", GroupMap: map[string]string{"staff": "eng"}}
		if ok, err := e.g.Access.EnsureUser("erin", "", "", []string{"admins"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		execOverviewSQL(t, e, `INSERT INTO oidc_group_claims (user_id, claims_json) VALUES ('erin','["staff"]')`)
		human, design := "human", "design"
		recordOverviewModelRow(t, e, now.Add(-time.Minute), "group-known", "erin", &human, &design, .30)
		recordOverviewModelRow(t, e, now.Add(-2*time.Minute), "group-legacy", "erin", &human, nil, .40)
		check := func(broken bool) {
			t.Helper()
			got := fetchOverviewGroups(t, e, now)
			if got.ByGroupIncomplete == nil || *got.ByGroupIncomplete != broken {
				t.Errorf("incomplete group breakdown should be %t", broken)
			}
			if got.Calls != 2 {
				t.Fatalf("want 2 requests, got %d", got.Calls)
			}
			assertUSDNear(t, "all requests", got.Cost["USD"], .70)
			calls := map[string]int{}
			for _, g := range got.ByGroup {
				calls[g.Group] = g.Calls
			}
			if calls["design"] != 1 || calls["admins"] != 0 || (!broken && calls["eng"] != 1) || (broken && calls["eng"] != 0) {
				t.Errorf("partial=%v, calls=%v", broken, calls)
			}
			flow := fetchFlows(t, e, now)
			if len(flow.Flows) != 2 {
				t.Fatalf("got %d flows", len(flow.Flows))
			}
			for _, r := range flow.Flows {
				if r.Group == "design" && !r.GroupUnknown {
					continue
				}
				if broken && r.Group == "" && r.GroupUnknown || !broken && r.Group == "eng" && !r.GroupUnknown {
					continue
				}
				t.Errorf("partial=%v, group=%q unknown=%t", broken, r.Group, r.GroupUnknown)
			}
		}
		check(false)
		// The remaining manual group is readable but cannot establish which
		// non-admin group the missing sign-in claims would have selected.
		execOverviewSQL(t, e, `UPDATE oidc_group_claims SET claims_json='[1]' WHERE user_id='erin'`)
		check(true)
		// Even without spend, a group head count may be incomplete.
		next := fetchOverviewGroups(t, e, now.AddDate(0, 0, -1))
		if next.Calls != 0 || next.ByGroupIncomplete == nil || !*next.ByGroupIncomplete {
			t.Error("incomplete membership count looked complete on a day with no requests")
		}
	})
}
