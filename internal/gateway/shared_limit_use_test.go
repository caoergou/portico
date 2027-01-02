package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/quota"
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

// The lists distinguish a known limit refusal from unreadable evidence.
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
			// The provider's own words are no limit of Tollarch.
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
		// A damaged list proves neither that a provider received the request
		// nor that Tollarch refused it. Keep the link for this caller only.
		for _, user := range []string{"bob", job} {
			id := user + "-damaged"
			recordRequests(t, e, meter.Row{Time: now.Add(-time.Minute), User: user, RequestID: id,
				Capability: "model:managed/m", Status: "error", Error: "budget exceeded"})
			for _, tc := range []struct{ raw, want string }{
				{`[{"status":"error"}`, "unknown"},
				{`{"unexpected":true}`, "unknown"},
				{`[null]`, "unknown"},
				{`[{"status":7}]`, "unknown"},
				{`[{"status":"error"}]`, ""},
				{`[{"status":"error","first_byte_ms":null}]`, ""},
				{` [ ] `, causeLimit},
				{`null`, causeLimit},
				{`[]`, causeLimit},
			} {
				execOverviewSQL(t, e, "UPDATE ledger_events SET attempts_json=? WHERE request_id=?", tc.raw, id)
				if tc.want == causeUnknown {
					if got := auditRowOf(t, e, id).Cause; got != causeUnknown {
						t.Errorf("audit of %s attempts %s: got cause %q, want unknown", user, tc.raw, got)
					}
				}
				want := tc.want
				if want != "" {
					want = id + " " + want
				}
				if got := read(user); got != want {
					t.Errorf("%s attempts %s: got %q, want %q", user, tc.raw, got, want)
				}
			}
			execOverviewSQL(t, e, "UPDATE ledger_events SET error_code='key_budget_exceeded',attempts_json='{' WHERE request_id=?", id)
			if got := read(user); got != id+" "+causeKeyLimit {
				t.Errorf("lost an explicit key limit refusal for %s: %q", user, got)
			}
			if got := auditRowOf(t, e, id).Cause; got != causeKeyLimit {
				t.Errorf("audit lost an explicit key limit refusal for %s: %q", user, got)
			}
			execOverviewSQL(t, e, "UPDATE ledger_events SET status='unknown',error_code=? WHERE request_id=?", model.ErrAcceptanceUnknown.Error(), id)
			if got := read(user); got != "" {
				t.Errorf("explicit provider error for %s showed a possible limit refusal: %q", user, got)
			}
			if got := auditRowOf(t, e, id).Cause; got != causeUncertain {
				t.Errorf("audit lost an explicit provider error for %s: %q", user, got)
			}
			execOverviewSQL(t, e, "UPDATE ledger_events SET status='aborted',error_code='upstream returned status 429',attempts_json='[null]' WHERE request_id=?", id)
			if got := read(user); got != "" {
				t.Errorf("canceled request for %s showed a possible limit refusal: %q", user, got)
			}
			if got := auditRowOf(t, e, id).Cause; got != causeCanceled {
				t.Errorf("audit lost the cancellation for %s: %q", user, got)
			}
			execOverviewSQL(t, e, "UPDATE ledger_events SET status='ok',attempts_json='{' WHERE request_id=?", id)
			if got := read(user); got != "" {
				t.Errorf("successful request of %s showed a refusal: %q", user, got)
			}
		}
	})
}

// An unreadable list can change how the refusal is described, but it must
// not split the charge shown in the record from the compact limit count.
func TestUnreadableRefusalKeepsTheSameCharge(t *testing.T) {
	ev := meter.LedgerEvent{
		Capability: "model:managed/m", Status: "error", ErrorCode: "unclassified",
		AttemptsJSON: "{", SkippedJSON: `[{"reason":"rate_limited"}]`, CostPending: true,
	}
	full, compact := meter.EventRow(ev), meter.VerdictRow(ev, true)
	if got := rowCause(full); got != causeUnknown {
		t.Errorf("the skipped provider does not explain the request: %q", got)
	}
	if a, b := costVerdict(full), costVerdict(compact); a != costNotBilled || b != a {
		t.Errorf("cost in record %q, in limits %q, want both not billed", a, b)
	}
}
