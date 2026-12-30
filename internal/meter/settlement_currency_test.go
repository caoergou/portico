package meter

import (
	"maps"
	"math"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSettlementCurrency(t *testing.T) {
	stored, st := openSpendLedger(t)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	for name, l := range map[string]*Ledger{"memory": New(), "store": stored} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			for _, tc := range []struct {
				id, currency string
				amount       int64
				pending      bool
				want         string
			}{
				{"paid", " cny ", 250_000, false, "CNY"},
				{"free", "USD", 0, false, "USD"},
				{"legacy", "", 125_000, false, "USD"},
				{"invalid", "US$", 500_000, false, ""},
				{"bad-zero", "EU", 0, false, ""},
				{"unpriced", "usd", 50_000, true, ""},
			} {
				id, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: tc.id, UserID: "alice", Capability: "model:x", CreatedAt: now})
				if err != nil {
					t.Fatal(err)
				}
				if err := l.SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "ok", Currency: tc.currency, Microdollars: &tc.amount, CostPending: tc.pending, SettledAt: now}); err != nil {
					t.Fatal(err)
				}
				rows, err := l.QueryHistory(ctx, UsageFilter{RequestID: tc.id})
				if err != nil || len(rows) != 1 {
					t.Fatalf("%s: %d rows, %v", tc.id, len(rows), err)
				}
				ev := rows[0]
				value, currency, settled := EventRow(ev).SettledAmount()
				if tc.want == "" {
					if !ev.CostPending || ev.Microdollars != nil || ev.PriceSource != "unknown" || settled {
						t.Errorf("%s: pending %t, has amount %t, source %q, settled %t", tc.id, ev.CostPending, ev.Microdollars != nil, ev.PriceSource, settled)
					}
				} else if ev.CostPending || !settled || currency != tc.want || value != tc.amount {
					t.Errorf("%s: pending %t, settled %t, %d %q", tc.id, ev.CostPending, settled, value, currency)
				}
			}
			amount := int64(20_000)
			if err := l.Record(Row{RequestID: "record", Time: now, User: "alice", Capability: "tool:x", Status: "ok", Microdollars: &amount, Currency: "US$"}); err != nil {
				t.Fatal(err)
			}
			if err := l.Record(Row{RequestID: "dimension", Time: now, User: "alice", Capability: "tool:x", Status: "ok", Dims: []Dim{{Dim: "calls", Currency: "US$", Cost: 0.1}}}); err != nil {
				t.Fatal(err)
			}
			if name == "store" {
				amounts, calls, err := ReadRollupTotals(ctx, st, "user", "alice", now, now.Add(time.Hour))
				if err != nil || calls != 3 || !maps.Equal(amounts, map[string]int64{"USD": 125_000, "CNY": 250_000}) {
					t.Errorf("rollups: %v, %d calls, %v", amounts, calls, err)
				}
				// An older writer stored an amount despite an invalid currency.
				if _, err := st.DB().Exec(`UPDATE ledger_events SET currency='US$', microdollars=500000, price_source='rate_card', cost_pending=0 WHERE request_id='invalid'`); err != nil {
					t.Fatal(err)
				}
				checkHistoricalCurrency(t, l, st, now)
			}
			for _, f := range []UsageFilter{{CostPending: true}, {Unsettled: true}} {
				rows, err := l.QueryHistory(ctx, f)
				if err != nil || len(rows) != 5 {
					t.Errorf("pending history: %d rows, %v", len(rows), err)
				}
				for _, ev := range rows {
					if !ev.CostPending || EventRow(ev).CostSettled() {
						t.Errorf("request %s disagrees with the pending filter", ev.RequestID)
					}
				}
			}
			usage, err := l.AggregateUsage(ctx, UsageFilter{})
			if err != nil || usage.Total.CostPendingCount != 5 || usage.Total.RequestCount != 8 || !maps.Equal(usage.Total.MicrosByCurrency, map[string]int64{"CNY": 250_000, "USD": 125_000}) {
				t.Errorf("aggregate: %+v, %v", usage.Total, err)
			}
			month := mustMonthlySpend(t, l, "alice", "2026-12")
			if month.PendingCostRows != 5 || !maps.Equal(month.Cost, map[string]float64{"CNY": 0.25, "USD": 0.125}) {
				t.Errorf("spend: %+v", month)
			}
			budget, err := l.UserMonthlyMicrodollars(ctx, "alice", "2026-12")
			if err != nil || budget.PendingCostRows != 5 || budget.SettledRows != 2 || budget.SpentMicrodollars != 125_000 {
				t.Errorf("budget: %+v, %v", budget, err)
			}
		})
	}
}

