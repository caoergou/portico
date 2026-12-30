package quota

import (
	"database/sql"
	"errors"
	"maps"
	"math"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/meter"
)

// Older writers could store an amount and clear cost_pending without checking
// the currency. Exercise the same stored rows across the different readers.
func TestSettlementCurrencyBoundaries(t *testing.T) {
	st, ledger := boundStore(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	limits := []Limit{{Period: Monthly, Currency: "USD", Amount: 250}}
	if err := Reserve(ctx, st, "in-flight", "alice", "USD", 20, at, time.UTC, limits); err != nil {
		t.Fatal(err)
	}
	pending := 0
	for _, tc := range []struct {
		id, currency string
		amount       int64
		want         string
	}{
		{"usd", "USD", 100, "USD"},
		{"free", "USD", 0, "USD"},
		{"empty", "", 20, "USD"},
		{"spaces", "  ", 10, "USD"},
		{"mixed", " uSd ", 30, "USD"},
		{"lower", " inr ", 40, "INR"},
		{"invalid", "US$", 500, ""},
		{"tab", "\tUSD\t", 500, ""},
		{"tab-only", "\t", 500, ""},
		{"nbsp", "\u00a0USD", 500, ""},
		{"long-s", "U\u017fD", 500, ""},
		{"dotless-i", "\u0131NR", 500, ""},
	} {
		if err := st.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO ledger_events
				(id, request_id, user_id, capability, status, price_source, cost_pending, currency, microdollars, created_at)
				VALUES(?, ?, 'alice', 'model:x', 'ok', 'rate_card', 0, ?, ?, ?)`,
				tc.id, tc.id, tc.currency, tc.amount, timestamp(at))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		rows, err := ledger.QueryHistory(ctx, meter.UsageFilter{RequestID: tc.id})
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: %d rows, %v", tc.id, len(rows), err)
		}
		amount, code, ok := meter.EventRow(rows[0]).SettledAmount()
		if rows[0].CostPending != (tc.want == "") || ok != (tc.want != "") || code != tc.want || ok && amount != tc.amount {
			t.Errorf("%s: pending %t, settled %t, %d %q", tc.id, rows[0].CostPending, ok, amount, code)
		}
		if tc.want == "" {
			pending++
		} else if rows[0].Currency != tc.want {
			t.Errorf("%s: history currency %q, want %q", tc.id, rows[0].Currency, tc.want)
		}
	}
	filtered, err := ledger.QueryHistory(ctx, meter.UsageFilter{CostPending: true})
	if err != nil || len(filtered) != pending {
		t.Errorf("pending filter: %d rows, %v", len(filtered), err)
	}
	for _, row := range filtered {
		if !row.CostPending {
			t.Errorf("%s: pending filter disagrees with history", row.RequestID)
		}
	}
	usage, err := ledger.AggregateUsage(ctx, meter.UsageFilter{})
	if err != nil || usage.Total.CostPendingCount != int64(pending) || !maps.Equal(usage.Total.MicrosByCurrency, map[string]int64{"USD": 160, "INR": 40}) {
		t.Errorf("aggregate: %+v, %v", usage.Total, err)
	}
	budget, err := ledger.UserMonthlyMicrodollars(ctx, "alice", "2026-12")
	if err != nil || budget.PendingCostRows != pending || budget.SettledRows != 5 || budget.SpentMicrodollars != 160 {
		t.Errorf("budget: %+v, %v", budget, err)
	}

	calendar := Calendar{Location: time.UTC}
	rates := map[string]float64{"INR": 0.25}
	check := func(view string, rows []Spend, err error) {
		t.Helper()
		if err != nil || len(rows) != 1 || rows[0].Spent == nil || rows[0].Held == nil || rows[0].Remaining == nil {
			t.Errorf("%s: quota unavailable, %v", view, err)
		} else if *rows[0].Spent != 170 || *rows[0].Held != 20 || *rows[0].Remaining != 60 {
			t.Errorf("%s: spent %d, held %d, remaining %d", view, *rows[0].Spent, *rows[0].Held, *rows[0].Remaining)
		}
	}
	spend, err := ReadSpend(ctx, st, "alice", at, calendar, limits, rates)
	check("individual", spend, err)
	member := ReadMembersSpend(ctx, st, at, calendar, map[string][]Limit{"alice": limits}, rates)["alice"]
	check("batch", member.Spend, member.Err)
	if err := CheckAvailable(ctx, st, "alice", at, time.UTC, limits, rates); err != nil {
		t.Errorf("expected available quota: %v", err)
	}
	if err := CheckAvailable(ctx, st, "alice", at, time.UTC, limits, nil); !errors.Is(err, ErrMissingExchangeRate) {
		t.Errorf("genuine unrated INR spend should require an exchange rate, got %v", err)
	}
}

// A pruned window may have only the hourly snapshots left for known costs.
func TestLegacyCurrencyRollups(t *testing.T) {
	st, _ := boundStore(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	end := at.Add(time.Hour)
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO usage_window_rollups
			(scope_kind, scope_id, bucket_start, currency, settled_micros, request_count)
			VALUES ('user','alice',?,'US$',500,1), ('user','alice',?,' usd ',100,1), ('user','alice',?,'USD',0,1)`,
			timestamp(at), timestamp(at), timestamp(at)); err != nil {
			return err
		}
		spent, held, err := RollupTotals(ctx, tx, "alice", "USD", "", at, end, at, nil)
		if err != nil || spent != 100 || held != 0 {
			t.Errorf("rollup: spent %d, held %d, %v", spent, held, err)
		}
		spent, held, err = reserveTotals(ctx, tx, "alice", "USD", "", at, end, at, nil)
		if err != nil || spent != 100 || held != 0 {
			t.Errorf("reserve: spent %d, held %d, %v", spent, held, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	totals, calls, err := meter.ReadRollupTotals(ctx, st, "user", "alice", at, end)
	if err != nil || calls != 2 || !maps.Equal(totals, map[string]int64{"USD": 100}) {
		t.Errorf("rollups: %v, %d calls, %v", totals, calls, err)
	}
}

// Invalid historical codes must be excluded before SUM, validation or scanning
// an amount. Otherwise a pruned window can deny a reservation for valid spend.
func TestRollupCurrencyBeforeAmounts(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		st, _ := boundStore(t)
		checkRollupCurrencyBeforeAmounts(t, st)
	})
	t.Run("postgres", func(t *testing.T) {
		st, err := access.OpenPostgresStore(t.Context(), postgresQuotaTestDSN(t), db.PGPoolConfig{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		checkRollupCurrencyBeforeAmounts(t, st)
	})
}

func checkRollupCurrencyBeforeAmounts(t *testing.T, st *access.SQLiteStore) {
	ctx := t.Context()
	at := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	end := at.Add(2 * time.Hour)
	rates := map[string]float64{"CNY": 0.25}
	check := func(user string, first any) {
		t.Run(user, func(t *testing.T) {
			if err := Reserve(ctx, st, "live-"+user, user, "USD", 9, at, time.UTC, nil); err != nil {
				t.Fatal(err)
			}
			_, err := st.DB().ExecContext(ctx, db.Rebind(st.Dialect(), `INSERT INTO usage_window_rollups
				(scope_kind, scope_id, bucket_start, currency, settled_micros, request_count)
				VALUES ('user',?,?,'US$',?,1), ('user',?,?,'US$',1,1),
				       ('user',?,?,' usd ',100,1), ('user',?,?,'USD',0,1), ('user',?,?,'CNY',40,1)`),
				user, timestamp(at), first, user, timestamp(at.Add(time.Hour)),
				user, timestamp(at), user, timestamp(at), user, timestamp(at))
			if err != nil {
				t.Fatal(err)
			}
			totals, count, err := meter.ReadRollupTotals(ctx, st, "user", user, at, end)
			if err != nil || count != 3 || !maps.Equal(totals, map[string]int64{"USD": 100, "CNY": 40}) {
				t.Errorf("meter: %v, %d calls, %v", totals, count, err)
			}
			if err := st.WithTx(ctx, func(tx *sql.Tx) error {
				spent, held, err := RollupTotals(ctx, tx, user, "USD", "", at, end, at, rates)
				if err != nil || spent != 110 || held != 9 {
					t.Errorf("rollup: spent %d, held %d, %v", spent, held, err)
				}
				spent, held, err = reserveTotals(ctx, tx, user, "USD", "", at, end, at, rates)
				if err != nil || spent != 110 || held != 9 {
					t.Errorf("reserve: spent %d, held %d, %v", spent, held, err)
				}
				return err
			}); err != nil {
				t.Error(err)
			}
		})
	}
	check("overflow", int64(math.MaxInt64))
	check("negative", -5)
	if st.Dialect() == db.DialectSQLite {
		check("text", "damaged")
	}
}
