package meter

import (
	"database/sql"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// The sum in SQL and the rule for one request are one rule: for every mix of
// status, price, exemption and test they give the same amounts.
func TestSpendInSQLAgreesWithTheRuleForOneRequest(t *testing.T) {
	l, st := openSpendLedger(t)
	at := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	n := 0
	if err := st.WithTx(t.Context(), func(tx *sql.Tx) error {
		for _, status := range []string{"ok", "succeeded", "error", "failed", "aborted", "denied", "unknown", "pending"} {
			for _, source := range []string{"rate_card", "dims", "unknown"} {
				for _, micros := range []any{nil, int64(0), int64(250_000), int64(1) << (n % 40)} {
					for _, currency := range []string{"USD", " cny", ""} {
						for flags := range 8 {
							// The store writes no known source without an amount, and "dims" only with their sum.
							if micros == nil && (source != "unknown" || flags&1 == 0) || source == "dims" && (micros != int64(250_000) || currency != "USD") {
								continue
							}
							capability := "model:m"
							if flags&4 != 0 {
								capability = ProbeCapability + "d"
							}
							n++
							if _, err := tx.Exec(`INSERT INTO ledger_events (id, request_id, user_id, capability, status, microdollars, currency, price_source, cost_pending, quota_exempt, dims_json, created_at)
								VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '[{"dim":"input_tokens","quantity":3,"currency":"USD","cost":0.25,"price_status":"known"}]', ?)`,
								n, n, fmt.Sprint("u", n/50%5), capability, status, micros, currency, source, flags&1, flags>>1&1, formatTimeRFC3339Nano(at)); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]Spend{}
	mustEach(t, l, func(r Row) {
		total, ok := want[r.User]
		if !ok {
			total = newSpend()
		}
		total.add(r)
		want[r.User] = total
	})
	day, before := Period{at, at.AddDate(0, 0, 1)}, Period{at.AddDate(0, 0, -1), at}
	got, err := l.SpendByUser(t.Context(), "", day, before)
	if err != nil || !reflect.DeepEqual(got[0], want) || len(got[1]) != 0 {
		t.Fatalf("SQL: %+v\nrows: %+v\n%v", got, want, err)
	}
	one, err := l.SpendByUser(t.Context(), "u1", day)
	if err != nil || len(one[0]) != 1 || !reflect.DeepEqual(one[0]["u1"], want["u1"]) {
		t.Fatalf("one person: %+v, %v", one, err)
	}
	all := newSpend()
	for user, total := range want {
		all.merge(total)
		// Pages say that this is a part of the amount above it.
		for currency, micros := range total.NotCounted {
			if micros > total.Spent[currency] {
				t.Errorf("%s: more %s is not counted than was spent: %+v", user, currency, total)
			}
		}
	}
	if all.NotCounted["USD"] == 0 || all.NotCounted["USD"] >= all.Spent["USD"] || all.Tests["CNY"] == 0 || all.Pending == 0 {
		t.Errorf("the fixture misses a kind: %+v", all)
	}
}

// Every kind of request that can have a known amount, as the gateway records it.
func TestWhatIsSpent(t *testing.T) {
	stored, _ := openSpendLedger(t)
	at := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	part := []Dim{{Dim: "input_tokens", Quantity: 3, Currency: "USD", Cost: 0.25, PriceStatus: "known"}}
	micros := int64(2_000_000)
	settled := Row{Capability: "tool:x", Status: "ok", Microdollars: &micros, Currency: "USD", PriceSource: "rate_card"}
	with := func(change func(*Row)) Row { r := settled; change(&r); return r }
	for name, l := range map[string]*Ledger{"memory": New(), "sqlite": stored} {
		for i, tc := range []struct {
			name                     string
			row                      Row
			spent, notCounted, tests int64
			pending                  int
		}{
			{"settled", settled, 2_000_000, 0, 0, 0},
			{"failed with usage", with(func(r *Row) { r.Status = "error" }), 2_000_000, 0, 0, 0},
			{"exempt from limits", with(func(r *Row) { r.QuotaExempt = true }), 2_000_000, 2_000_000, 0, 0},
			{"denied with an amount", with(func(r *Row) { r.Status = "denied" }), 2_000_000, 2_000_000, 0, 0},
			{"provider test", with(func(r *Row) { r.Capability = ProbeCapability + "d" }), 0, 0, 2_000_000, 0},
			{"outcome unknown, usage reported", with(func(r *Row) { r.Status, r.Dims = "unknown", part }), 250_000, 250_000, 0, 1},
			{"canceled, a part of the usage known", Row{Capability: "model:m", Status: "aborted", CostPending: true, Dims: part}, 250_000, 250_000, 0, 1},
			{"running", Row{Capability: "model:m", Status: "pending", Dims: part}, 0, 0, 0, 1},
			{"priced by its quantities", Row{Capability: "tool:x", Status: "ok", Dims: part}, 250_000, 0, 0, 0},
		} {
			r := tc.row
			r.User, r.RequestID, r.Time = fmt.Sprint("u", i), fmt.Sprint(name, i), at
			if err := l.Record(r); err != nil {
				t.Fatal(err)
			}
			for _, period := range []Period{{at, at.Add(1)}, {at.AddDate(0, 0, -4), at.AddDate(0, 0, 27)}} {
				got, err := l.SpendByUser(t.Context(), r.User, period)
				if err != nil {
					t.Fatal(err)
				}
				if s := got[0][r.User]; s.Spent["USD"] != tc.spent || s.NotCounted["USD"] != tc.notCounted || s.Tests["USD"] != tc.tests || s.Pending != tc.pending {
					t.Errorf("%s, %s: %+v", name, tc.name, s)
				}
			}
		}
	}
}

// A row in memory can lack the amount and the mark that the store adds. Without an
// outcome it counts toward no limit, as in the store.
func TestSpendWithoutAnOutcomeIsNotCounted(t *testing.T) {
	s := newSpend()
	s.add(Row{Capability: "tool:x", Status: "unknown", Dims: []Dim{{Dim: "call", Quantity: 1, Currency: "USD", Cost: 0.25, PriceStatus: "known"}}})
	if s.Spent["USD"] != 250_000 || s.NotCounted["USD"] != 250_000 {
		t.Errorf("%+v", s)
	}
}

func TestRunningRequestHasNoCostYet(t *testing.T) {
	micros := int64(250_000)
	for _, r := range []Row{
		{CostPending: true, Dims: []Dim{{Dim: "input_tokens", Quantity: 3, Currency: "USD", Cost: 0.25, PriceStatus: "known"}}},
		{Microdollars: &micros, Currency: "USD", PriceSource: "rate_card"},
	} {
		r.Status = "pending"
		if s := r.CostSummary(); len(s.Cost) != 0 || s.PendingCostRows != 1 {
			t.Errorf("%+v", s)
		}
	}
}

// A request that has begun and not ended is pending; a provider test is not, as
// it is no part of what was spent.
func TestRunningProviderTestIsNotPending(t *testing.T) {
	stored, _ := openSpendLedger(t)
	now := time.Now().UTC()
	for name, l := range map[string]*Ledger{"memory": New(), "sqlite": stored} {
		for _, capability := range []string{"model:m", ProbeCapability + "d"} {
			if _, err := l.BeginAttempt(t.Context(), AttemptIntent{RequestID: name + capability, UserID: "bob", Capability: capability, CreatedAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := l.SpendByUser(t.Context(), "bob", Period{now.Add(-time.Hour), now.Add(time.Hour)})
		if err != nil || got[0]["bob"].Pending != 1 {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestSpendRefusesADamagedAmount(t *testing.T) {
	l, st := openSpendLedger(t)
	if _, err := st.DB().Exec(`INSERT INTO ledger_events (id, request_id, user_id, capability, status, microdollars, currency, price_source, created_at)
		VALUES ('a', 'a', 'bob', 'model:m', 'ok', 'damaged', 'USD', 'rate_card', '2026-12-05T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	if got, err := l.MonthlySpend("bob", "2026-12"); err == nil {
		t.Errorf("a damaged amount reads as %+v", got)
	}
}