// A stored flag predating validation must not turn into a settled charge on a
// reduced read. A raw archive still contains the original, unmodified fields.
func checkHistoricalCurrency(t *testing.T, l *Ledger, st *access.SQLiteStore, at time.Time) {
	t.Helper()
	ctx := t.Context()
	seen := map[string]int{}
	check := func(view string, pending bool) {
		seen[view]++
		if !pending {
			t.Errorf("%s reports an invalid currency as settled", view)
		}
	}
	if err := st.VisitExportRows(ctx, access.UsageFilter{RequestID: "invalid"}, func(raw access.LedgerEvent) error {
		if raw.CostPending || raw.Microdollars == nil || *raw.Microdollars != 500_000 || raw.Currency != "US$" {
			t.Error("raw archive no longer holds the original amount and flag")
		}
		row := EventRow(LedgerEvent(raw))
		_, _, ok := row.SettledAmount()
		check("export", !ok && row.CostPending)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f := UsageFilter{RequestID: "invalid", CostPending: true, Evidence: true}
	if err := l.EachCost(ctx, f, false, func(r Row) { check("cost", r.CostPending) }); err != nil {
		t.Fatal(err)
	}
	if err := l.EachOutline(ctx, f, func(_ RowRef, r Row) { check("outline", r.CostPending) }); err != nil {
		t.Fatal(err)
	}
	if err := l.VisitStats(ctx, at, at.Add(time.Hour), func(r StatsRow) {
		if r.RequestID == "invalid" {
			check("stats", r.CostPending)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.VisitRequestEvents(ctx, at, at.Add(time.Hour), func(r Row) {
		if r.RequestID == "invalid" {
			check("events", r.CostPending)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(seen, map[string]int{"cost": 1, "outline": 1, "stats": 1, "events": 1, "export": 1}) {
		t.Errorf("expected one legacy row in each view, got %v", seen)
	}
}

// SQL groups by the stored spelling. Merging two groups that spell the same
// currency differently must not wrap their total into a negative charge.
func TestCurrencyVariantTotalsSaturate(t *testing.T) {
	stored, st := openSpendLedger(t)
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	for _, query := range []string{
		`INSERT INTO ledger_events (id, request_id, user_id, capability, status, price_source, currency, microdollars, created_at)
			VALUES ('a','a','alice','model:x','ok','rate_card','USD',9223372036854775807,'2026-12-11T12:00:00.000000000Z'),
			       ('b','b','alice','model:x','ok','rate_card','usd',1,'2026-12-11T12:00:00.000000000Z')`,
		`INSERT INTO usage_window_rollups (scope_kind, scope_id, bucket_start, currency, settled_micros, request_count)
			VALUES ('user','alice','2026-12-11T12:00:00.000000000Z','USD',9223372036854775807,1),
			       ('user','alice','2026-12-11T12:00:00.000000000Z','usd',1,1)`,
	} {
		if _, err := st.DB().Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	usage, err := stored.AggregateUsage(t.Context(), UsageFilter{})
	if err != nil || usage.Total.MicrosByCurrency["USD"] != math.MaxInt64 {
		t.Errorf("aggregate: %v, %v", usage.Total.MicrosByCurrency, err)
	}
	totals, _, err := ReadRollupTotals(t.Context(), st, "user", "alice", at, at.Add(time.Hour))
	if err != nil || totals["USD"] != math.MaxInt64 {
		t.Errorf("rollup: %v, %v", totals, err)
	}
}

func TestDimensionCurrencyVariantAmounts(t *testing.T) {
	stored, _ := openSpendLedger(t)
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		id      string
		first   float64
		second  Dim
		want    int64
		pending bool
	}{
		{"saturate", 5e12, Dim{Currency: " usd ", Cost: 5e12}, math.MaxInt64, false},
		{"round-once", 0.0000004, Dim{Currency: " usd ", Cost: 0.0000004}, 1, false},
		{"free", 0, Dim{Currency: " usd ", Cost: 0}, 0, false},
		{"negative", -5, Dim{Currency: " usd ", Cost: 1}, 0, true},
		{"missing-currency", 1, Dim{Cost: 2}, 0, true},
		{"missing-free-currency", 1, Dim{PriceStatus: "known"}, 0, true},
		{"missing-unit-currency", 1, Dim{UnitPrice: 4}, 0, true},
	} {
		tc.second.Dim = "tokens"
		row := Row{Time: at, RequestID: tc.id, User: tc.id, Capability: "tool:x", Status: "ok", Dims: []Dim{
			{Dim: "calls", Currency: "USD", Cost: tc.first},
			tc.second,
		}}
		check := func(view string, r Row) {
			t.Helper()
			micros, code, ok := r.SettledAmount()
			if ok == tc.pending || r.CostSettled() != ok || ok && (code != "USD" || micros != tc.want) {
				t.Errorf("%s/%s: settled %t, %d %q", tc.id, view, ok, micros, code)
			}
		}
		check("direct", row)
		for view, ledger := range map[string]*Ledger{"memory": New(), "store": stored} {
			if err := ledger.Record(row); err != nil {
				t.Fatal(err)
			}
			rows, err := ledger.QueryHistory(t.Context(), UsageFilter{RequestID: tc.id})
			if err != nil || len(rows) != 1 {
				t.Fatalf("%s/%s: %d rows, %v", tc.id, view, len(rows), err)
			}
			ev := rows[0]
			if ev.CostPending != tc.pending || (ev.Microdollars == nil) != tc.pending || ev.Microdollars != nil && *ev.Microdollars != tc.want {
				t.Errorf("%s/%s: pending %t, has amount %t", tc.id, view, ev.CostPending, ev.Microdollars != nil)
			}
			check(view, EventRow(ev))
			totals, err := ledger.SpendByUser(t.Context(), tc.id, Period{From: at, To: at.Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			total := totals[0][tc.id]
			if (total.Pending == 1) != tc.pending || !tc.pending && !maps.Equal(total.Spent, Amounts{"USD": tc.want}) {
				t.Errorf("%s/%s: %+v", tc.id, view, total)
			}
		}
	}
}
