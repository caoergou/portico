package gateway

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

// The amounts beside a limit are the ones that refuse a request: in the list of
// members, on the page of the member, on their own page and in tollarch status,
// which reads the same address with a key.
func TestPagesShowTheAmountsThatRefuse(t *testing.T) {
	type amounts struct{ spent, held int64 }
	amount := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name, currency string // of the personal limit
		native         meter.Row
		other, browser meter.Row
		want           map[string]amounts
	}{
		{name: "one currency", currency: "USD",
			native: meter.Row{Currency: "USD", Microdollars: amount(14)}, other: meter.Row{Currency: "USD", Microdollars: amount(50)}, browser: meter.Row{Currency: "USD", Microdollars: amount(10)},
			want: map[string]amounts{quota.LayerPerson: {83, 130}, "group_pool": {123, 137}, "key": {5023, 100}}},
		{name: "several currencies", currency: "CNY",
			native:  meter.Row{Currency: "USD", Microdollars: amount(14), NativeCurrency: "CNY", NativeCostMicros: 99, FXRateBps: 1400},
			other:   meter.Row{Currency: "CNY", Microdollars: amount(50), NativeCurrency: "CNY", NativeCostMicros: 50},
			browser: meter.Row{Currency: "EUR", Microdollars: amount(10), NativeCurrency: "EUR", NativeCostMicros: 10},
			// Each amount without an original in CNY rounds up on its own: 3 x 22, 143, 715 and 215.
			want: map[string]amounts{quota.LayerPerson: {66 + 99 + 50 + 143, 715 + 215}, "group_pool": {9 + 14 + 7 + 20 + 40, 137}, "key": {5023, 100}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, e *env) {
				now := midMonth(e)
				setRates(t, e, 0, `{"CNY":0.14,"EUR":2}`, "USD")
				put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
				put("/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":10000}`)
				put(limitsMember+"bob", `{"revision":0,"limits":[{"period":"monthly","currency":"`+tc.currency+`","amount":10000}]}`)
				plain, key := cappedKey(t, e, "bob", "capped", 10_000)
				_, second := cappedKey(t, e, "bob", "second", 10_000)
				job, _ := serviceAccountIn(t, e, "Job", "eng")

				record := func(user, keyID string, at time.Time, r meter.Row) {
					t.Helper()
					r.User, r.KeyID, r.Time, r.RequestID = user, keyID, at, newID()
					r.Status, r.PriceSource = "ok", firstNonEmptyStr(r.PriceSource, "rate_card")
					if err := e.g.Ledger.RecordDurable(r); err != nil {
						t.Fatal(err)
					}
				}
				usd := func(n int64) meter.Row { return meter.Row{Currency: "USD", Microdollars: &n} }
				for range 3 {
					record("bob", key.KeyID, now, usd(3))
				}
				record("bob", key.KeyID, now, tc.native)
				record("bob", second.KeyID, now, tc.other)
				record("bob", "", now, tc.browser)
				record(job, "", now, usd(40))
				record("bob", key.KeyID, now.AddDate(0, -1, 0), usd(5000)) // counts for the key only
				record("bob", key.KeyID, now, meter.Row{Currency: "USD", Microdollars: amount(7000), QuotaExempt: true})
				record("bob", key.KeyID, now, meter.Row{Capability: "model:managed/m", PriceSource: "unknown", CostPending: true}) // finished, cost unknown
				for _, running := range []struct {
					user, key string
					amount    int64
				}{{"bob", key.KeyID, 100}, {"bob", second.KeyID, 30}, {job, "", 7}} {
					id := newID()
					if err := quota.Reserve(t.Context(), e.g.quotaRepo(), id, running.user, "USD", running.amount, now, time.UTC, nil); err != nil {
						t.Fatal(err)
					}
					if _, err := e.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: id, UserID: running.user, KeyID: running.key, Capability: "model:managed/m", CreatedAt: now}); err != nil {
						t.Fatal(err)
					}
				}

				pages := map[string][]portalSpendLimit{}
				for page, credential := range map[string][2]string{"own page": {"bob", ""}, "status": {"", plain}} {
					var body struct{ Limits []portalSpendLimit }
					if err := json.Unmarshal(limitsRequest(t, e, "GET", portalLimitsPath, credential[0], credential[1], "", 200).Body.Bytes(), &body); err != nil {
						t.Fatal(err)
					}
					pages[page] = body.Limits
				}
				people, _ := listMembers(t, e)
				policy := readPolicy(t, e, "bob", "")
				page := policy.Shared
				for _, period := range policy.Periods {
					page = append(page, period.InEffect...)
				}
				for name, rows := range map[string][]memberLimitRow{"list of members": people["bob"].Limits, "page of the member": page} {
					for _, row := range rows {
						pages[name] = append(pages[name], row.portalSpendLimit)
					}
				}
				for name, rows := range pages {
					if want := map[bool]int{true: 3, false: 2}[name == "status"]; len(rows) != want {
						t.Errorf("%s has %d limits, want %d", name, len(rows), want)
					}
					for _, l := range rows {
						want := tc.want[l.Layer]
						if l.Spent == nil || l.Held == nil || l.Remaining == nil || *l.Spent != want.spent || *l.Held != want.held || *l.Remaining != 10_000-want.spent-want.held || l.Unpriced != 1 {
							got, _ := json.Marshal(l)
							t.Errorf("%s: %s, want %+v and one request without a cost", name, got, want)
						}
					}
				}

				bob, err := e.g.Access.PrincipalFor("bob")
				if err != nil {
					t.Fatal(err)
				}
				reserve := func(layer string, amount int64) error {
					caller := *bob
					if layer == "key" {
						caller = *key
						caller.Groups = nil // the shared limit has a case of its own
					}
					err := e.g.withQuotaPolicy(t.Context(), &caller, func(tx access.QuotaTx, policy quotaPolicy) error {
						err := errors.New("no limit in " + layer)
						if layer == quota.LayerPerson {
							err = quota.ReserveInTx(t.Context(), tx, "next", "bob", tc.currency, amount, now, now, policy.calendar, policy.limits, policy.rates)
						} else if held, checkErr := e.g.checkScopedKeyAndSharedPoolsTx(t.Context(), tx, &Call{RequestID: "next", Principal: &caller, Started: now}, "USD", func() (int64, error) { return amount, nil }, policy); held || checkErr != nil {
							err = checkErr
						}
						if err == nil {
							err = errNotKept
						}
						return err
					})
					if errors.Is(err, errNotKept) {
						return nil
					}
					return err
				}
				for layer, want := range tc.want {
					room := 10_000 - want.spent - want.held
					if err := reserve(layer, room); err != nil {
						t.Errorf("%s: %d fit, but: %v", layer, room, err)
					}
					if err := reserve(layer, room+1); !errors.Is(err, access.ErrBudget) {
						t.Errorf("%s: %d is one too many, but: %v", layer, room+1, err)
					}
				}
			})
		})
	}
}
