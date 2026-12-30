package gateway

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

// Decode the public response independently of the handler.
type reviewedAccount struct {
	access.ServiceAccount
	NeedsDelegation bool `json:"needs_delegation"`
	NeedsOwner      bool `json:"needs_owner"`
	OwnerUnknown    bool `json:"owner_unknown"`
	Review          *struct {
		MonthStart    time.Time `json:"month_start"`
		LastRequestAt time.Time `json:"last_request_at"`
		Calls         int
		Spent         map[string]float64
		UnknownCosts  int `json:"unknown_costs"`
		Limits        []memberLimitRow
		LimitState    string   `json:"limit_state"`
		BillingGroup  *namedID `json:"billing_group"`
	}
}

func readAccountReviews(t *testing.T, e *env, private ...string) map[string]reviewedAccount {
	t.Helper()
	w := limitsRequest(t, e, "GET", svcPath, "alice", "", "", 200)
	for _, value := range private {
		if strings.Contains(w.Body.String(), value) {
			t.Fatal("service account list disclosed private data")
		}
	}
	body := svcJSON[struct {
		Accounts []reviewedAccount `json:"service_accounts"`
	}](t, w)
	out := map[string]reviewedAccount{}
	for _, a := range body.Accounts {
		if a.Review == nil {
			t.Fatal("no service account review")
		}
		out[a.ID] = a
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("service account review is cacheable")
	}
	return out
}

