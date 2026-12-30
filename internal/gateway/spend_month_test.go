package gateway

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

type spendAnswers struct {
	People struct {
		Zone   string       `json:"limits_timezone"`
		Period meter.Period `json:"usage_period"`
		Start  time.Time    `json:"month_start"`
		People []struct {
			User     string             `json:"user"`
			Calls    int                `json:"calls"`
			Unknown  int                `json:"pending_cost_rows"`
			Spent    map[string]float64 `json:"spent"`
			TestCost map[string]float64 `json:"test_cost"`
			Limits   []memberLimitRow   `json:"limits"`
		} `json:"people"`
	}
	Overview struct {
		meter.CostSummary
		TestCost map[string]float64  `json:"test_cost"`
		Daily    []meter.CostSummary `json:"daily"`
		ByGroup  []meter.CostSummary `json:"by_group"`
		ByPerson []struct {
			User string `json:"user"`
			meter.CostSummary
		} `json:"by_person"`
		Budget struct {
			Month string    `json:"month"`
			Start time.Time `json:"month_start"`
			Near  []struct {
				User  string  `json:"user"`
				Spent float64 `json:"spent"`
			} `json:"near_budget"`
		} `json:"budget"`
	}
	Limits struct {
		Limits []portalSpendLimit `json:"limits"`
	}
	Daily struct {
		Zone         string     `json:"month_timezone"`
		Start        time.Time  `json:"month_start"`
		ByCapability []capTotal `json:"by_capability"`
	}
	Usage struct {
		MonthStart time.Time          `json:"month_start"`
		Summary    memberUsageSummary `json:"summary"`
	}
}

func readSpendAnswers(t *testing.T, e *env, user string, month meter.Period) (a spendAnswers) {
	t.Helper()
	for _, page := range []struct {
		user, path string
		into       any
	}{
		{"alice", "/admin/api/people", &a.People}, {"alice", "/admin/api/overview?" + url.Values{"from": {month.From.Format(time.DateOnly)}, "to": {time.Now().UTC().Format(time.DateOnly)}}.Encode(), &a.Overview},
		{user, "/portal/api/me/limits", &a.Limits}, {user, "/portal/api/usage/daily", &a.Daily},
		{user, "/portal/api/usage?" + url.Values{"from": {month.From.Format(time.RFC3339)}, "to": {month.To.Format(time.RFC3339)}}.Encode(), &a.Usage},
	} {
		w := limitsResponse(e, http.MethodGet, page.path, page.user, "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", page.path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), page.into); err != nil {
			t.Fatalf("GET %s: %v", page.path, err)
		}
	}
	return a
}

