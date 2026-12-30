package gateway

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

const (
	countedPrefix = "missing-"
	otherPrefix   = "complete-"
)

// limitCostRows has one request of every kind. The ID says whether its cost is
// missing from the amount of a spending limit.
func limitCostRows(user string, at time.Time) []meter.Row {
	cents := int64(20_000)
	call := func(a meter.Attempt) []meter.Attempt { return []meter.Attempt{a} }
	unpriced := []meter.Dim{{Dim: "input_tokens", Quantity: 3, PriceStatus: "unknown"}}
	priced := []meter.Dim{{Dim: "input_tokens", Quantity: 3, Currency: "USD", Cost: 0.02, PriceStatus: "known"}}
	rows := []meter.Row{
		// The table of the issue: counted before, although nothing can be missing.
		{RequestID: otherPrefix + "http-529", Status: "error", Error: errModelFailure.Error(), Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 529, FailureClass: string(provider.FailureOverloaded)})},
		{RequestID: otherPrefix + "skill", Capability: "skill:notes", Status: "ok"},
		{RequestID: otherPrefix + "no-access", Status: "error", Error: access.ErrNotEntitled.Error()},
		{RequestID: otherPrefix + "guardrail", Status: "error", Error: "guardrail_blocked"},
		{RequestID: otherPrefix + "limit", Status: "error", Error: access.ErrBudget.Error()},
		{RequestID: otherPrefix + "running", Status: "pending"},
		// Not missing for other reasons.
		{RequestID: otherPrefix + "http-429", Status: "error", Error: errModelFailure.Error(), Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 429})},
		{RequestID: otherPrefix + "refused-in-200", Status: "error", Error: errModelFailure.Error(), Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 200, FailureClass: string(provider.FailureRateLimited)})},
		{RequestID: otherPrefix + "denied", Status: "denied", Error: "quota exceeded"},
		{RequestID: otherPrefix + "never-connected", Status: "error", Attempts: call(meter.Attempt{Status: "error", FailureStage: model.StageConnect})},
		{RequestID: otherPrefix + "refused-tool", Capability: "mcp:docs", Status: "error", Error: "forbidden"},
		{RequestID: otherPrefix + "known", Status: "ok", Microdollars: &cents, Currency: "USD", PriceSource: "rate_card", Dims: priced, Attempts: call(meter.Attempt{Status: "ok", HTTPStatus: 200, Dims: priced})},
		{RequestID: otherPrefix + "exempt", Status: "ok", QuotaExempt: true, Dims: unpriced, Attempts: call(meter.Attempt{Status: "ok", HTTPStatus: 200, Dims: unpriced})},
		{RequestID: otherPrefix + "test", Capability: meter.ProbeCapability + "d", Status: "unknown", Attempts: call(meter.Attempt{Status: "unknown"})},
		// Missing. The first one was left out before, because its last attempt was refused.
		{RequestID: countedPrefix + "lost-then-refused", Status: "error", Error: errModelFailure.Error(), Attempts: []meter.Attempt{{Status: "unknown"}, {Status: "error", HTTPStatus: 429}}},
		{RequestID: countedPrefix + "unpriced", Status: "ok", Dims: unpriced, Attempts: call(meter.Attempt{Status: "ok", HTTPStatus: 200, Dims: unpriced})},
		{RequestID: countedPrefix + "unpriced-tool", Capability: "mcp:docs", Status: "ok", Dims: []meter.Dim{{Dim: "call", Quantity: 1, PriceStatus: "unknown"}}},
		{RequestID: countedPrefix + "no-usage", Status: "ok", Attempts: call(meter.Attempt{Status: "ok", HTTPStatus: 200})},
		{RequestID: countedPrefix + "unconfirmed", Status: "unknown", Error: model.ErrAcceptanceUnknown.Error(), Attempts: call(meter.Attempt{Status: "unknown", FailureStage: model.StageNoReply})},
		// The counterparts of the refusals above: nothing confirms it, content had arrived, the client broke off, and the provider reported usage.
		{RequestID: countedPrefix + "http-529", Status: "error", Error: errModelFailure.Error(), Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 529})},
		{RequestID: countedPrefix + "error-after-content", Status: "error", Error: errModelFailure.Error(), Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 200, FailureClass: string(provider.FailureRateLimited), FirstByteMS: new(int64)})},
		{RequestID: countedPrefix + "canceled-refusal-in-200", Status: "error", Error: errModelFailure.Error(), Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 200, FailureClass: string(provider.FailureRateLimited), EndedBy: meter.EndedByClient})},
		{RequestID: countedPrefix + "http-429-with-usage", Status: "error", Error: errModelFailure.Error(), Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 429, Dims: unpriced})},
		{RequestID: countedPrefix + "canceled", Status: "aborted", Error: "context canceled", Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 200, FailureStage: model.StageReading, EndedBy: meter.EndedByClient})},
	}
	for i := range rows {
		rows[i].Time, rows[i].User, rows[i].RequestID = at.Add(time.Duration(i)*time.Second), user, rows[i].RequestID+fmt.Sprintf("-%s-%d", user, at.Unix())
		if rows[i].Capability == "" {
			rows[i].Capability = "model:managed/echo"
		}
		// As the ledger stores what has no amount.
		rows[i].CostPending = rows[i].Microdollars == nil
	}
	return rows
}

