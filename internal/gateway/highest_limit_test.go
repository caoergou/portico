package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

// Of several groups the highest limit per member applies, whatever its
// currency, and every page names the one that refuses.
func TestTheHighestGroupLimitAppliesAcrossCurrencies(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		rates := func(revision int, value string) {
			put(limitsSettings, fmt.Sprintf(`{"revision":%d,"settings":{"timezone":"UTC","exchange_rates":%s}}`, revision, value))
		}
		rates(0, `{"CNY":0.125}`)
		put("/admin/api/groups/design/members", `{"members":["bob"]}`)
		put("/admin/api/groups/eng/members", `{"members":["bob"]}`)
		put(limitsGroup+"eng", `{"revision":0,"limits":[{"period":"monthly","currency":"CNY","amount":80000}]}`) // 10,000 in USD
		put(limitsGroup+"design", monthly(0, 1000))
		seedLimitSpend(t, e, "bob", now, 4000)
		bob, err := e.g.Access.PrincipalFor("bob")
		if err != nil {
			t.Fatal(err)
		}
		id, _ := serviceAccountIn(t, e, "Job", "eng", "design")
		seedLimitSpend(t, e, id, now, 4000)

		type shown struct {
			group, currency string
			limit           int64
		}
		reserve := func(p *access.Principal, amount int64) error {
			err := e.g.withQuotaPolicy(t.Context(), p, func(tx access.QuotaTx, policy quotaPolicy) error {
				if err := quota.ReserveInTx(t.Context(), tx, "next", p.User, "USD", amount, now, now, policy.calendar, policy.limits, policy.rates); err != nil {
					return err
				}
				return errRollBack
			})
			if errors.Is(err, errRollBack) {
				return nil
			}
			return err
		}
		check := func(when string, room int64, compared bool, want ...shown) {
			t.Helper()
			for _, p := range []*access.Principal{bob, {User: id, Groups: []string{"eng", "design"}, Kind: access.PrincipalKindService}} {
				if err := reserve(p, room); room > 0 && err != nil {
					t.Errorf("%s: %s within the limit: %v", when, p.User, err)
				}
				if err := reserve(p, room+1); !errors.Is(err, access.ErrBudget) && !errors.Is(err, quota.ErrMissingExchangeRate) {
					t.Errorf("%s: %s above the limit: %v", when, p.User, err)
				}
			}
			var portal struct{ Limits []portalSpendLimit }
			if err := json.Unmarshal(limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 200).Body.Bytes(), &portal); err != nil {
				t.Fatal(err)
			}
			pages := map[string][]portalSpendLimit{"own page": portal.Limits}
			for _, l := range readLimitsMember(t, e, "kb", "").Limits {
				pages["own key"] = append(pages["own key"], l.portalSpendLimit)
			}
			people, _ := listMembers(t, e)
			for _, l := range people["bob"].Limits {
				pages["members"] = append(pages["members"], l.portalSpendLimit)
			}
			policy := readPolicy(t, e, "bob", "")
			month := policy.Periods[0]
			for _, l := range month.InEffect {
				pages["member"] = append(pages["member"], l.portalSpendLimit)
			}
			for page, limits := range pages {
				var got []string
				for _, l := range limits {
					got = append(got, fmt.Sprint(l.Currency, l.Limit))
				}
				var expected []string
				for _, w := range want {
					expected = append(expected, fmt.Sprint(w.currency, w.limit))
				}
				slices.Sort(got)
				slices.Sort(expected)
				if !slices.Equal(got, expected) {
					t.Errorf("%s: %s shows %v, want %v", when, page, got, expected)
				}
			}
			if len(month.Group.Limits) != len(want) || month.NotCompared == compared {
				t.Fatalf("%s: %+v", when, month)
			}
			for i, w := range want {
				if l := month.Group.Limits[i]; l.Group != w.group || l.Currency != w.currency || l.Amount != w.limit {
					t.Errorf("%s: the group level shows %+v, want %+v", when, l, w)
				}
			}
		}
		check("the limit in CNY is worth more", 6000, true, shown{"eng", "CNY", 80000})
		rates(1, `{"CNY":0.001}`)
		put(limitsGroup+"design", monthly(1, 5000))
		check("the limit in USD is worth more", 1000, true, shown{"design", "USD", 5000})

		// A paused group is the lowest one in every currency.
		setPause(t, e, limitsGroup+"eng", 1, true)
		check("the group with the lower limit is paused", 1000, true, shown{"design", "USD", 5000})
		setPause(t, e, limitsGroup+"design", 2, true)
		if policy := readPolicy(t, e, "bob", ""); policy.State != limitPaused || refusal(policy) != "refused" || !errors.Is(reserve(bob, 1), access.ErrBudget) {
			t.Errorf("both groups are paused: %+v", policy)
		}
		setPause(t, e, limitsGroup+"eng", 2, false)
		setPause(t, e, limitsGroup+"design", 3, false)

		// Nothing is guessed without a rate: both apply, as before.
		rates(2, `{}`)
		check("no rate", 0, false, shown{"eng", "CNY", 80000}, shown{"design", "USD", 5000})
		if policy := readPolicy(t, e, "bob", ""); !slices.Equal(policy.MissingRates, []string{"CNY"}) || refusal(policy) != "unknown" {
			t.Errorf("no rate: %v, %s", policy.MissingRates, refusal(policy))
		}
		put(limitsMember+"bob", monthly(0, 9000))
		if month := readPolicy(t, e, "bob", "").Periods[0]; month.NotCompared || month.Source != "person" {
			t.Errorf("a personal limit needs no comparison: %+v", month)
		}
	})
}

