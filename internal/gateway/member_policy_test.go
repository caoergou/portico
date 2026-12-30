package gateway

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

func readPolicy(t *testing.T, e *env, user, limits string) memberPolicy {
	t.Helper()
	path := limitsMember + user + "/policy"
	if limits != "" {
		path += "?limits=" + url.QueryEscape(limits)
	}
	var out memberPolicy
	if err := json.Unmarshal(limitsRequest(t, e, "GET", path, "alice", "", "", 200).Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Periods) != 3 || out.Periods[0].Period != quota.Monthly || out.Periods[1].Period != quota.Weekly || out.Periods[2].Period != quota.Daily {
		t.Fatalf("periods: %+v", out.Periods)
	}
	people, _ := listMembers(t, e)
	if limits == "" && people[user].LimitState != out.State {
		t.Fatalf("%s: the list says %s and the policy %s", user, people[user].LimitState, out.State)
	}
	return out
}

func refusal(p memberPolicy) string {
	switch {
	case p.NextRequestRefused == nil:
		return "unknown"
	case *p.NextRequestRefused:
		return "refused"
	}
	return "admitted"
}

func TestMemberPolicyNamesTheLevelThatApplies(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		if got := readPolicy(t, e, "bob", ""); got.State != limitNone || got.Periods[0].Source != "none" || refusal(got) != "admitted" ||
			got.Periods[0].Personal.Status != levelNone || len(got.Shared) != 0 || got.Shared == nil || got.Limits == nil {
			t.Fatalf("nothing set: %+v", got)
		}

		// bob is in two groups. The wider monthly default decides, and only one group sets a weekly one.
		put("/admin/api/budget-pools/ops", `{"name":"Operations","shared_pool_enabled":true,"shared_pool_monthly_micros":2000}`)
		put("/admin/api/groups/ops/members", `{"members":["bob"]}`)
		put("/admin/api/groups/eng/members", `{"members":["bob"]}`)
		put(limitsGroup+"eng", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":300},{"period":"weekly","currency":"USD","amount":90}]}`)
		put(limitsGroup+"ops", monthly(0, 400))
		put(limitsEveryone, `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":200},{"period":"daily","currency":"USD","amount":1000}]}`)
		put(limitsMember+"bob", `{"revision":0,"limits":[{"period":"weekly","currency":"USD","amount":500}]}`)
		now := time.Now()
		seedLimitSpend(t, e, "bob", now, 350)
		if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "running", "bob", "USD", 10, now, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
		if err := e.g.Ledger.RecordDurable(meter.Row{Time: now, User: "bob", RequestID: newID(), Status: "unknown", CostPending: true, Capability: "model:mock/echo"}); err != nil {
			t.Fatal(err)
		}
		got := readPolicy(t, e, "bob", "")
		month, week, day := got.Periods[0], got.Periods[1], got.Periods[2]
		if month.Source != "group" || month.Personal.Status != levelNone || month.Everyone.Limits[0].Amount != 200 || len(month.Group.Limits) != 1 ||
			month.Group.Limits[0] != (policyAmount{Currency: "USD", Amount: 400, Group: "ops", GroupName: "Operations"}) {
			t.Fatalf("month: %+v", month)
		}
		if l := month.InEffect[0]; l.Limit != 400 || l.Group != "ops" || *l.Spent != 350 || *l.Held != 10 || *l.Remaining != 40 || l.Unpriced != 1 || l.State != limitNear {
			t.Fatalf("month in effect: %+v", l)
		}
		if week.Source != "person" || week.Personal.Limits[0].Amount != 500 || week.Group.Limits[0].Amount != 90 || week.InEffect[0].Limit != 500 || week.InEffect[0].Group != "" {
			t.Fatalf("week: %+v", week)
		}
		if day.Source != "everyone" || day.Group.Status != levelNone || day.InEffect[0].Limit != 1000 {
			t.Fatalf("day: %+v", day)
		}
		if len(got.Shared) != 1 || got.Shared[0].Group != "ops" || got.Shared[0].Label != "Operations" || *got.Shared[0].Remaining != 1640 || got.Shared[0].Unpriced != 1 {
			t.Fatalf("shared: %+v", got.Shared)
		}
		if got.Revision != 1 || got.Timezone != "UTC" || len(got.Groups) != 2 || refusal(got) != "admitted" {
			t.Fatalf("member: %+v", got)
		}

		// The preview answers for a proposal and saves nothing.
		if low := readPolicy(t, e, "bob", `[{"period":"monthly","currency":"USD","amount":360}]`); refusal(low) != "refused" || low.State != limitReached ||
			low.Periods[0].Source != "person" || low.Periods[1].Source != "group" || low.Periods[1].InEffect[0].Limit != 90 || low.Limits[0].Amount != 360 {
			t.Fatalf("lower than the use: %+v", low)
		}
		if inherit := readPolicy(t, e, "bob", `[]`); inherit.Periods[1].Source != "group" || refusal(inherit) != "refused" {
			t.Fatalf("inherit: %+v", inherit)
		}
		free := `[{"period":"monthly","unlimited":true},{"period":"weekly","unlimited":true},{"period":"daily","unlimited":true}]`
		if none := readPolicy(t, e, "bob", free); refusal(none) != "admitted" || none.Periods[0].Source != "person" || none.Periods[0].Personal.Status != levelUnlimited ||
			len(none.Periods[0].InEffect) != 0 || none.State != limitOK {
			t.Fatalf("no limit: %+v", none)
		}
		if after := limitsDocument(t, e, "GET", limitsMember+"bob", ""); after.Revision != 1 || after.Limits[0].Amount != 500 {
			t.Fatalf("a preview saved something: %+v", after)
		}

		// The verdict of the preview is the verdict of the next request.
		put(limitsMember+"bob", monthly(1, 360))
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
		// A shared limit that is used up refuses a member who has no limit of their own.
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":2,"limits":`+free+`}`, 200)
		put("/admin/api/budget-pools/ops", `{"shared_pool_monthly_micros":360}`)
		if got := readPolicy(t, e, "bob", ""); refusal(got) != "refused" || got.State != limitReached {
			t.Fatalf("shared limit used up: %+v", got)
		}
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
	})
}