// The number beside a limit is the number of requests in the list that it
// opens, whichever page shows it and whatever zone the limits have.
func TestLimitCountsMatchTheirLists(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := time.Date(2026, 11, 2, 3, 0, 0, 0, time.UTC)
		e.g.SetRouterClock(func() time.Time { return now })
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		put(limitsSettings, `{"revision":0,"settings":{"timezone":"Asia/Shanghai","exchange_rates":{}}}`)
		now = time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC) // Wednesday, 11:00 in the zone of the limits
		put(limitsMember+"bob", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":90000000},{"period":"weekly","currency":"USD","amount":90000000},{"period":"monthly","currency":"USD","amount":90000000}]}`)
		put("/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":90000000}`)

		month := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC) // midnight in the zone of the limits
		for _, at := range []time.Time{month.Add(-time.Minute), month, now.AddDate(0, 0, -2), now.Add(-time.Hour)} {
			recordRequests(t, e, limitCostRows("bob", at)...)
		}
		recordRequests(t, e, limitCostRows("carol", now.Add(-time.Hour))...)
		perRound := len(slices.DeleteFunc(limitCostRows("bob", now), func(r meter.Row) bool { return !strings.HasPrefix(r.RequestID, countedPrefix) }))
		want := map[quota.Period]int{quota.Daily: perRound, quota.Weekly: 2 * perRound, quota.Monthly: 3 * perRound}

		people, _ := listMembers(t, e)
		seen := map[quota.Period]bool{}
		for _, l := range people["bob"].Limits {
			query := url.Values{"user": {"bob"}, "cost": {"uncounted"}, "from": {l.StartsAt.Format(time.RFC3339)}, "to": {l.ResetsAt.Format(time.RFC3339)}}
			if !l.LowerBound {
				t.Errorf("%s %s does not say that it lacks requests", l.Layer, l.Period)
			}
			if l.Layer == "group_pool" {
				if l.Group != "eng" || l.Unpriced != want[l.Period] {
					t.Errorf("shared limit: %+v", l)
				}
				continue
			}
			seen[l.Period] = true
			got := listUncounted(t, e, query)
			reasons := 0
			for _, r := range got.CostReasons {
				reasons += r.Requests
			}
			if l.Unpriced != want[l.Period] || got.Matched != l.Unpriced || got.Summary.Calls != l.Unpriced || reasons != l.Unpriced || got.HiddenTests != 0 {
				t.Errorf("%s: the limit says %d, the list %d, its reasons %d, hidden tests %d, want %d", l.Period, l.Unpriced, got.Matched, reasons, got.HiddenTests, want[l.Period])
			}
			for _, r := range got.Rows {
				if !strings.HasPrefix(r.RequestID, countedPrefix) || !isCostUnknown(r.CostStatus) {
					t.Errorf("%s lists %s (%s)", l.Period, r.RequestID, r.CostStatus)
				}
			}
			file := limitsResponse(e, "GET", "/admin/api/audit.csv?"+query.Encode(), "alice", "", "")
			lines, err := csv.NewReader(file.Body).ReadAll()
			if err != nil || len(lines)-1 != l.Unpriced {
				t.Errorf("%s: the CSV has %d lines, %v", l.Period, len(lines)-1, err)
			}
		}
		if len(seen) != 3 {
			t.Fatalf("limits: %+v", people["bob"].Limits)
		}

		// Every other page says the same.
		others := map[string][]portalSpendLimit{}
		for _, l := range readLimitsMember(t, e, "kb", "").Limits {
			others["own key"] = append(others["own key"], l.portalSpendLimit)
		}
		var portal struct {
			Limits []portalSpendLimit `json:"limits"`
		}
		if err := json.Unmarshal(limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 200).Body.Bytes(), &portal); err != nil {
			t.Fatal(err)
		}
		others["portal"] = portal.Limits
		for _, l := range portal.Limits {
			if l.Layer == "group_pool" {
				continue
			}
			// The page of the member lists the same requests, and never those of someone else.
			query := url.Values{"user": {"carol"}, "cost": {"uncounted"}, "from": {l.StartsAt.Format(time.RFC3339)}, "to": {l.ResetsAt.Format(time.RFC3339)}, "limit": {"100"}}
			var used struct {
				Recent  []memberUsageRow   `json:"recent"`
				Matched int                `json:"matched"`
				Summary memberUsageSummary `json:"summary"`
			}
			if err := json.Unmarshal(limitsRequest(t, e, "GET", "/portal/api/usage?"+query.Encode(), "bob", "", "", 200).Body.Bytes(), &used); err != nil {
				t.Fatal(err)
			}
			if used.Matched != l.Unpriced || len(used.Recent) != l.Unpriced || used.Summary.Calls != l.Unpriced {
				t.Errorf("%s: the limit says %d, My usage %d with %d rows", l.Period, l.Unpriced, used.Matched, len(used.Recent))
			}
			for _, r := range used.Recent {
				if !strings.HasPrefix(r.RequestID, countedPrefix) || !strings.Contains(r.RequestID, "-bob-") {
					t.Errorf("%s: My usage lists %s", l.Period, r.RequestID)
				}
			}
		}
		policy := readPolicy(t, e, "bob", "")
		for _, p := range policy.Periods {
			for _, l := range p.InEffect {
				if l.StartsAt.IsZero() || !l.StartsAt.Before(l.ResetsAt) {
					t.Errorf("no period: %+v", l)
				}
				others["policy"] = append(others["policy"], l.portalSpendLimit)
			}
		}
		for page, limits := range others {
			if len(limits) < 3 {
				t.Errorf("%s has %d limits", page, len(limits))
			}
			for _, l := range limits {
				if l.Unpriced != want[l.Period] {
					t.Errorf("%s, %s %s: %d, want %d", page, l.Layer, l.Period, l.Unpriced, want[l.Period])
				}
			}
		}
	})
}

type uncountedList struct {
	listedRequests
	HiddenTests int `json:"hidden_tests"`
}

func listUncounted(t *testing.T, e *env, query url.Values) uncountedList {
	t.Helper()
	var got uncountedList
	w := limitsResponse(e, "GET", "/admin/api/audit?"+query.Encode(), "alice", "", "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%s: %d %v %s", query, w.Code, err, w.Body)
	}
	return got
}

// midMonth keeps a test away from the first minutes of a day, a week and a month.
func midMonth(e *env) time.Time {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	return now
}

// A member whose requests cannot have cost anything has complete amounts.
func TestLimitsAreCompleteWithoutAMissingCost(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 90_000_000), 200)
		rows := slices.DeleteFunc(limitCostRows("bob", now.Add(-time.Minute)), func(r meter.Row) bool {
			return !strings.HasPrefix(r.RequestID, otherPrefix) || r.Status == "pending"
		})
		recordRequests(t, e, rows...)
		people, _ := listMembers(t, e)
		if bob := people["bob"]; len(bob.Limits) != 1 || bob.Limits[0].Unpriced != 0 || bob.Limits[0].LowerBound {
			t.Errorf("limits: %+v, missing: %v", bob.Limits, requestIDs(listUncounted(t, e, url.Values{"cost": {"uncounted"}}).Rows))
		}
	})
}

// While a finished request still holds money, the percentage has it: the number
// stays, because its cost is not in spent, but the percentage lacks nothing.
func TestAHoldCoversAnUnknownCost(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 1_000_000), 200)
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":1000000}`, 200)
		started := now.Add(-time.Hour)
		recordRequests(t, e, meter.Row{Time: started, User: "bob", RequestID: "lost", Capability: "model:managed/echo", Status: "unknown", CostPending: true, Attempts: []meter.Attempt{{Status: "unknown"}}})
		p := &access.Principal{User: "bob"}
		if err := e.g.withQuotaPolicy(t.Context(), p, func(tx access.QuotaTx, policy quotaPolicy) error {
			return quota.ReserveInTx(t.Context(), tx, "lost", "bob", "USD", 900_000, started, now, policy.calendar, policy.limits, policy.rates)
		}); err != nil {
			t.Fatal(err)
		}
		check := func(when string, percent int, lowerBound bool) {
			t.Helper()
			for _, path := range []string{portalLimitsPath, "/v1/me/limits"} {
				user, key := "bob", ""
				if path != portalLimitsPath {
					user, key = "", "kb"
				}
				var body struct {
					Limits []struct {
						Lower *bool `json:"used_is_lower_bound"`
					}
				}
				if err := json.Unmarshal(limitsRequest(t, e, "GET", path, user, key, "", 200).Body.Bytes(), &body); err != nil || len(body.Limits) == 0 {
					t.Fatalf("%s: %v", path, err)
				}
				for _, l := range body.Limits {
					if l.Lower == nil || *l.Lower != lowerBound {
						t.Errorf("%s %s: want lower bound %v", path, when, lowerBound)
					}
				}
			}
			people, _ := listMembers(t, e)
			policy := readPolicy(t, e, "bob", "")
			rows := append(slices.Clone(people["bob"].Limits), policy.Shared...)
			for _, period := range policy.Periods {
				rows = append(rows, period.InEffect...)
			}
			if len(rows) != 4 {
				t.Fatalf("%s: %+v", when, rows)
			}
			for _, l := range rows {
				if l.Unpriced != 1 || l.UsedPercent == nil || *l.UsedPercent != percent || l.LowerBound != lowerBound {
					t.Errorf("%s, %s: %d requests, lower bound %v, %+v", when, l.Layer, l.Unpriced, l.LowerBound, l)
				}
			}
		}
		check("while it holds money", 90, false)
		e.g.SetRouterClock(func() time.Time { return started.Add(quota.HoldDuration + time.Second) })
		check("after the hold", 0, true)
	})
}

