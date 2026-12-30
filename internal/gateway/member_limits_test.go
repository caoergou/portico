package gateway

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

type listedMember struct {
	User       string           `json:"user"`
	Admin      bool             `json:"admin"`
	LimitState string           `json:"limit_state"`
	Limits     []memberLimitRow `json:"limits"`
	Unpriced   int              `json:"unpriced_requests"`
	LastSeen   *time.Time       `json:"last_seen"`
}

func listMembers(t *testing.T, e *env) (map[string]listedMember, *bool) {
	t.Helper()
	var body struct {
		People []listedMember `json:"people"`
		Set    *bool          `json:"everyone_limit_set"`
	}
	if err := json.Unmarshal(limitsRequest(t, e, "GET", "/admin/api/people", "alice", "", "", 200).Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	out := map[string]listedMember{}
	for _, p := range body.People {
		out[p.User] = p
	}
	return out, body.Set
}

func TestLimitVerdicts(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	row := func(limit, spent, held int64) portalSpendLimit {
		return portalSpendLimit{Limit: limit, Spent: n(spent), Held: n(held), Remaining: n(max(0, limit-spent-held))}
	}
	for _, tc := range []struct {
		name    string
		in      portalSpendLimit
		state   string
		percent int
	}{
		{"just below near", row(1000, 799, 0), limitOK, 79},
		{"near", row(1000, 800, 0), limitNear, 80},
		{"held money counts", row(1000, 700, 100), limitNear, 80},
		{"one unit left is not reached", row(1000, 999, 0), limitNear, 99},
		{"held to the brim", row(1000, 900, 100), limitReached, 100},
		{"over", row(1000, 1250, 0), limitReached, 125},
		{"paused", row(0, 0, 0), limitPaused, -1},
		{"unknown amounts", portalSpendLimit{Limit: 1000}, limitUnknown, -1},
	} {
		got := judgeLimit(tc.in)
		if got.State != tc.state || (got.UsedPercent == nil) != (tc.percent < 0) || (got.UsedPercent != nil && *got.UsedPercent != tc.percent) {
			t.Errorf("%s: %s %v", tc.name, got.State, got.UsedPercent)
		}
	}
	closest := summarizeLimits([]portalSpendLimit{row(1000, 10, 0), row(1000, 850, 0), {Limit: 5}, row(1000, 900, 0)})
	if closest.state != limitNear || *closest.rows[0].UsedPercent != 90 || closest.rows[2].State != limitUnknown {
		t.Fatalf("order: %+v", closest)
	}
}

// The list, the member's own page and the refusal agree about each member.
func TestMemberListShowsEnforcedLimits(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := time.Now().UTC()
		if people, set := listMembers(t, e); people["bob"].LimitState != limitNone || len(people["bob"].Limits) != 0 || set == nil || *set {
			t.Fatalf("nothing set: %+v", people["bob"])
		}
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }

		// A daily limit alone is a limit.
		put(limitsMember+"bob", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`)
		seedLimitSpend(t, e, "bob", now, 500)
		if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "running", "bob", "USD", 350, now, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
		bob := func() listedMember { p, _ := listMembers(t, e); return p["bob"] }
		got := bob()
		if len(got.Limits) != 1 || got.LimitState != limitNear || got.Limits[0].Period != quota.Daily || *got.Limits[0].UsedPercent != 85 {
			t.Fatalf("daily limit: %+v", got)
		}
		own := checkPortalLimits(t, e)
		if len(own) != 1 || *own[0].Spent != *got.Limits[0].Spent || *own[0].Held != *got.Limits[0].Held || own[0].Limit != got.Limits[0].Limit {
			t.Fatalf("the member's own page disagrees: %+v vs %+v", own, got.Limits)
		}

		// A shared limit that is closer comes first and counts the whole group.
		put("/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":860}`)
		got = bob()
		if len(got.Limits) != 2 || got.Limits[0].Layer != "group_pool" || got.Limits[0].Label != "Engineering" || got.Limits[0].Group != "eng" || *got.Limits[0].UsedPercent != 98 {
			t.Fatalf("shared limit: %+v", got.Limits)
		}

		// A request whose cost is unknown is counted beside the known amount.
		if err := e.g.Ledger.RecordDurable(meter.Row{Time: now, User: "bob", RequestID: newID(), Status: "unknown", CostPending: true, Capability: "model:mock/echo"}); err != nil {
			t.Fatal(err)
		}
		if got = bob(); got.Unpriced != 1 || got.Limits[0].Unpriced != 1 || got.Limits[1].Unpriced != 1 {
			t.Fatalf("unknown cost: %+v", got)
		}

		put(limitsMember+"bob", `{"revision":1,"limits":[{"period":"monthly","currency":"USD","amount":0}]}`)
		if got = bob(); got.LimitState != limitPaused {
			t.Fatalf("paused: %+v", got)
		}

		// carol has nothing of her own: the default for everyone, then a deliberate choice of none.
		put(limitsEveryone, monthly(0, 1_000_000))
		people, set := listMembers(t, e)
		if carol := people["carol"]; set == nil || !*set || len(carol.Limits) != 1 || carol.Limits[0].Layer != quota.LayerEveryone {
			t.Fatalf("default: %+v", carol)
		}
		put(limitsMember+"carol", `{"revision":0,"limits":[{"period":"monthly","unlimited":true}]}`)
		if people, _ = listMembers(t, e); people["carol"].LimitState != limitExempt {
			t.Fatalf("no limit by choice: %+v", people["carol"])
		}

		// A limit that cannot be read is unknown, never "no limit".
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE quota_settings SET value='{' WHERE target='carol'`); err != nil {
			t.Fatal(err)
		}
		if people, _ = listMembers(t, e); people["carol"].LimitState != limitUnknown || people["dan"].LimitState != limitOK {
			t.Fatalf("unreadable limit: carol %+v, dan %+v", people["carol"], people["dan"])
		}
	})
}

// The list repeats the verdict of the gateway, which also knows administrators without a group.
func TestMemberListNamesAdministrators(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		e.g.Cfg.OIDC = &config.OIDC{UserClaim: "sub", AdminSubject: "carol"}
		people, _ := listMembers(t, e)
		if !people["alice"].Admin || !people["carol"].Admin || people["bob"].Admin {
			t.Fatalf("administrators: alice %v, carol %v, bob %v", people["alice"].Admin, people["carol"].Admin, people["bob"].Admin)
		}
	})
}

// The page names the zone whose days the limits count, wherever the setting comes from.
func TestMemberListNamesTheZoneOfTheLimits(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		zone := func() string {
			var body struct {
				Zone string `json:"limits_timezone"`
			}
			if err := json.Unmarshal(limitsRequest(t, e, "GET", "/admin/api/people", "alice", "", "", 200).Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			return body.Zone
		}
		if got := zone(); got != "UTC" {
			t.Errorf("default zone = %q", got)
		}
		limitsRequest(t, e, "PUT", "/admin/api/limits/settings", "alice", "", `{"revision":0,"settings":{"timezone":"Asia/Shanghai","exchange_rates":{}}}`, 200)
		if got := zone(); got != "Asia/Shanghai" {
			t.Errorf("zone after the change = %q", got)
		}
	})
}

type overviewMember struct {
	User   string           `json:"user"`
	Limits []memberLimitRow `json:"limits"`
	State  string           `json:"limit_state"`
}

// overviewLimits reads the limits on the overview, and who is near a monthly one.
func overviewLimits(t *testing.T, e *env) (map[string]overviewMember, []string) {
	t.Helper()
	var got struct {
		Budget struct {
			Members []overviewMember `json:"members"`
			Near    []struct {
				User string `json:"user"`
			} `json:"near_budget"`
		} `json:"budget"`
	}
	readAsAdmin(t, e, "overview", &got)
	out, near := map[string]overviewMember{}, []string{}
	for _, m := range got.Budget.Members {
		out[m.User] = m
	}
	for _, m := range got.Budget.Near {
		near = append(near, m.User)
	}
	return out, near
}

// The overview names the limit that decides, as Members does, and every other one that refuses.
func TestOverviewNamesTheLimitThatRefuses(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		limit := func(period string, amount int) string {
			return fmt.Sprintf(`{"period":%q,"currency":"USD","amount":%d}`, period, amount)
		}
		own := func(user string, limits ...string) {
			put(limitsMember+user, `{"revision":0,"limits":[`+strings.Join(limits, ",")+`]}`)
		}
		for user, group := range map[string]string{"weekly": "eng", "both": "eng", "near": "eng", "shared": "design", "fine": "eng", "stopped": "eng"} {
			if ok, err := e.g.Access.EnsureUser(user, "", "", []string{group}); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
		own("bob", limit("monthly", 1000), limit("daily", 100))
		own("weekly", limit("weekly", 100))
		own("both", limit("monthly", 110), limit("weekly", 90), limit("daily", 50))
		own("near", limit("monthly", 1000), limit("daily", 110))
		own("shared", limit("monthly", 1000))
		own("fine", limit("monthly", 1000), limit("daily", 1000))
		own("stopped", limit("monthly", 0), limit("daily", 50))
		put("/admin/api/budget-pools/design", `{"name":"Design","shared_pool_enabled":true,"shared_pool_daily_micros":100,"shared_pool_monthly_micros":5000}`)
		for _, user := range []string{"bob", "weekly", "both", "near", "shared", "fine", "stopped"} {
			seedLimitSpend(t, e, user, time.Now(), 100)
		}
		members, _ := listMembers(t, e)
		overview, _ := overviewLimits(t, e)
		for user, want := range map[string]struct {
			state  string
			period quota.Period
			layer  string
			rows   int
		}{
			"bob":     {limitReached, quota.Daily, quota.LayerPerson, 2},
			"weekly":  {limitReached, quota.Weekly, quota.LayerPerson, 1},
			"both":    {limitReached, quota.Daily, quota.LayerPerson, 3}, // the week refuses for longer than the day
			"near":    {limitNear, quota.Daily, quota.LayerPerson, 2},
			"shared":  {limitReached, quota.Daily, "group_pool", 2},
			"fine":    {limitOK, quota.Daily, quota.LayerPerson, 2},
			"stopped": {limitPaused, quota.Monthly, quota.LayerPerson, 2},
		} {
			got, listed := overview[user], members[user]
			if len(got.Limits) != want.rows || got.State != want.state || got.Limits[0].State != want.state || got.Limits[0].Period != want.period || got.Limits[0].Layer != want.layer {
				t.Errorf("%s: %+v", user, got)
				continue
			}
			if listed.LimitState != got.State || !reflect.DeepEqual(listed.Limits[0], got.Limits[0]) {
				t.Errorf("%s: the overview says %s %+v, Members says %s %+v", user, got.State, got.Limits[0], listed.LimitState, listed.Limits[0])
			}
			for _, l := range listed.Limits {
				if l.State == limitReached && !slices.ContainsFunc(got.Limits, func(o memberLimitRow) bool { return reflect.DeepEqual(o, l) }) {
					t.Errorf("%s: the overview leaves out %+v", user, l)
				}
			}
		}
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
	})
}

// Damaged limits of one group refuse the requests of its members, and only theirs.
// What their personal limit says is still certain, as with unread groups.
func TestDamagedGroupLimitsKeepThePersonalOneCertain(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		for _, user := range []string{"open", "used"} {
			if ok, err := e.g.Access.EnsureUser(user, "", "", []string{"eng"}); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
		put(limitsGroup+"eng", monthly(0, 1_000_000))
		put(limitsEveryone, monthly(0, 100)) // must not stand in for the group
		put(limitsMember+"bob", monthly(0, 1_000_000))
		put(limitsMember+"used", monthly(0, 900))
		seedLimitSpend(t, e, "bob", time.Now(), 900_000)
		seedLimitSpend(t, e, "used", time.Now(), 900)
		seedLimitSpend(t, e, "open", time.Now(), 900)
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 200)

		execOverviewSQL(t, e, `UPDATE quota_settings SET value='{' WHERE kind='group' AND target='eng'`)
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 503)
		limitsRequest(t, e, "GET", "/portal/api/me/limits", "bob", "", "", 503)

		members, _ := listMembers(t, e)
		overview, near := overviewLimits(t, e)
		for user, want := range map[string]string{"bob": limitUnknown, "open": limitUnknown, "used": limitReached, "carol": limitOK} {
			if members[user].LimitState != want || overview[user].State != want {
				t.Errorf("%s: Members says %s, the overview %s, want %s", user, members[user].LimitState, overview[user].State, want)
			}
		}
		slices.Sort(near)
		if !slices.Equal(near, []string{"bob", "used"}) {
			t.Errorf("near a personal limit: %v", near)
		}
		var status overviewStatusResponse
		readAsAdmin(t, e, "overview/status", &status)
		budgets := listedBudgets(t, e)
		for user, amount := range map[string]float64{"bob": 1, "open": 0, "used": 0.0009} {
			b := budgets[user]
			if b.Unknown != (amount == 0) || b.Budget["USD"] != amount {
				t.Errorf("%s: %+v", user, b)
			}
			i := slices.IndexFunc(status.People, func(p overviewPerson) bool { return p.User == user })
			if p := status.People[i]; p.MonthlyBudgetUnknown != b.Unknown || p.MonthlyBudget["USD"] != amount {
				t.Errorf("%s in the status: %+v", user, p)
			}
		}
	})
}