func TestMemberPolicyWhilePaused(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		path := limitsMember + "bob"
		limitsDocument(t, e, "PUT", path, monthly(0, 1000))
		setPause(t, e, path, 1, true)
		// The periods say what applies after spending resumes.
		if got := readPolicy(t, e, "bob", ""); !got.Paused || got.State != limitPaused || refusal(got) != "refused" ||
			got.Periods[0].InEffect[0].Limit != 1000 || got.Periods[0].InEffect[0].State != limitOK {
			t.Fatalf("paused: %+v", got)
		}
		storeOldDocument(t, e, quotaMember, "carol", `[{"currency":"USD","period":"monthly","amount":0}]`)
		if got := readPolicy(t, e, "carol", ""); !got.Paused || got.Limits != nil || got.Periods[0].Source != "unknown" ||
			got.Periods[0].Personal.Status != levelUnknown || refusal(got) != "refused" {
			t.Fatalf("old pause: %+v", got)
		}
		if got := readPolicy(t, e, "carol", `[]`); !got.Paused || got.Limits == nil || got.Periods[0].Source != "none" {
			t.Fatalf("proposal for an old pause: %+v", got)
		}
		// A paused group default is an amount of zero from that group.
		setPause(t, e, limitsGroup+"frugal", 0, true)
		if got := readPolicy(t, e, "dan", ""); got.Paused || got.State != limitPaused || got.Periods[0].Group.Status != levelPaused ||
			got.Periods[0].InEffect[0].State != limitPaused || refusal(got) != "refused" {
			t.Fatalf("paused group: %+v", got)
		}
	})
}

