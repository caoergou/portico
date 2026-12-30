package gateway

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/subscription"
)

// Only the operator file, never an editable connection or a display name,
// establishes that A and B participate in one subscription.
func recordInstance(t *testing.T, e *consentEnv, dir, account, instance string) string {
	t.Helper()
	c, _ := e.g.findConnection(account)
	binding := subscriptionID(account, c.subscriptionPlan())
	a := simulatedAgreement(subscription.Scope{Binding: binding, Targets: []subscription.Destination{{Endpoint: e.up.URL + "/v1", Protocol: "openai-chat", Upstream: "m"}}}, "")
	a.Product = "Research"
	a.Instance = &subscription.Instance{Issuer: "lab", Organization: "private-team", Subscription: instance, Account: "private-" + account, Project: "private-project", Allowances: []string{"private-weekly"}}
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, binding+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return binding
}

func TestSubscriptionHistory(t *testing.T) { testSubscriptionHistory(t, newConsentEnv(t)) }
func TestPostgresSubscriptionHistory(t *testing.T) {
	testSubscriptionHistory(t, newConsentEnvOn(t, postgresTestDSN(t)))
}

func testSubscriptionHistory(t *testing.T, e *consentEnv) {
	dir := t.TempDir()
	t.Setenv("TOLLARCH_SUBSCRIPTION_DIR", dir)
	e.g.agreements = nil
	rate := map[string]any{"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": 84000000, "output_microdollars_per_1m": 200000000}}
	e.account("paid", "paygo", "studio", 5)
	e.mustEnable("paid", rate)
	e.call(consentBob, "studio", "paid", 200, 1)
	off := e.conn("paid")
	off["deployments"].([]any)[0].(map[string]any)["enabled"] = false
	e.admin("PUT", "/admin/api/connections/paid", off, 200)
	var shared, other string
	var seven []string
	for i, tc := range []struct {
		id, instance string
		n            int
	}{{"alpha", "s17", 4}, {"beta", "s17", 3}, {"gamma", "s42", 1}} {
		e.account(tc.id, "subscription_quota", "studio", 10*(i+1))
		e.mustEnable(tc.id, rate)
		binding := recordInstance(t, e, dir, tc.id, tc.instance)
		if i == 0 {
			e.call(consentBob, "studio", tc.id, 403, 0)
		}
		e.approve(tc.id)
		id := e.conn(tc.id)["subscription"].(map[string]any)["subscription_id"].(string)
		if id == binding {
			t.Fatal("the credential was used as the subscription")
		}
		switch i {
		case 0:
			shared = id
		case 1:
			if id != shared {
				t.Fatal("one subscription split by credential")
			}
		case 2:
			other = id
			if other == shared {
				t.Fatal("two instances collapsed")
			}
		}
		for range tc.n {
			e.call(consentBob, "studio", tc.id, 200, 1)
			e.g.Bus.Wait()
			row := mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]
			if row.Funding().SubscriptionID != id || row.Funding().Label != "Research" || row.Attempts[0].AccountName != tc.id {
				t.Fatalf("wrong source %+v", row.Funding())
			}
			src := row.Funding()
			if src.ApprovalRevision <= 0 || src.AccountRef == "" || src.ProjectRef == "" || len(src.AllowanceRefs) != 1 || src.Product != "Research" {
				t.Fatalf("lost dispatch evidence %+v", src)
			}
			if i < 2 {
				seven = append(seven, row.RequestID)
			}
		}
	}
	type result struct {
		Matched int                `json:"matched"`
		Rows    []meter.Row        `json:"rows"`
		Funding []fundingTotal     `json:"funding"`
		Total   map[string]float64 `json:"subscription_estimate"`
	}
	query := func(s string) result {
		t.Helper()
		var out result
		b := e.admin("GET", "/admin/api/audit?user=bob&model=studio&"+s, nil, 200)
		if err := json.Unmarshal(b, &out); err != nil || strings.Contains(string(b), "private-") {
			t.Fatalf("attribution failed or included an operator ID: %v", err)
		}
		return out
	}
	overview := query("limit=2")
	if overview.Matched != 10 || len(overview.Rows) != 2 || len(overview.Funding) != 3 || overview.Funding[0].Calls != 7 || overview.Funding[0].Key() != shared || overview.Funding[1].Calls != 1 || overview.Funding[2].Calls != 1 || overview.Total["USD"] != .002272 {
		t.Fatalf("wrong mix %d %+v, estimate=%v", overview.Matched, overview.Funding, overview.Total)
	}
	slices.Sort(seven)
	verify := func() {
		t.Helper()
		var ids []string
		accounts := map[string]int{}
		for i := 0; i < 7; i += 2 {
			p := query(fmt.Sprintf("subscription=%s&offset=%d&limit=2", shared, i))
			if p.Matched != 7 || p.Total["USD"] != .001988 {
				t.Fatalf("incomplete history %d %v", p.Matched, p.Total)
			}
			for _, r := range p.Rows {
				ids = append(ids, r.RequestID)
				accounts[r.Attempts[0].AccountName]++
				if d := query("request_id=" + r.RequestID); d.Matched != 1 || d.Rows[0].Funding().Key() != shared {
					t.Fatal("direct lookup lost source")
				}
			}
		}
		slices.Sort(ids)
		if !slices.Equal(ids, seven) || accounts["alpha"] != 4 || accounts["beta"] != 3 {
			t.Fatalf("duplicates or wrong actual accounts %v %v", ids, accounts)
		}
		for _, export := range []struct{ path, field string }{{"audit.csv", "request_id"}, {"usage/export.csv", "x_tollarch_request_id"}} {
			raw := e.admin("GET", "/admin/api/"+export.path+"?user=bob&subscription="+shared, nil, 200)
			csvRows, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
			if err != nil || len(csvRows) != 8 {
				t.Fatalf("filtered %s returned %d rows including header, %v", export.path, len(csvRows), err)
			}
			idx := slices.Index(csvRows[0], export.field)
			var got []string
			for _, r := range csvRows[1:] {
				got = append(got, r[idx])
			}
			slices.Sort(got)
			if !slices.Equal(got, seven) {
				t.Fatalf("wrong filtered IDs in %s", export.path)
			}
		}
		var u struct {
			Recent []meter.Row    `json:"recent"`
			Totals []fundingTotal `json:"by_user_funding"`
		}
		if err := json.Unmarshal(e.admin("GET", "/admin/api/usage?user=bob&subscription="+shared+"&model=studio", nil, 200), &u); err != nil || len(u.Totals) != 1 || u.Totals[0].Calls != 7 || u.Totals[0].Key() != shared {
			t.Fatalf("usage filter %v %+v", err, u.Totals)
		}
		ids = nil
		for _, r := range u.Recent {
			ids = append(ids, r.RequestID)
		}
		slices.Sort(ids)
		if !slices.Equal(ids, seven) {
			t.Fatalf("wrong usage history %v", ids)
		}
	}
	verify()
	e.mustEnable("alpha", map[string]any{"name": "Replacement"})
	e.revoke("alpha")
	e.revoke("beta")
	verify()

	code, raw := doWaveBJSON(t, e.srv, "GET", "/admin/api/audit?request_id="+seven[0], consentBob, nil)
	if code != 403 {
		t.Fatalf("member audit code %d", code)
	}
	code, raw = doWaveBJSON(t, e.srv, "GET", "/portal/api/usage?request_id="+seven[0], consentBob, nil)
	if code != 200 || !strings.Contains(string(raw), seven[0]) {
		t.Fatalf("missing member request %d", code)
	}
	for _, field := range []string{shared, "Research", "private-", "account_ref", "allowance_refs", "subscription_id", "approval_revision", "project_ref", "alpha", "beta"} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("member exposed %s", field)
		}
	}
	e.revoke("gamma")
	e.mustEnable("beta", map[string]any{"api_key": "beta-renewed"})
	binding := recordInstance(t, e, dir, "beta", "s17")
	service, key := e.serviceKey()
	e.approve("beta")
	if id := e.conn("beta")["subscription"].(map[string]any)["subscription_id"]; id != shared {
		t.Fatal("verified continuity lost on key rotation")
	}
	e.onCall["beta-renewed"] = func() bool {
		// The provider accepted the old request before the plan changed.
		if err := os.Rename(filepath.Join(dir, binding+".json"), filepath.Join(dir, "withdrawn.json")); err != nil {
			t.Errorf("withdrawal: %v", err)
		}
		return false
	}
	e.call(key, "studio", "beta-renewed", 200, 1)
	e.g.Bus.Wait()
	e.mu.Lock()
	delete(e.onCall, "beta-renewed")
	e.mu.Unlock()
	for _, tc := range []struct {
		user string
		n    int
	}{{service, 1}, {"admin", 0}, {"bob", 7}} {
		var records result
		raw = e.admin("GET", "/admin/api/audit?subscription="+shared+"&user="+tc.user, nil, 200)
		if err := json.Unmarshal(raw, &records); err != nil || records.Matched != tc.n {
			t.Fatalf("user %s got %d: %v", tc.user, records.Matched, err)
		}
	}
	e.call(consentBob, "studio", "beta-renewed", 403, 0)
	recordInstance(t, e, dir, "beta", "s55")
	e.call(consentBob, "studio", "beta-renewed", 403, 0)
	e.revoke("beta")
	e.approve("beta")
	replacement := e.conn("beta")["subscription"].(map[string]any)["subscription_id"].(string)
	if replacement == shared || replacement == other {
		t.Fatal("history reassigned to replacement")
	}
	e.call(consentBob, "studio", "beta-renewed", 200, 1)
	e.g.Bus.Wait()
	if got := query("subscription=" + replacement); got.Matched != 1 {
		t.Fatalf("replacement got %d", got.Matched)
	}
	e.revoke("beta")
	if err := os.Remove(filepath.Join(dir, binding+".json")); err != nil {
		t.Fatal(err)
	}
	verify()
}