var errRollBack = errors.New("roll back")

func TestTheHighestGroupLimitHoldsUnderConcurrency(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.125}}}`, 200)
		limitsRequest(t, e, "PUT", "/admin/api/groups/design/members", "alice", "", `{"members":["bob"]}`, 200)
		limitsRequest(t, e, "PUT", "/admin/api/groups/eng/members", "alice", "", `{"members":["bob"]}`, 200)
		limitsRequest(t, e, "PUT", limitsGroup+"design", "alice", "", monthly(0, 1), 200)
		revision := 0
		admitOneMore(t, e, []string{"kb"}, func(micros int64) {
			limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", fmt.Sprintf(`{"revision":%d,"limits":[{"period":"monthly","currency":"CNY","amount":%d}]}`, revision, 8*micros), 200)
			revision++
		})
	})
}

// A pause of one group leaves its members at most what they had, or refuses,
// also when the limits are compared at a rate.
func TestPauseNeverWidensAConvertedLimit(t *testing.T) {
	rates := map[string]float64{"CNY": 0.125}
	amount := func(group string, p quota.Period, currency string, amount int64) quota.Limit {
		return quota.Limit{Source: group, Period: p, Currency: currency, Amount: amount}
	}
	month, day := quota.Monthly, quota.Daily
	sets := func(group string) [][]quota.Limit {
		return [][]quota.Limit{{}, {amount(group, month, "USD", 100)}, {amount(group, month, "CNY", 1000)}, {amount(group, day, "CNY", 40)},
			{amount(group, month, "USD", 90), amount(group, month, "CNY", 900), amount(group, day, "USD", 6)}}
	}
	// room is what each period allows in USD, or nothing without a limit.
	room := func(limits []quota.Limit) map[quota.Period]int64 {
		out := map[quota.Period]int64{}
		for _, l := range limits {
			usd, err := quota.Convert(l.Amount, l.Currency, "USD", rates)
			if err != nil {
				t.Fatal(err)
			}
			if old, ok := out[l.Period]; !ok || usd < old {
				out[l.Period] = usd
			}
		}
		return out
	}
	for _, first := range sets("a") {
		for _, second := range sets("b") {
			paused := newLimitsDoc(quotaGroup, first).pause().enforced
			for i := range paused {
				paused[i].Source = "a"
			}
			before := room(quota.Effective(rates, append(slices.Clone(first), second...), nil))
			after := room(quota.Effective(rates, append(paused, second...), nil))
			for period, had := range before {
				if now, ok := after[period]; !ok || now > had {
					t.Errorf("%v and %v: %s allows %d after the pause, %d before", first, second, period, now, had)
				}
			}
		}
	}
}