func TestMemberUsageRefusesAnotherCostFilter(t *testing.T) {
	e := limitsFixture(t)
	if body := limitsRequest(t, e, "GET", "/portal/api/usage?cost=unknown", "bob", "", "", 400).Body.String(); !strings.Contains(body, `"cost"`) {
		t.Error(body)
	}
}

// A key counts its own requests, of all time.
func TestKeyLimitCountsMissingCosts(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		limit := int64(90_000_000)
		plain, key, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "capped", access.ScopedKeyOptions{SubBudgetMicros: &limit, SubBudgetCurrency: "USD"})
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		for _, at := range []time.Time{now.AddDate(-1, 0, 0), now.Add(-time.Minute)} {
			rows := limitCostRows("bob", at)
			for i := range rows {
				rows[i].KeyID = key.ID
				if strings.HasPrefix(rows[i].RequestID, countedPrefix) {
					want++
				}
			}
			recordRequests(t, e, rows...)
		}
		recordRequests(t, e, limitCostRows("bob", now.Add(-time.Hour))...) // of another key
		var got struct {
			Limits []portalSpendLimit `json:"limits"`
		}
		if err := json.Unmarshal(limitsRequest(t, e, "GET", portalLimitsPath, "", plain, "", 200).Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Limits) != 1 || got.Limits[0].Layer != "key" || got.Limits[0].Unpriced != want {
			t.Errorf("key: %+v, want %d", got.Limits, want)
		}
	})
}