func TestServiceAccountReviewHandover(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		hits := pricedPoolDeployment(t, e, "weekly", 10, poolReply(chatAPI))
		keep, weekly := serviceAccountIn(t, e, "Weekly report", "eng")
		stop, daily := serviceAccountIn(t, e, "Daily digest", "eng")
		admin := func(method, path, body string, status int) string {
			t.Helper()
			return limitsRequest(t, e, method, path, "alice", "", body, status).Header().Get("X-Tollarch-Request-Id")
		}
		if ok, err := e.g.Access.EnsureUser("backup", "Backup", "", []string{"admins"}); err != nil || !ok {
			t.Fatal("could not add the departing administrator")
		}
		for id, name := range map[string]string{keep: "Weekly report", stop: "Daily digest"} {
			admin("PUT", svcPath+"/"+id, fmt.Sprintf(`{"revision":2,"name":%q,"owner":"backup","groups":["eng"]}`, name), 200)
		}
		extra := svcJSON[svcKeyResponse](t, limitsRequest(t, e, "POST", svcPath+"/"+stop+"/keys", "alice", "", `{"revision":3,"name":"standby"}`, 201))
		admin("PUT", "/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":2000000}`, 200)
		execOverviewSQL(t, e, `UPDATE principals SET primary_billing_group_id='eng' WHERE id=?`, keep)
		const prompt = "Summarize the warehouse delivery times"
		check := func(ids ...string) map[string]reviewedAccount {
			t.Helper()
			var overview struct {
				Pending []access.ServiceOwnerPending `json:"service_accounts_needing_owner"`
			}
			readAsAdmin(t, e, "overview", &overview)
			var pending pendingWork
			readAsAdmin(t, e, "pending", &pending)
			accounts := readAccountReviews(t, e, weekly, daily, extra.Key, prompt)
			if len(accounts) != 2 || len(overview.Pending) != len(ids) || len(pending.ids(watchOwner)) != len(ids) {
				t.Fatalf("wrong handover list for %d unresolved accounts", len(ids))
			}
			for id, a := range accounts {
				want := slices.Contains(ids, id)
				listed := slices.ContainsFunc(overview.Pending, func(item access.ServiceOwnerPending) bool { return item.ID == id })
				if a.NeedsOwner != want || listed != want || slices.Contains(pending.ids(watchOwner), id) != want {
					t.Fatal("service accounts, overview and pending work disagree on ownership")
				}
			}
			return accounts
		}
		// An owner can remain a member but cease to be an eligible administrator.
		execOverviewSQL(t, e, `UPDATE principals SET groups_json='["eng"]' WHERE id='backup'`)
		check(keep, stop)
		execOverviewSQL(t, e, `UPDATE principals SET groups_json='["admins"]' WHERE id='backup'`)
		check()
		admin("POST", "/admin/api/people/backup/offboard", "{}", 200)

		// The external schedules keep calling until an administrator intervenes.
		call := func(key string, want int) string {
			t.Helper()
			body := strings.NewReplacer("mock/echo", "managed/pool", "hello", prompt).Replace(limitsChat)
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, body, want)
			return w.Header().Get("X-Tollarch-Request-Id")
		}
		first := call(weekly, 200)
		call(daily, 200)
		limitsRequest(t, e, "GET", svcPath, "bob", "", "", 403)
		limitsRequest(t, e, "GET", svcPath, "", weekly, "", 403)
		before := check(keep, stop)
		a := before[keep]
		if a.Owner != "backup" || a.Disabled || a.Review.Calls != 1 || a.Review.Spent["USD"] != 0.000018 || len(a.Keys) != 1 {
			t.Fatal("departure affected a scheduled job or hid its use")
		}
		path := svcPath + "/" + keep
		update := func(owner string, status int) string {
			t.Helper()
			return admin("PUT", path, fmt.Sprintf(`{"revision":3,"name":"Weekly report","owner":%q,"groups":["eng"]}`, owner), status)
		}
		update("bob", 400)
		update("backup", 400)
		transfer := update("alice", 200)
		admin("POST", path+"/disable", `{"revision":3}`, 409)
		b := check(stop)[keep]
		if b.Owner != "alice" || b.Disabled || b.Revision != 4 || !slices.Equal(a.Keys, b.Keys) || !slices.Equal(b.Groups, []string{"eng"}) ||
			b.Review.Calls != 1 || b.Review.BillingGroup == nil || *b.Review.BillingGroup != (namedID{ID: "eng", Name: "Engineering"}) {
			t.Fatal("transfer changed more than the owner or lost billing information")
		}
		rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: first})
		if err != nil || len(rows) != 1 || rows[0].UserID != keep || rows[0].PrincipalKind == nil || *rows[0].PrincipalKind != "service" {
			t.Fatal("scheduled request lost its original caller")
		}

		admin("PUT", "/admin/api/limits/models/managed/pool", `{"revision":0,"quota_exempt":true}`, 200)
		path = svcPath + "/" + stop
		disabled := admin("POST", path+"/disable", `{"revision":4}`, 200)
		admin("PUT", path, `{"revision":4,"name":"Daily digest","owner":"alice","groups":["eng"]}`, 409)
		if stopped := check()[stop]; !stopped.Disabled || stopped.Owner != "backup" || len(stopped.Keys) != 2 {
			t.Fatal("disable changed the keys or owner")
		}
		call(daily, 401)
		call(extra.Key, 401)
		call(weekly, 200)
		if hits.Load() != 3 {
			t.Fatal("disabled identity reached an exempt model or transfer stopped a job")
		}
		admin("POST", path+"/enable", `{"revision":5}`, 200)
		check(stop)
		call(extra.Key, 200)
		for request, action := range map[string]string{transfer: "service_account.update", disabled: "service_account.disable"} {
			events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{RequestID: request})
			if err != nil || len(events) != 1 || events[0].Action != action || events[0].Actor != "alice" || events[0].CreatedAt.IsZero() {
				t.Fatalf("missing decision in audit for %s", action)
			}
			if request == transfer && (len(events[0].Changes) != 1 || events[0].Changes[0].Field != "owner" || events[0].Changes[0].To == "") {
				t.Fatal("missing new owner in audit")
			}
		}
	})
}

func TestServiceAccountReviewUsageAndLimits(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		job, _ := serviceAccountIn(t, e, "Weekly report", "eng")
		other, _ := serviceAccountIn(t, e, "Calendar sync", "design")
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		put("/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":2000000}`)
		put(limitsGroup+"eng", monthly(0, 1_000_000))
		put(limitsEveryone, monthly(0, 1))
		previous := now.AddDate(0, -1, 0)
		seedLimitSpend(t, e, other, previous, 300)
		seedLimitSpend(t, e, job, previous, 999_999)
		seedLimitSpend(t, e, job, now, 500_000)
		seedLimitSpend(t, e, "bob", now, 250_000)
		recordRequests(t, e,
			pricedModelRow(now, "probe", other, meter.ProbeCapability+"test", "USD", 2),
			meter.Row{Time: now.Add(-time.Minute), RequestID: "missing", User: job, Capability: "mcp:calendar", Status: "ok", CostPending: true,
				Dims: []meter.Dim{{Dim: "call", Quantity: 1, PriceStatus: "unknown"}}},
		)
		accounts := readAccountReviews(t, e)
		m := accounts[job].Review
		if m.MonthStart != time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) || !m.LastRequestAt.Equal(now) ||
			m.Calls != 2 || m.Spent["USD"] != 0.5 || m.UnknownCosts != 1 || m.BillingGroup != nil {
			t.Fatal("service review mixed callers, assignment, periods or unpriced requests")
		}
		if len(m.Limits) != 2 || m.LimitState != "ok" {
			t.Fatalf("unexpected applicable limits: %+v", m.Limits)
		}
		for i, expected := range []struct {
			layer      string
			cap, spent int64
		}{{"group", 1_000_000, 500_000}, {"group_pool", 2_000_000, 750_000}} {
			l := m.Limits[i]
			if l.Group != "eng" || l.Label != "Engineering" || l.Layer != expected.layer || l.Limit != expected.cap || l.Spent == nil || *l.Spent != expected.spent {
				t.Fatalf("wrong %s limit: %+v", expected.layer, l)
			}
		}
		n := accounts[other].Review
		if n.LimitState != "none" || len(n.Limits) != 0 || n.Calls != 0 || len(n.Spent) != 0 || !n.LastRequestAt.Equal(previous) {
			t.Fatal("default, earlier spend or provider test counted for service account")
		}
		members, _ := listMembers(t, e)
		if _, present := members[job]; present || len(members["bob"].Limits) != 2 {
			t.Fatal("review changed the member directory or its limits")
		}
		execOverviewSQL(t, e, `UPDATE quota_settings SET value='{}' WHERE kind='group' AND target='eng'`)
		if readAccountReviews(t, e)[job].Review.LimitState != "unknown" {
			t.Fatal("unreadable policy presented as a known limit")
		}
	})
}