// One member, one month and every kind of request: Overview, Members, Models &
// limits and My usage show the same amount spent, and as many requests without a
// settled cost.
func TestSpentIsTheSameOnEveryPage(t *testing.T) {
	const (
		settled, native, exempt, partial, outcome, denied = 1_180_000, 700_000, 50_000, 3_000, 5_000, 7_000
		counted                                           = settled + native
		spent                                             = counted + exempt + partial + outcome + denied
		tested, held, service                             = 200_000, 840_000, 90_000
		unknown                                           = 4 // the partial one, the one without an outcome and two that run
	)
	same := func(t *testing.T, where string, got float64, micros int64) {
		t.Helper()
		if math.Abs(got-float64(micros)/1e6) > 1e-9 {
			t.Errorf("%s: %v, want %v", where, got, float64(micros)/1e6)
		}
	}
	for _, tc := range []struct {
		zone    string
		carried bool // the zone changed from UTC in this month
	}{{"UTC", false}, {"Asia/Shanghai", false}, {"Asia/Kolkata", false}, {"Asia/Shanghai", true}} {
		zone := tc.zone
		name := zone
		if tc.carried {
			name += " after a change"
		}
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, e *env) {
				const user = "bob"
				limitsRequest(t, e, "PUT", limitsSettings, "alice", "", fmt.Sprintf(`{"revision":0,"settings":{"timezone":%q,"exchange_rates":{"CNY":0.14}}}`, zone), 200)
				limitsRequest(t, e, "PUT", limitsMember+user, "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":2000000}]}`, 200)
				loc, err := time.LoadLocation(zone)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				from, to := quota.Window(now, loc, quota.Monthly)
				// The change above keeps the month that has begun. Say when it was: never,
				// or in the first half hour of this month, which then has the one before in it.
				settings := storedQuotaSettings{quotaSettings: quotaSettings{Timezone: zone, ExchangeRates: map[string]float64{"CNY": 0.14}}}
				if tc.carried {
					settings.Shift = &quotaZoneShift{Previous: "UTC", ChangedAt: from.Add(30 * time.Minute).UTC(), Starts: map[quota.Period]time.Time{}}
					from, _ = quota.Window(from, time.UTC, quota.Monthly)
					settings.Shift.Starts[quota.Monthly] = from
				}
				document, err := json.Marshal(settings)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `UPDATE quota_settings SET value = ? WHERE kind = ?`), string(document), quotaGateway); err != nil {
					t.Fatal(err)
				}
				month := meter.Period{From: from.UTC(), To: to.UTC()}

				record := func(at time.Time, micros int64, change func(*meter.Row)) {
					t.Helper()
					row := meter.Row{Time: at, RequestID: newID(), User: user, Capability: "tool:x", Status: "ok", Microdollars: &micros, Currency: "USD", PriceSource: "rate_card"}
					change(&row)
					if err := e.g.Ledger.RecordDurable(row); err != nil {
						t.Fatal(err)
					}
				}
				known := func(micros int64) []meter.Dim {
					return []meter.Dim{{Dim: "input_tokens", Quantity: 9, Currency: "USD", Cost: float64(micros) / 1e6, PriceStatus: "known"}}
				}
				start := month.From.Add(time.Minute) // in Shanghai this is the month before in UTC
				record(start, settled, func(*meter.Row) {})
				record(start, native, func(r *meter.Row) { r.NativeCurrency, r.NativeCostMicros, r.FXRateBps = "CNY", 5_000_000, 1400 })
				record(start, exempt, func(r *meter.Row) { r.QuotaExempt = true })
				record(start, 0, func(r *meter.Row) {
					r.Capability, r.Status, r.CostPending, r.Microdollars, r.Dims = "model:mock/echo", "aborted", true, nil, known(partial)
				})
				record(start, 0, func(r *meter.Row) {
					r.Capability, r.Status, r.Microdollars, r.Dims = "model:mock/echo", "unknown", nil, known(outcome)
				})
				record(start, denied, func(r *meter.Row) { r.Status, r.Dims = "denied", known(denied) })
				record(start, tested, func(r *meter.Row) { r.Capability = meter.ProbeCapability + "d" })
				record(start, 0, func(r *meter.Row) {
					r.Capability, r.Status, r.CostPending, r.Microdollars, r.Dims = "model:mock/echo", "pending", true, nil, known(250_000)
				})
				record(start, 0, func(r *meter.Row) {
					r.Capability, r.Status, r.CostPending, r.Microdollars = meter.ProbeCapability+"d", "unknown", true, nil
				})
				record(start, service, func(r *meter.Row) {
					r.User, r.PrincipalKind = "svc_report", new(string(access.PrincipalKindService))
				})
				for _, outside := range []time.Time{month.From.Add(-time.Minute), month.To} {
					record(outside, 64_000_000, func(*meter.Row) {})
				}
				running := newID()
				if _, err := e.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: running, UserID: user, Capability: "model:mock/echo", CreatedAt: now}); err != nil {
					t.Fatal(err)
				}
				if err := quota.Reserve(t.Context(), e.g.quotaRepo(), running, user, "USD", held, now, loc, nil); err != nil {
					t.Fatal(err)
				}

				a := readSpendAnswers(t, e, user, month)
				if !a.People.Period.From.Equal(month.From) || !a.People.Period.To.Equal(month.To) {
					t.Fatalf("caller usage period %v does not match %v", a.People.Period, month)
				}
				if !a.Usage.MonthStart.Equal(month.From) {
					t.Errorf("%s: My usage starts the month at %v", zone, a.Usage.MonthStart)
				}
				if a.People.Zone != zone || a.Daily.Zone != zone || a.Overview.Budget.Month != now.In(loc).Format("2006-01") {
					t.Errorf("%s: the pages name %q, %q and the month %s", zone, a.People.Zone, a.Daily.Zone, a.Overview.Budget.Month)
				}
				var named time.Time
				if tc.carried {
					named = month.From
				}
				if !a.People.Start.Equal(named) || !a.Overview.Budget.Start.Equal(named) || !a.Daily.Start.Equal(named) {
					t.Errorf("%s: Members, Overview and Models & limits start the month at %v, %v and %v, want %v", zone, a.People.Start, a.Overview.Budget.Start, a.Daily.Start, named)
				}
				for _, person := range a.People.People {
					if person.User != user {
						if person.Calls != 0 || len(person.Spent) != 0 || person.Unknown != 0 {
							t.Errorf("%s Members, not bob: %+v", zone, person)
						}
						continue
					}
					if person.Unknown != unknown {
						t.Errorf("%s Members: %d unknown costs", zone, person.Unknown)
					}
					same(t, zone+" Members", person.Spent["USD"], spent)
					same(t, zone+" Members, tests", person.TestCost["USD"], tested)
					if len(person.Limits) != 1 || person.Limits[0].NotCounted["USD"] == 0 {
						t.Errorf("%s Members: %+v", zone, person.Limits)
					}
				}
				var thisMonth float64
				unknownCosts := 0
				for _, c := range a.Daily.ByCapability {
					thisMonth += c.Cost["USD"]
					unknownCosts += c.PendingCostRows + c.UnpricedRows
				}
				if inUsage := a.Usage.Summary.PendingCostRows + a.Usage.Summary.UnpricedRows; unknownCosts != unknown || inUsage != unknown {
					t.Errorf("%s: Models & limits has %d unknown costs, My usage %d", zone, unknownCosts, inUsage)
				}
				same(t, zone+" Models & limits, this month", thisMonth, spent)
				same(t, zone+" My usage", a.Usage.Summary.Cost["USD"], spent)
				if len(a.Limits.Limits) != 1 {
					t.Fatalf("limits: %+v", a.Limits.Limits)
				}
				limit := a.Limits.Limits[0]
				same(t, zone+" the limit counts", float64(*limit.Spent)/1e6, counted)
				same(t, zone+" the limit and what it leaves out", float64(*limit.Spent)/1e6+limit.NotCounted["USD"], spent)
				if *limit.Held != held || *limit.Remaining != 0 {
					t.Errorf("%s: held %d, left %d", zone, *limit.Held, *limit.Remaining)
				}
				near := false
				for _, n := range a.Overview.Budget.Near {
					if n.User == user {
						near = true
						same(t, zone+" near a limit, held money included as in Members", n.Spent, counted+held)
					}
				}
				if !near {
					t.Errorf("%s: nobody is near a limit", zone)
				}
				// The range of the overview has UTC days, so it is this month only in UTC.
				if zone == "UTC" {
					for _, person := range a.Overview.ByPerson {
						if person.User == user {
							same(t, "Overview", person.Cost["USD"], spent)
							if person.PendingCostRows != unknown {
								t.Errorf("Overview, person: %d unknown costs", person.PendingCostRows)
							}
						}
					}
					same(t, "Overview, everyone", a.Overview.Cost["USD"], spent+service)
					inDays, inGroups := 0, 0
					for _, c := range a.Overview.Daily {
						inDays += c.PendingCostRows
					}
					for _, c := range a.Overview.ByGroup {
						inGroups += c.PendingCostRows
					}
					if a.Overview.PendingCostRows != unknown || inDays != unknown || inGroups != unknown {
						t.Errorf("Overview: %d unknown costs, %d in the days, %d in the groups", a.Overview.PendingCostRows, inDays, inGroups)
					}
					same(t, "Overview, tests", a.Overview.TestCost["USD"], tested)
				}
			})
		})
	}
}

// An amount without an exchange rate stands beside the others on every page,
// and a limit that cannot be compared has no amount.
func TestSpentInACurrencyWithoutARate(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":2000000}]}`, 200)
		for currency, micros := range map[string]int64{"USD": 1_000_000, "EUR": 3_000_000} {
			if err := e.g.Ledger.RecordDurable(meter.Row{Time: time.Now(), RequestID: newID(), User: "bob", Capability: "tool:x", Status: "ok",
				Microdollars: &micros, Currency: currency, PriceSource: "rate_card", QuotaExempt: currency == "USD"}); err != nil {
				t.Fatal(err)
			}
		}
		from, to := keyMonthWindow(time.Now())
		a := readSpendAnswers(t, e, "bob", meter.Period{From: from, To: to})
		answers := map[string]map[string]float64{"My usage": a.Usage.Summary.Cost, "Overview": a.Overview.Cost, "Models & limits": {}}
		for _, c := range a.Daily.ByCapability {
			for currency, amount := range c.Cost {
				answers["Models & limits"][currency] += amount
			}
		}
		for _, person := range a.People.People {
			if person.User == "bob" {
				answers["Members"] = person.Spent
			}
		}
		for page, got := range answers {
			if len(answers) != 4 || len(got) != 2 || got["USD"] != 1 || got["EUR"] != 3 {
				t.Errorf("%s: %v", page, got)
			}
		}
		if l := a.Limits.Limits[0]; l.Spent != nil || l.NotCounted["USD"] != 1 {
			t.Errorf("limit: %+v", l)
		}
	})
}