// No limit refuses anything because of a request without a known cost: the
// personal, shared and key limits leave the same room with them as without.
func TestMissingCostsNeverRefuse(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 1000), 200)
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":1000}`, 200)
		limit := int64(1000)
		p, err := e.g.Access.Authenticate("kb")
		if err != nil {
			t.Fatal(err)
		}
		p.KeyID, p.KeySubBudgetMicros, p.KeySubBudgetCurrency = "key-1", &limit, "USD"
		paid := int64(400)
		if err := e.g.Ledger.RecordDurable(meter.Row{Time: now, User: "bob", KeyID: "key-1", RequestID: "paid", Status: "ok", Currency: "USD", Microdollars: &paid, PriceSource: "rate_card"}); err != nil {
			t.Fatal(err)
		}
		// room says what a request of 600 and one of 601 get, from every limit at once.
		room := func() string {
			t.Helper()
			out := fmt.Sprint(e.g.checkBudget(t.Context(), p))
			for _, amount := range []int64{600, 601} {
				err := e.g.withQuotaPolicy(t.Context(), p, func(tx access.QuotaTx, policy quotaPolicy) error {
					own := quota.ReserveInTx(t.Context(), tx, "probe", "bob", "USD", amount, now, now, policy.calendar, policy.limits, policy.rates)
					call := &Call{RequestID: "probe", Principal: p, Started: now}
					_, shared := e.g.checkScopedKeyAndSharedPoolsTx(t.Context(), tx, call, "USD", func() (int64, error) { return amount, nil }, policy)
					out += fmt.Sprintf(" | %d: own %v, shared and key %v", amount, own, shared)
					return errors.New("roll back")
				})
				if err == nil {
					t.Fatal("the hold must not stay")
				}
			}
			policy := readPolicy(t, e, "bob", "")
			return out + " | next request " + refusal(policy) + ", " + policy.State
		}
		before := room()
		if !strings.Contains(before, "600: own <nil>, shared and key <nil>") || strings.Contains(before, "601: own <nil>") || !strings.Contains(before, "admitted") {
			t.Fatalf("without them: %s", before)
		}
		rows := limitCostRows("bob", now.Add(-time.Minute))
		rows = slices.DeleteFunc(rows, func(r meter.Row) bool { return r.Microdollars != nil })
		for i := range rows {
			rows[i].KeyID = "key-1"
		}
		recordRequests(t, e, rows...)
		if people, _ := listMembers(t, e); people["bob"].Limits[0].Unpriced == 0 {
			t.Fatal("the count is not there")
		}
		if after := room(); after != before {
			t.Errorf("with them: %s\nwithout:   %s", after, before)
		}
		if code := limitsResponse(e, http.MethodGet, limitsMember+"bob/policy", "alice", "", "").Code; code != http.StatusOK {
			t.Fatal(code)
		}
	})
}