func TestMemberPolicyKeepsUnknownApart(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		exec := func(query string) {
			t.Helper()
			if _, err := e.g.Access.SQLiteStore().DB().Exec(query); err != nil {
				t.Fatal(err)
			}
		}
		if ok, err := e.g.Access.EnsureUser("erin", "", "", []string{"eng"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		exec(`UPDATE principals SET groups_json='{' WHERE id='erin'`)
		limitsDocument(t, e, "PUT", limitsMember+"erin", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`)
		if got := readPolicy(t, e, "erin", ""); !got.GroupsUnknown || got.Periods[0].Source != "unknown" || got.Periods[0].Group.Status != levelUnknown ||
			got.Periods[2].Source != "person" || got.Shared != nil || got.State != limitUnknown || refusal(got) != "unknown" {
			t.Fatalf("unknown groups: %+v", got)
		}
		seedLimitSpend(t, e, "erin", time.Now(), 1000)
		if got := readPolicy(t, e, "erin", ""); refusal(got) != "refused" || got.State != limitReached {
			t.Fatalf("a personal limit that is used up refuses whatever the groups are: %+v", got)
		}

		// A limit whose currency lost its rate.
		limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"EUR":1.1}}}`, 200)
		limitsDocument(t, e, "PUT", limitsMember+"dan", `{"revision":0,"limits":[{"period":"monthly","currency":"EUR","amount":1000}]}`)
		limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":1,"settings":{"timezone":"UTC","exchange_rates":{}}}`, 200)
		if got := readPolicy(t, e, "dan", ""); refusal(got) != "unknown" || len(got.MissingRates) != 1 || got.MissingRates[0] != "EUR" {
			t.Fatalf("missing rate without spend: %+v", got)
		}
		seedLimitSpend(t, e, "dan", time.Now(), 5)
		if got := readPolicy(t, e, "dan", ""); got.State != limitUnknown || got.Periods[0].InEffect[0].Spent != nil || refusal(got) != "unknown" {
			t.Fatalf("missing rate: %+v", got)
		}
		limitsRequest(t, e, "GET", limitsMember+"bob/policy?limits="+url.QueryEscape(`[{"period":"monthly","currency":"EUR","amount":1}]`), "alice", "", "", 400)

		// A shared limit that cannot be read is null, and the member's state is unknown.
		exec(`ALTER TABLE groups RENAME TO away`)
		w := limitsResponse(e, "GET", limitsMember+"bob/policy", "alice", "", "")
		exec(`ALTER TABLE away RENAME TO groups`)
		var got memberPolicy
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Shared != nil || got.State != limitUnknown || refusal(got) != "unknown" {
			t.Fatalf("unreadable shared limit: %d %s", w.Code, w.Body)
		}
		exec(`UPDATE quota_settings SET value='{' WHERE target='erin'`)
		limitsRequest(t, e, "GET", limitsMember+"erin/policy", "alice", "", "", 503)
	})
}

// A preview is the policy that the member has once the same limits are saved.
func TestPreviewEqualsTheSavedPolicy(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":700}]}`, 200)
		seedLimitSpend(t, e, "bob", time.Now(), 90)
		path, revision := limitsMember+"bob", int64(0)
		compare := func(limits string) {
			t.Helper()
			preview := readPolicy(t, e, "bob", limits)
			revision = limitsDocument(t, e, "PUT", path, fmt.Sprintf(`{"revision":%d,"limits":%s}`, revision, limits)).Revision
			saved := readPolicy(t, e, "bob", "")
			preview.Revision = saved.Revision
			if !reflect.DeepEqual(preview, saved) {
				t.Fatalf("%s: preview %+v, saved %+v", limits, preview, saved)
			}
		}
		cases := []string{`[]`, `[{"period":"monthly","currency":"USD","amount":80}]`, `[{"period":"weekly","currency":"USD","amount":100},{"period":"daily","unlimited":true}]`}
		for _, limits := range cases {
			compare(limits)
		}
		revision = setPause(t, e, path, revision, true).Revision
		for _, limits := range cases {
			compare(limits)
		}
		const zero = `[{"period":"monthly","currency":"USD","amount":0}]`
		limitsRequest(t, e, "GET", path+"/policy?limits="+url.QueryEscape(zero), "alice", "", "", 400)
		revision = setPause(t, e, path, revision, false).Revision
		compare(zero)
		if got := readPolicy(t, e, "bob", ""); !got.Paused || got.Limits != nil || got.Periods[0].Source != "unknown" {
			t.Fatalf("amount 0: %+v", got)
		}
	})
}

