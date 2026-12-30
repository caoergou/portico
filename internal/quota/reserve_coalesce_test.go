package quota

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func openCoalesceQuotaStore(t *testing.T) *access.SQLiteStore {
	t.Helper()
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "quota_coalesce.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestReserveTxCoalescedReleaseAndHoldLookup(t *testing.T) {
	ctx := context.Background()
	st := openCoalesceQuotaStore(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cal := Calendar{Location: time.UTC}
	limits := []Limit{{Layer: LayerPerson, Period: Monthly, Currency: "USD", Amount: 10_000}}
	rates := map[string]float64{"CNY": 0.14}

	// Foreign hold first, then same-user USD retry must clear quota_reservation_usd and keep max when same currency.
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		return ReserveTx(ctx, tx, "req-1", "bob", "CNY", 1000, now, now, cal, limits, rates)
	}); err != nil {
		t.Fatalf("reserve CNY: %v", err)
	}
	var usdRateCount int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM quota_reservation_usd WHERE hold_id='req-1'`).Scan(&usdRateCount); err != nil || usdRateCount != 1 {
		t.Fatalf("expected 1 quota_reservation_usd row, got %d (%v)", usdRateCount, err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		return ReserveTx(ctx, tx, "req-1", "bob", "USD", 500, now, now, cal, limits, rates)
	}); err != nil {
		t.Fatalf("retry USD: %v", err)
	}
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM quota_reservation_usd WHERE hold_id='req-1'`).Scan(&usdRateCount); err != nil || usdRateCount != 0 {
		t.Fatalf("expected quota_reservation_usd cleared on USD retry, got %d (%v)", usdRateCount, err)
	}

	// Same-currency retry keeps max(amount, oldAmount).
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		return ReserveTx(ctx, tx, "req-1", "bob", "USD", 200, now, now, cal, limits, rates)
	}); err != nil {
		t.Fatalf("retry smaller USD: %v", err)
	}
	var amt int64
	if err := st.DB().QueryRow(`SELECT amount FROM quota_reservations WHERE request_id='req-1'`).Scan(&amt); err != nil || amt != 500 {
		t.Fatalf("expected max amount 500 retained, got %d (%v)", amt, err)
	}

	// Owner mismatch returns errOwnerChanged.
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		return ReserveTx(ctx, tx, "req-1", "gina", "USD", 100, now, now, cal, limits, rates)
	})
	if !errors.Is(err, errOwnerChanged) {
		t.Fatalf("owner mismatch err = %v, want errOwnerChanged", err)
	}

	// Release takes precedence over owner mismatch.
	if _, err := st.DB().Exec(`INSERT INTO quota_released (request_id, user_id, released_at) VALUES ('req-1', 'bob', ?)`, timestamp(now)); err != nil {
		t.Fatal(err)
	}
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		return ReserveTx(ctx, tx, "req-1", "gina", "USD", 100, now, now, cal, limits, rates)
	})
	if !errors.Is(err, ErrReservationReleased) {
		t.Fatalf("released err = %v, want ErrReservationReleased", err)
	}
}

func TestReserveTotalsUnionAll(t *testing.T) {
	ctx := context.Background()
	st := openCoalesceQuotaStore(t)
	l, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	at := start.Add(30 * time.Minute)
	rates := map[string]float64{"CNY": 0.14}

	// Seed 2 CNY rows (15 each -> 2.1 -> ceil 3 per row = 6; rollup sum is 30 -> 4.2 -> ceil 5).
	for _, rid := range []string{"cny-1", "cny-2"} {
		id, err := l.BeginAttempt(ctx, meter.AttemptIntent{RequestID: rid, UserID: "bob", Capability: "model:chat", CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		amt := int64(15)
		if err := l.SettleAttempt(ctx, meter.AttemptSettlement{ID: id, Status: "ok", Currency: "CNY", Microdollars: &amt, PriceSource: "rate_card", SettledAt: at.Add(time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	// Seed live hold for other request, self request (excluded), and expired hold (excluded).
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if err := putHold(ctx, tx, "other-hold", "bob", "USD", 50, at, at.Add(time.Hour)); err != nil {
			return err
		}
		if err := putHold(ctx, tx, "self-hold", "bob", "USD", 70, at, at.Add(time.Hour)); err != nil {
			return err
		}
		return putHold(ctx, tx, "exp-hold", "bob", "USD", 90, at, at.Add(-time.Second))
	}); err != nil {
		t.Fatal(err)
	}

	// With unpruned foreign raw rows, reserveTotals falls back to exact per-row rounding (spent=6, held=50).
	var spent, held int64
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		spent, held, err = reserveTotals(ctx, tx, "bob", "USD", "self-hold", start, end, at, rates)
		return err
	}); err != nil {
		t.Fatalf("reserveTotals unpruned: %v", err)
	}
	if spent != 6 || held != 50 {
		t.Fatalf("unpruned foreign totals = (%d, %d), want (6, 50)", spent, held)
	}

	// Once raw rows are pruned, UNION ALL converts rollup sum (30 * 0.14 = 4.2 -> ceil 5) and keeps held=50.
	if _, err := st.DB().Exec(`DELETE FROM ledger_events`); err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		spent, held, err = reserveTotals(ctx, tx, "bob", "USD", "self-hold", start, end, at, rates)
		return err
	}); err != nil {
		t.Fatalf("reserveTotals pruned: %v", err)
	}
	if spent != 5 || held != 50 {
		t.Fatalf("pruned foreign totals = (%d, %d), want (5, 50)", spent, held)
	}

	// Damaged negative rollup row returns errInvalidTotals.
	if _, err := st.DB().Exec(`UPDATE usage_window_rollups SET settled_micros = -5 WHERE scope_id = 'bob'`); err != nil {
		t.Fatal(err)
	}
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		_, _, err := reserveTotals(ctx, tx, "bob", "USD", "self-hold", start, end, at, rates)
		return err
	})
	if !errors.Is(err, errInvalidTotals) {
		t.Fatalf("damaged rollup err = %v, want errInvalidTotals", err)
	}
}

type unlockedQuotaTx struct {
	access.QuotaTx
}

func (unlockedQuotaTx) NeedsMemberLock() bool { return true }

func TestReserveAndReleaseRefuseUnlockedOptionalTx(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	tx := unlockedQuotaTx{}
	if err := ReserveInTx(ctx, tx, "req", "bob", "USD", 10, now, now, Calendar{Location: time.UTC}, nil, nil); !errors.Is(err, errMemberLockRequired) {
		t.Fatalf("ReserveInTx err = %v, want errMemberLockRequired", err)
	}
	if err := ReleaseInTx(ctx, tx, "req"); !errors.Is(err, errMemberLockRequired) {
		t.Fatalf("ReleaseInTx err = %v, want errMemberLockRequired", err)
	}
}