func TestDisabledAccountMissingCostOnSharedLimits(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":1000000}`, 200)
		id, _ := serviceAccountIn(t, e, "Runner", "eng")
		recordRequests(t, e, meter.Row{Time: now.Add(-time.Minute), User: id, PrincipalKind: new(string(access.PrincipalKindService)), RequestID: "lost", Capability: "model:managed/echo", Status: "unknown", CostPending: true, Attempts: []meter.Attempt{{Status: "unknown"}}})
		disableServiceAccount(t, e, id)
		people, _ := listMembers(t, e)
		var portal struct{ Limits []memberLimitRow }
		if err := json.Unmarshal(limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 200).Body.Bytes(), &portal); err != nil {
			t.Fatal(err)
		}
		for name, rows := range map[string][]memberLimitRow{"members": people["bob"].Limits, "member": readPolicy(t, e, "bob", "").Shared, "portal": portal.Limits} {
			if len(rows) != 1 || rows[0].Layer != "group_pool" || rows[0].Unpriced != 1 || !rows[0].LowerBound {
				t.Errorf("%s: %+v", name, rows)
			}
		}
		var audit struct {
			Matched int          `json:"matched"`
			Rows    []auditedRow `json:"rows"`
		}
		aw := limitsResponse(e, "GET", "/admin/api/audit?user="+id+"&cost=uncounted", "alice", "", "")
		if aw.Code != 200 {
			t.Fatalf("audit: %d %s", aw.Code, aw.Body)
		}
		if err := json.Unmarshal(aw.Body.Bytes(), &audit); err != nil {
			t.Fatal(err)
		}
		if audit.Matched != 1 || len(audit.Rows) != 1 || audit.Rows[0].RequestID != "lost" {
			t.Errorf("audit: matched=%d rows=%+v", audit.Matched, audit.Rows)
		}
	})
}