func TestServiceAccountReviewWithoutLedger(t *testing.T) {
	f := newSvcFixture(t)
	id, key, _ := f.createIssue("eng")
	w := f.req("GET", svcPath, "", "", f.admin, 200)
	if strings.Contains(w.Body.String(), `"review"`) || !strings.Contains(w.Body.String(), id) {
		t.Fatal("unavailable ledger hid the account or presented a usage estimate")
	}
	f.req("POST", svcPath+"/"+id+"/disable", `{"revision":2}`, "", f.admin, 200)
	f.call(key.Key, "mock/echo", 401)
}

func TestServiceAccountReviewUnreadableOwner(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if ok, err := e.g.Access.EnsureUser("backup", "Backup", "", []string{"admins"}); err != nil || !ok {
			t.Fatal("could not add the departing administrator")
		}
		affected, _ := serviceAccountIn(t, e, "Weekly report", "eng")
		other, key := serviceAccountIn(t, e, "Daily digest", "eng")
		limitsRequest(t, e, "PUT", svcPath+"/"+affected, "alice", "",
			`{"revision":2,"name":"Weekly report","owner":"backup","groups":["eng"]}`, 200)
		execOverviewSQL(t, e, `UPDATE principals SET groups_json='{"unexpected":true}' WHERE id='backup'`)
		accounts := readAccountReviews(t, e)
		if !accounts[affected].NeedsOwner || !accounts[affected].OwnerUnknown || accounts[other].NeedsOwner || accounts[other].OwnerUnknown {
			t.Fatal("unknown owner eligibility was hidden or applied to an unrelated job")
		}
		var overview struct {
			Pending []access.ServiceOwnerPending `json:"service_accounts_needing_owner"`
		}
		readAsAdmin(t, e, "overview", &overview)
		var pending pendingWork
		readAsAdmin(t, e, "pending", &pending)
		if len(overview.Pending) != 1 || !overview.Pending[0].OwnerUnknown || overview.Pending[0].ID != affected ||
			!slices.Equal(pending.ids(watchOwner), []string{affected}) {
			t.Fatal("unreadable owner blocked overview or left the job out of pending work")
		}
		if accounts[other].Revision != 2 || accounts[affected].Revision != 3 {
			t.Fatal("owner review lost account revisions")
		}
		limitsRequest(t, e, "PUT", svcPath+"/"+other, "alice", "",
			`{"revision":2,"name":"Daily digest","owner":"backup","groups":["eng"]}`, 503)
		limitsRequest(t, e, "POST", svcPath+"/"+other+"/disable", "alice", "", `{"revision":2}`, 200)
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, limitsChat, 401)
		limitsRequest(t, e, "POST", svcPath+"/"+affected+"/disable", "alice", "", `{"revision":3}`, 200)
	})
}