// Without the settings the pages count the UTC month and say so.
func TestSpendMonthWithoutSettings(t *testing.T) {
	e := limitsFixture(t)
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`DROP TABLE quota_settings`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC)
	if m := e.g.spendMonthAt(t.Context(), now); m.Zone != "UTC" || m.Name != "2026-12" || m.Carried || !m.contains(now) {
		t.Errorf("%+v", m)
	}
}

// Only a change of the zone makes a month start on another day than its first.
func TestSpendMonthAfterAChangeOfZone(t *testing.T) {
	e := limitsFixture(t)
	changed := time.Date(2026, 11, 30, 16, 30, 0, 0, time.UTC)
	settings, err := storedQuotaSettings{quotaSettings: quotaSettings{Timezone: "UTC"}}.update(quotaSettings{Timezone: "Asia/Shanghai", ExchangeRates: map[string]float64{}}, changed)
	if err != nil {
		t.Fatal(err)
	}
	document, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{}}}`, 200)
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE quota_settings SET value = ? WHERE kind = ?`, string(document), quotaGateway); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at, from time.Time
		name     string
		start    any
	}{
		{changed.Add(time.Hour), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), "2026-12", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{changed.AddDate(0, 1, 5), time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC), "2027-01", nil},
	} {
		month, answer := e.g.spendMonthAt(t.Context(), tc.at), map[string]any{}
		month.nameStart(answer)
		if !month.From.Equal(tc.from) || month.Name != tc.name || month.Zone != "Asia/Shanghai" || answer["month_start"] != tc.start {
			t.Errorf("at %v: %+v, %v", tc.at, month, answer)
		}
	}
}
