package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/meter"
	"github.com/caoergou/portico/internal/quota"
)

func readSharedUse(t *testing.T, e *env, group string) map[string]string {
	t.Helper()
	var got struct{ Limits []sharedLimitUse }
	if err := json.Unmarshal(limitsRequest(t, e, "GET", "/admin/api/budget-pools/"+group+"/use", "alice", "", "", 200).Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	amount := func(n *int64) string {
		if n == nil {
			return "?"
		}
		return fmt.Sprint(*n)
	}
	out := map[string]string{}
	for _, l := range got.Limits {
		line := []string{amount(l.Spent) + "+" + amount(l.Held) + " " + l.State}
		for _, c := range l.Callers {
			line = append(line, fmt.Sprintf("%s %s+%s/%d", c.User, amount(c.Spent), amount(c.Held), c.Unpriced))
		}
		out[string(l.Period)] = strings.Join(line, ", ")
	}
	return out
}

// The parts of a shared limit add up to the amount that refuses requests, and
// nobody is missing: not a service account, a hold or a cost that is not known.
func TestSharedLimitNamesWhoUsedIt(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		put := func(body string) {
			limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", body, 200)
		}
		put(`{"name":"Engineering","shared_pool_enabled":true,"shared_pool_daily_micros":500,"shared_pool_monthly_micros":1000}`)
		if got := readSharedUse(t, e, "eng"); got["monthly"] != "0+0 ok" {
			t.Fatalf("before the first request: %v", got)
		}
		job, _ := serviceAccountIn(t, e, "Job", "eng")
		unpriced, _ := serviceAccountIn(t, e, "Unpriced", "eng")
		serviceAccountIn(t, e, "Unused", "eng")
		outside, _ := serviceAccountIn(t, e, "Outside", "design")
		seedLimitSpend(t, e, "bob", now, 100)
		seedLimitSpend(t, e, "bob", now.AddDate(0, 0, -3), 200)
		seedLimitSpend(t, e, "bob", now.AddDate(0, -1, 0), 5000)
		seedLimitSpend(t, e, job, now, 400)
		seedLimitSpend(t, e, outside, now, 7000)
		if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "running", "bob", "USD", 50, now, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
		recordRequests(t, e, meter.Row{Time: now, User: unpriced, RequestID: "unknown-cost", Capability: "model:x", Status: "ok", CostPending: true, Attempts: []meter.Attempt{{Status: "ok"}}})
		want := map[string]string{
			"daily":   "500+50 reached, " + job + " 400+0/0, bob 100+50/0, " + unpriced + " 0+0/1",
			"monthly": "700+50 ok, " + job + " 400+0/0, bob 300+50/0, " + unpriced + " 0+0/1",
		}
		got := readSharedUse(t, e, "eng")
		for period, line := range want {
			if got[period] != line {
				t.Errorf("%s:\n got %s\nwant %s", period, got[period], line)
			}
		}

		euros := int64(10)
		recordRequests(t, e, meter.Row{Time: now, User: "bob", RequestID: "euros", Status: "ok", Currency: "EUR", Microdollars: &euros})
		if got := readSharedUse(t, e, "eng")["monthly"]; !strings.HasPrefix(got, "?+? unknown, bob ?+?/0, "+job+" 400+0/0") {
			t.Errorf("a missing exchange rate: %s", got)
		}
		put(`{"name":"Engineering","shared_pool_enabled":false,"shared_pool_monthly_micros":1000}`)
		if got := readSharedUse(t, e, "eng"); len(got) != 0 {
			t.Errorf("without a shared limit: %v", got)
		}
		limitsRequest(t, e, "GET", "/admin/api/budget-pools/nobody/use", "alice", "", "", 404)
		limitsRequest(t, e, "GET", "/admin/api/budget-pools/eng/use", "bob", "", "", 403)
		for key, want := range map[string]int{"": 401, "kb": 403} {
			if code, _, _ := e.do("GET", "/admin/api/budget-pools/eng/use", key, nil); code != want {
				t.Errorf("with key %q: %d, want %d", key, code, want)
			}
		}
	})
}

// The lists name the last request only when a limit refused it, with the cause
// that its record shows.
func TestListsNameARefusalByALimit(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		job, _ := serviceAccountIn(t, e, "Job", "eng")
		read := func(user string) string {
			var got struct {
				People []struct {
					User    string       `json:"user"`
					Refusal *lastRefusal `json:"last_refusal"`
				} `json:"people"`
				Accounts []struct {
					ID     string                `json:"id"`
					Review *serviceAccountReview `json:"review"`
				} `json:"service_accounts"`
			}
			path := "/admin/api/people"
			if user == job {
				path = "/admin/api/service-accounts"
			}
			if err := json.Unmarshal(limitsRequest(t, e, "GET", path, "alice", "", "", 200).Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			for _, p := range got.People {
				if p.User == user && p.Refusal != nil {
					return p.Refusal.RequestID + " " + p.Refusal.Cause
				}
			}
			for _, a := range got.Accounts {
				if a.ID == user && a.Review.LastRefusal != nil {
					return a.Review.LastRefusal.RequestID + " " + a.Review.LastRefusal.Cause
				}
			}
			return ""
		}
		for i, step := range []struct {
			row  meter.Row
			want string
		}{
			{meter.Row{Status: "denied", Error: access.ErrBudget.Error()}, causeLimit},
			{meter.Row{Status: "ok"}, ""},
			{meter.Row{Status: "denied", Error: access.ErrBudget.Error() + ": " + quota.PausedText}, causeSpendingPaused},
			{meter.Row{Status: "error", Error: access.ErrNotEntitled.Error()}, ""},
			{meter.Row{Status: "error", Error: "key_budget_exceeded"}, causeKeyLimit},
			// The provider's own words are no limit of Portico.
			{meter.Row{Status: "error", Error: "budget of the provider is used up", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429}}}, ""},
		} {
			for _, user := range []string{"bob", job} {
				row := step.row
				row.Time, row.User, row.RequestID, row.Capability = now.Add(time.Duration(i-10)*time.Minute), user, fmt.Sprintf("%s-%d", user, i), "model:managed/m"
				recordRequests(t, e, row)
				want := step.want
				if want != "" {
					want = row.RequestID + " " + want
				}
				if got := read(user); got != want {
					t.Errorf("%s after %q: %q, want %q", user, row.Error, got, want)
				}
			}
		}
	})
}
