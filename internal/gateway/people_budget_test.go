package gateway

import (
	"reflect"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

type listedBudget struct {
	Budget  map[string]float64 `json:"monthly_budget"`
	Source  map[string]string  `json:"monthly_budget_source"`
	Unknown bool               `json:"monthly_budget_unknown"`
	State   string             `json:"limit_state"`
}

func listedBudgets(t *testing.T, e *env) map[string]listedBudget {
	t.Helper()
	var got struct {
		People []struct {
			User string `json:"user"`
			listedBudget
		} `json:"people"`
	}
	readAsAdmin(t, e, "people", &got)
	out := map[string]listedBudget{}
	for _, p := range got.People {
		out[p.User] = p.listedBudget
	}
	return out
}

// The members share one read of the limits. Each amount names the level that
// decides, as the policy of the member does.
func TestMembersListNamesTheLevelOfEachMonthlyLimit(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		e.g.Cfg.Users["carol"] = config.User{Email: "carol@example.test"}
		put := func(target, body string) {
			t.Helper()
			limitsRequest(t, e, "PUT", "/admin/api/limits/"+target, "alice", "", body, 200)
		}
		put("everyone", `{"revision":0,"limits":[{"currency":"USD","period":"monthly","amount":1000000},{"currency":"USD","period":"daily","amount":500000}]}`)
		put("groups/eng", `{"revision":0,"limits":[{"currency":"USD","period":"monthly","amount":2000000}]}`)
		put("members/alice", `{"revision":0,"limits":[{"currency":"USD","period":"monthly","amount":3500000}]}`)
		got := listedBudgets(t, e)
		for user, want := range map[string]struct {
			amount float64
			source string
		}{"alice": {3.5, "personal"}, "bob": {2, "group"}, "carol": {1, "everyone"}} {
			if b := got[user]; !reflect.DeepEqual(b.Budget, map[string]float64{"USD": want.amount}) || !reflect.DeepEqual(b.Source, map[string]string{"USD": want.source}) || b.Unknown {
				t.Errorf("%s: %+v, want %v from %s", user, b, want.amount, want.source)
			}
		}

		// INV-03: a limit that cannot be read is unknown, and only for the members it concerns.
		execOverviewSQL(t, e, `UPDATE quota_settings SET value='{' WHERE kind='member' AND target='alice'`)
		got = listedBudgets(t, e)
		if a := got["alice"]; !a.Unknown || a.Budget != nil || a.Source != nil || a.State != limitUnknown {
			t.Errorf("damaged: %+v", a)
		}
		if b := got["bob"]; b.Unknown || b.Budget["USD"] != 2 {
			t.Errorf("another member: %+v", b)
		}
	})
}

// Another group could decide, so the default is not certain. The overview and
// the list of members say the same.
func TestMembersListLeavesTheLimitOpenWithoutTheGroups(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if ok, err := e.g.Access.EnsureUser("erin", "", "", []string{"eng"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":50000000}]}`, 200)
		check := func(when string, unknown bool, amount float64, source string) {
			t.Helper()
			var budget map[string]float64
			var sources map[string]string
			if !unknown {
				budget, sources = map[string]float64{"USD": amount}, map[string]string{"USD": source}
			}
			got := listedBudgets(t, e)
			if b := got["erin"]; b.Unknown != unknown || !reflect.DeepEqual(b.Budget, budget) || !reflect.DeepEqual(b.Source, sources) {
				t.Errorf("%s: %+v", when, b)
			}
			var status overviewStatusResponse
			readAsAdmin(t, e, "overview/status", &status)
			for _, p := range status.People {
				if b := got[p.User]; p.MonthlyBudgetUnknown != b.Unknown || !reflect.DeepEqual(p.MonthlyBudget, b.Budget) {
					t.Errorf("%s: %s is %+v on the overview and %+v in the list", when, p.User, p, b)
				}
			}
		}
		check("known groups", false, 50, "everyone")
		execOverviewSQL(t, e, `UPDATE principals SET groups_json='{' WHERE id='erin'`)
		check("unread groups", true, 0, "")
		limitsRequest(t, e, "PUT", limitsMember+"erin", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":7000000}]}`, 200)
		check("a limit of their own", false, 7, "personal")
	})
}
