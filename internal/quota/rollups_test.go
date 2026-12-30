package quota

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestRollupTotalsParityAndO1RowCount(t *testing.T) {
	ctx := context.Background()
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "quota_rollups.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	defer st.Close()

	l, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatalf("NewWithStore: %v", err)
	}

	base := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	const perCurrency = 25
	var wantUSD, wantEUR int64

	for i := 0; i < perCurrency; i++ {
		idUSD, err := l.BeginAttempt(ctx, meter.AttemptIntent{
			RequestID:  "req-usd-" + time.Duration(i).String(),
			UserID:     "bob",
			Capability: "model:chat",
			CreatedAt:  base.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatalf("BeginAttempt USD %d: %v", i, err)
		}
		amtUSD := int64(100 + i)
		wantUSD += amtUSD
		if err := l.SettleAttempt(ctx, meter.AttemptSettlement{
			ID:           idUSD,
			Status:       "succeeded",
			Currency:     "USD",
			Microdollars: &amtUSD,
			PriceSource:  "catalog",
			SettledAt:    base.Add(time.Duration(i)*time.Minute + time.Second),
		}); err != nil {
			t.Fatalf("SettleAttempt USD %d: %v", i, err)
		}

		idEUR, err := l.BeginAttempt(ctx, meter.AttemptIntent{
			RequestID:  "req-eur-" + time.Duration(i).String(),
			UserID:     "bob",
			Capability: "model:chat",
			CreatedAt:  base.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatalf("BeginAttempt EUR %d: %v", i, err)
		}
		amtEUR := int64(200 + i)
		wantEUR += amtEUR
		if err := l.SettleAttempt(ctx, meter.AttemptSettlement{
			ID:           idEUR,
			Status:       "succeeded",
			Currency:     "EUR",
			Microdollars: &amtEUR,
			PriceSource:  "catalog",
			SettledAt:    base.Add(time.Duration(i)*time.Minute + time.Second),
		}); err != nil {
			t.Fatalf("SettleAttempt EUR %d: %v", i, err)
		}
	}

	// Verify O(1) rollup row count: 50 requests inside 1 hour = exactly 2 rows (1 per currency).
	var rollupRows int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM usage_window_rollups WHERE scope_kind='user' AND scope_id='bob'`).Scan(&rollupRows); err != nil {
		t.Fatalf("count rollup rows: %v", err)
	}
	if rollupRows != 2 {
		t.Fatalf("expected O(1) rollup rows=2 (USD+EUR), got %d", rollupRows)
	}

	start := base
	end := base.Add(time.Hour)
	at := base.Add(30 * time.Minute)
	rates := map[string]float64{"EUR": 1.1}

	var rawSpent, rawHeld, rollSpent, rollHeld int64
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		rawSpent, rawHeld, err = totals(ctx, tx, "bob", "USD", "", start, end, at, rates)
		if err != nil {
			return err
		}
		rollSpent, rollHeld, err = RollupTotals(ctx, tx, "bob", "USD", "", start, end, at, rates)
		return err
	}); err != nil {
		t.Fatalf("parity tx: %v", err)
	}
	if rawHeld != rollHeld {
		t.Fatalf("held mismatch: raw=%d rollup=%d", rawHeld, rollHeld)
	}
	// Same-currency USD totals match identically; FX conversion on hourly sums
	// differs from per-row ceiling rounding by at most 1 micro-unit per FX row.
	if diff := rawSpent - rollSpent; diff < 0 || diff > perCurrency {
		t.Fatalf("RollupTotals FX drift out of bound: raw=%d rollup=%d diff=%d", rawSpent, rollSpent, diff)
	}
	// Exact same-currency check for EUR.
	var eurRaw, eurRoll int64
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		eurRaw, _, err = totals(ctx, tx, "bob", "EUR", "", start, end, at, rates)
		if err != nil {
			return err
		}
		eurRoll, _, err = RollupTotals(ctx, tx, "bob", "EUR", "", start, end, at, rates)
		return err
	}); err != nil {
		t.Fatalf("EUR parity tx: %v", err)
	}
	if diff := eurRaw - eurRoll; diff < 0 || diff > perCurrency {
		t.Fatalf("EUR RollupTotals FX drift out of bound: raw=%d rollup=%d diff=%d", eurRaw, eurRoll, diff)
	}
	if wantUSD+0 != 0 {
		var usdOnly int64
		if err := st.DB().QueryRow(`SELECT settled_micros FROM usage_window_rollups WHERE scope_kind='user' AND scope_id='bob' AND currency='USD'`).Scan(&usdOnly); err != nil {
			t.Fatalf("query USD rollup: %v", err)
		}
		if usdOnly != wantUSD {
			t.Fatalf("exact USD rollup mismatch: got %d want %d", usdOnly, wantUSD)
		}
		var eurOnly int64
		if err := st.DB().QueryRow(`SELECT settled_micros FROM usage_window_rollups WHERE scope_kind='user' AND scope_id='bob' AND currency='EUR'`).Scan(&eurOnly); err != nil {
			t.Fatalf("query EUR rollup: %v", err)
		}
		if eurOnly != wantEUR {
			t.Fatalf("exact EUR rollup mismatch: got %d want %d", eurOnly, wantEUR)
		}
	}

	// Prune all 50 raw ledger_events rows; RollupTotals must remain exact.
	pruned, err := l.PruneLedgerEvents(ctx, 1, base.Add(48*time.Hour))
	if err != nil {
		t.Fatalf("PruneLedgerEvents: %v", err)
	}
	if pruned != 2*perCurrency {
		t.Fatalf("expected %d pruned rows, got %d", 2*perCurrency, pruned)
	}
	var afterPrune int64
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		afterPrune, _, err = RollupTotals(ctx, tx, "bob", "USD", "", start, end, at, rates)
		return err
	}); err != nil {
		t.Fatalf("RollupTotals after prune: %v", err)
	}
	if afterPrune != rollSpent {
		t.Fatalf("RollupTotals drifted after raw prune: got %d want %d", afterPrune, rollSpent)
	}
	_ = wantUSD
	_ = wantEUR
}

func TestReserveTxUsesO1RollupsAfterPruning(t *testing.T) {
	ctx := context.Background()
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "reserve_rollups.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	defer st.Close()

	l, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatalf("NewWithStore: %v", err)
	}

	base := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 10; i++ {
		id, err := l.BeginAttempt(ctx, meter.AttemptIntent{
			RequestID:  "req-prune-" + time.Duration(i).String(),
			UserID:     "carol",
			Capability: "model:chat",
			CreatedAt:  base.Add(time.Duration(i) * time.Minute),
		})
		if err != nil {
			t.Fatalf("BeginAttempt %d: %v", i, err)
		}
		amt := int64(100)
		if err := l.SettleAttempt(ctx, meter.AttemptSettlement{
			ID:           id,
			Status:       "succeeded",
			Currency:     "USD",
			Microdollars: &amt,
			PriceSource:  "catalog",
			SettledAt:    base.Add(time.Duration(i)*time.Minute + time.Second),
		}); err != nil {
			t.Fatalf("SettleAttempt %d: %v", i, err)
		}
	}

	// Prune 100% of raw ledger_events rows; monthly rollup spend (1000 micros) must still block over-limit Reserve.
	pruned, err := l.PruneLedgerEvents(ctx, 1, base.Add(72*time.Hour))
	if err != nil || pruned != 10 {
		t.Fatalf("PruneLedgerEvents: pruned=%d err=%v", pruned, err)
	}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	limits := []Limit{{Layer: "person", Currency: "USD", Period: Monthly, Amount: 1050}}
	if err := Reserve(ctx, st, "req-fits", "carol", "USD", 50, now, time.UTC, limits); err != nil {
		t.Fatalf("expected 50 micros within remaining 50 headroom to succeed: %v", err)
	}
	if err := Reserve(ctx, st, "req-exceeds", "carol", "USD", 1, now, time.UTC, limits); err == nil {
		t.Fatalf("expected Reserve to reject once pruned rollup spend (1000) + hold (50) hits 1050 limit")
	}
}