// readPolicy compares the state with the member list on every call.
func TestListAndPolicyAgreeWhenASharedLimitFails(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		put("/admin/api/budget-pools/design", `{"shared_pool_enabled":true,"shared_pool_monthly_micros":1000}`)
		put("/admin/api/budget-pools/eng", `{"shared_pool_enabled":true,"shared_pool_monthly_micros":1000}`)
		seedLimitSpend(t, e, "carol", time.Now(), 1)
		seedLimitSpend(t, e, "carol", time.Now(), 1)
		// The total of carol's group cannot be added up any more.
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE ledger_events SET microdollars=9000000000000000000, native_cost_micros=0 WHERE user_id='carol'`); err != nil {
			t.Fatal(err)
		}
		if got := readPolicy(t, e, "bob", ""); got.State != limitOK || len(got.Shared) != 1 {
			t.Fatalf("bob is not in the group that fails: %+v", got)
		}
		if ok, err := e.g.Access.EnsureUser("erin", "", "", []string{"design"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if got := readPolicy(t, e, "erin", ""); got.State != limitUnknown || got.Shared != nil || refusal(got) != "unknown" {
			t.Fatalf("erin is in the group that fails: %+v", got)
		}
		// A second group's shared limit can be read and is used up, which is certain too.
		if err := e.g.Access.SetGroupMembersBatch(t.Context(), "eng", []string{"bob", "erin"}); err != nil {
			t.Fatal(err)
		}
		seedLimitSpend(t, e, "bob", time.Now(), 1000)
		if got := readPolicy(t, e, "erin", ""); got.State != limitReached || got.Shared != nil || refusal(got) != "refused" {
			t.Fatalf("one shared limit is used up, one cannot be read: %+v", got)
		}
		setPause(t, e, limitsMember+"erin", 0, true)
		if got := readPolicy(t, e, "erin", ""); got.State != limitPaused || got.Shared != nil || refusal(got) != "refused" {
			t.Fatalf("a pause is certain whatever the shared limit is: %+v", got)
		}
	})
}

// With groups that cannot be read, a default may or may not be the one that decides.
func TestUnknownGroupsLeaveADefaultUncertain(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if ok, err := e.g.Access.EnsureUser("erin", "", "", []string{"eng"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", monthly(0, 50), 200)
		seedLimitSpend(t, e, "erin", time.Now(), 50)
		if got := readPolicy(t, e, "erin", ""); got.State != limitReached || refusal(got) != "refused" {
			t.Fatalf("groups known: %+v", got)
		}
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE principals SET groups_json='{' WHERE id='erin'`); err != nil {
			t.Fatal(err)
		}
		if got := readPolicy(t, e, "erin", ""); got.State != limitUnknown || got.Periods[0].Source != "unknown" || got.Shared != nil || refusal(got) != "unknown" {
			t.Fatalf("groups unknown: %+v", got)
		}
		setPause(t, e, limitsMember+"erin", 0, true)
		if got := readPolicy(t, e, "erin", ""); got.State != limitPaused || refusal(got) != "refused" {
			t.Fatalf("a personal pause is certain: %+v", got)
		}
	})
}

// A zero in one currency of a group refuses, wherever its other currencies sort.
func TestAZeroInOneCurrencyIsPaused(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.125,"XAF":0.002}}}`, 200)
		for i, group := range []string{"eng", "frugal"} { // CNY sorts before USD, XAF after it
			currency := []string{"CNY", "XAF"}[i]
			if err := e.g.Access.SetGroupMembersBatch(t.Context(), group, []string{"erin"}); err != nil {
				t.Fatal(err)
			}
			zero := fmt.Sprintf(`{"revision":0,"limits":[{"period":"monthly","currency":"%s","amount":0},{"period":"monthly","currency":"USD","amount":400}]}`, currency)
			limitsRequest(t, e, "PUT", limitsGroup+group, "alice", "", zero, 200)
			got := readPolicy(t, e, "erin", "")
			if month := got.Periods[0].Group; month.Status != levelPaused || len(month.Limits) != 2 || got.State != limitPaused || refusal(got) != "refused" {
				t.Fatalf("%s: %+v", currency, got)
			}
			limitsRequest(t, e, "PUT", limitsGroup+group, "alice", "", `{"revision":1,"limits":[]}`, 200)
			setPause(t, e, limitsGroup+group, 2, false)
		}
	})
}

// The panel tells a missing rate from other refusals, before and when it saves.
func TestALimitWithoutARateNamesTheCurrency(t *testing.T) {
	e := limitsFixture(t)
	limits := `[{"period":"monthly","currency":"EUR","amount":9}]`
	for _, w := range []*httptest.ResponseRecorder{
		limitsResponse(e, "GET", limitsMember+"bob/policy?limits="+url.QueryEscape(limits), "alice", "", ""),
		limitsResponse(e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":`+limits+`}`),
	} {
		var out struct{ Error struct{ Param string } }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 400 || out.Error.Param != "currency" {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	}
}

func TestMemberPolicyAccess(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	account, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Revision: new(uint64), Name: "robot", Owner: "alice", Groups: []string{"eng"}}, access.AuditEvent{Actor: "alice", RequestID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		user, session, key, query string
		want                      int
	}{
		{"bob", "", "", "", 401}, {"bob", "bob", "", "", 403}, {"bob", "", "ka", "", 403},
		{"nobody", "alice", "", "", 404},
		// A service account has no personal limits, so it has no policy of this kind.
		{account.ID, "alice", "", "", 404},
		{"bob", "alice", "", "?limits=null", 400}, {"bob", "alice", "", "?limits=x", 400},
		{"bob", "alice", "", "?limits=" + url.QueryEscape(`[{"period":"yearly","currency":"USD","amount":1}]`), 400},
	} {
		limitsRequest(t, e, "GET", limitsMember+tc.user+"/policy"+tc.query, tc.session, tc.key, "", tc.want)
	}
}
