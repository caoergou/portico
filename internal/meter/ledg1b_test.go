package meter

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func assertMemoryMirrorEmpty(t *testing.T, l *Ledger, label string) {
	t.Helper()
	l.mu.RLock()
	rowsLen := len(l.rows)
	spendLen := len(l.spend)
	memEventsLen := len(l.memEvents)
	memOrderLen := len(l.memOrder)
	l.mu.RUnlock()
	if rowsLen != 0 || spendLen != 0 || memEventsLen != 0 || memOrderLen != 0 {
		t.Fatalf("%s: in-memory mirror must stay empty when SQLite store is attached; got rows=%d spend=%d memEvents=%d memOrder=%d",
			label, rowsLen, spendLen, memEventsLen, memOrderLen)
	}
}

func assertApproxFloat(t *testing.T, got, want float64, label string) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("%s = %.6f, want %.6f", label, got, want)
	}
}

func TestLEDG1b_NoRehydrateWhenAttached(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "ledger.db")

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	usdMicro := int64(2_500_000) // $2.50
	eurMicro := int64(1_250_000) // €1.25

	// Seed SQLite store with settled rows (multi-currency per B5) and one interrupted pending intent.
	seedStore := openTestSQLiteStore(t, dbPath)
	seedLedger, err := NewWithStore(seedStore)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedLedger.Record(Row{
		Time:         base,
		RequestID:    "req-usd-1",
		User:         "alice",
		Capability:   "model:managed/gpt",
		Status:       "ok",
		Microdollars: &usdMicro,
		Currency:     "USD",
		PriceSource:  "rate_card",
		Dims:         []Dim{{Dim: "input_tokens", Quantity: 100, Cost: 1.50, Currency: "USD", PriceStatus: "known"}, {Dim: "output_tokens", Quantity: 50, Cost: 1.00, Currency: "USD", PriceStatus: "known"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := seedLedger.Record(Row{
		Time:         base.Add(time.Minute),
		RequestID:    "req-eur-1",
		User:         "alice",
		Capability:   "model:managed/eu",
		Status:       "ok",
		Microdollars: &eurMicro,
		Currency:     "EUR",
		PriceSource:  "rate_card",
		Dims:         []Dim{{Dim: "input_tokens", Quantity: 50, Cost: 0.75, Currency: "EUR", PriceStatus: "known"}, {Dim: "output_tokens", Quantity: 25, Cost: 0.50, Currency: "EUR", PriceStatus: "known"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := seedLedger.BeginAttempt(ctx, AttemptIntent{
		ID:         "att-interrupted",
		RequestID:  "req-pending-interrupted",
		UserID:     "alice",
		Capability: "model:managed/gpt",
		CreatedAt:  base.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	_ = seedLedger.Close()
	if err := seedStore.Close(); err != nil {
		t.Fatal(err)
	}

	// Populate an in-memory Ledger before calling AttachStore, then verify
	// the pre-attach memory mirror is dropped and not rehydrated.
	st := openTestSQLiteStore(t, dbPath)
	defer st.Close()

	l := New()
	defer l.Close()
	if err := l.Record(Row{
		Time:       time.Date(2026, 12, 10, 12, 3, 0, 0, time.UTC),
		RequestID:  "req-preattach-mem",
		User:       "bob",
		Capability: "tool:search",
		Status:     "ok",
		Dims:       []Dim{{Dim: "requests", Quantity: 1, UnitPrice: 0.5, Currency: "USD", Cost: 0.5, PriceStatus: "known"}},
	}); err != nil {
		t.Fatal(err)
	}

	if err := l.AttachStore(st); err != nil {
		t.Fatalf("AttachStore: %v", err)
	}
	assertMemoryMirrorEmpty(t, l, "after AttachStore")

	// Verify recording settled rows directly against SQLite does not rehydrate memory.
	for _, r := range []Row{
		{
			Time:       time.Date(2026, 12, 10, 12, 3, 0, 0, time.UTC),
			RequestID:  "req-legacy-1",
			User:       "bob",
			Capability: "tool:search",
			Status:     "ok",
			Dims:       []Dim{{Dim: "requests", Quantity: 1, UnitPrice: 0.5, Currency: "USD", Cost: 0.5, PriceStatus: "known"}},
		},
		{
			Time:       time.Date(2026, 12, 10, 12, 4, 0, 0, time.UTC),
			RequestID:  "req-extra-1",
			User:       "bob",
			Capability: "tool:search",
			Status:     "ok",
			Dims:       []Dim{{Dim: "requests", Quantity: 1, UnitPrice: 0.25, Currency: "USD", Cost: 0.25, PriceStatus: "known"}},
		},
	} {
		if err := l.Record(r); err != nil {
			t.Fatalf("Record(%s): %v", r.RequestID, err)
		}
	}
	assertMemoryMirrorEmpty(t, l, "after Record")

	// Reads must still return all SQLite rows accurately (including interrupted intent -> unknown).
	recent := mustRecent(t, l, "", 10)
	if len(recent) != 5 {
		t.Fatalf("Recent len = %d, want 5", len(recent))
	}
	var recoveredFound bool
	for _, r := range recent {
		if r.RequestID == "req-pending-interrupted" {
			recoveredFound = true
			if r.Status != "unknown" || !r.CostPending || r.Error != "settlement_interrupted" {
				t.Fatalf("interrupted intent not recovered: %+v", r)
			}
		}
	}
	if !recoveredFound {
		t.Fatal("interrupted intent missing from Recent")
	}

	aliceSpend := mustMonthlySpend(t, l, "alice", "2026-12")
	assertApproxFloat(t, aliceSpend.Cost["USD"], 2.50, "alice USD")
	assertApproxFloat(t, aliceSpend.Cost["EUR"], 1.25, "alice EUR")
	if aliceSpend.PendingCostRows != 1 {
		t.Fatalf("alice PendingCostRows = %d, want 1", aliceSpend.PendingCostRows)
	}

	bobSpend := mustMonthlySpend(t, l, "bob", "2026-12")
	assertApproxFloat(t, bobSpend.Cost["USD"], 0.75, "bob USD")

	totals := mustTotals(t, l, "alice", false, true)
	if len(totals) != 2 {
		t.Fatalf("alice Totals len = %d, want 2 (%+v)", len(totals), totals)
	}

	eachCount := 0
	mustEach(t, l, func(Row) { eachCount++ })
	if eachCount != 5 {
		t.Fatalf("Each count = %d, want 5", eachCount)
	}
	assertMemoryMirrorEmpty(t, l, "after reads")
}

func TestLEDG1b_SettleNoMemoryKeep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestSQLiteStore(t, filepath.Join(t.TempDir(), "ledger.db"))
	defer st.Close()

	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	base := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	usdMicro := int64(1_500_000) // $1.50
	eurMicro := int64(800_000)   // €0.80
	recMicro := int64(500_000)   // $0.50
	durMicro := int64(250_000)   // $0.25
	inTok := int64(100)
	outTok := int64(50)

	// 1. BeginAttempt + SettleAttempt (USD) while holding l.mu.RLock() to prove
	// SettleAttempt does not acquire the exclusive global ledger lock.
	att1, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:  "req-settle-usd",
		UserID:     "alice",
		Capability: "model:managed/a",
		CreatedAt:  base,
	})
	if err != nil {
		t.Fatal(err)
	}
	l.mu.RLock()
	settleErrCh := make(chan error, 1)
	go func() {
		settleErrCh <- l.SettleAttempt(ctx, AttemptSettlement{
			ID:           att1,
			Status:       "ok",
			InputTokens:  &inTok,
			OutputTokens: &outTok,
			Microdollars: &usdMicro,
			Currency:     "USD",
			PriceSource:  "rate_card",
			Dims:         []Dim{{Dim: "input_tokens", Quantity: 100, Cost: 1.50, Currency: "USD", PriceStatus: "known"}},
			SettledAt:    base.Add(time.Second),
		})
	}()
	select {
	case err := <-settleErrCh:
		l.mu.RUnlock()
		if err != nil {
			t.Fatalf("SettleAttempt while RLock held: %v", err)
		}
	case <-time.After(2 * time.Second):
		l.mu.RUnlock()
		t.Fatal("SettleAttempt blocked waiting for exclusive ledger lock l.mu.Lock()")
	}

	// 2. Second currency settlement (EUR) + unknown-cost settlement.
	att2, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:  "req-settle-eur",
		UserID:     "alice",
		Capability: "model:managed/b",
		CreatedAt:  base.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:           att2,
		Status:       "ok",
		Microdollars: &eurMicro,
		Currency:     "EUR",
		PriceSource:  "rate_card",
		SettledAt:    base.Add(time.Minute + time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	att3, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:  "req-settle-unknown",
		UserID:     "alice",
		Capability: "model:managed/a",
		CreatedAt:  base.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:          att3,
		Status:      "unknown",
		PriceSource: "unknown",
		CostPending: true,
		SettledAt:   base.Add(2*time.Minute + time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Record and RecordDurable with SQLite attached.
	if err := l.Record(Row{
		Time:         base.Add(3 * time.Minute),
		RequestID:    "req-record",
		User:         "alice",
		Capability:   "tool:search",
		Status:       "ok",
		Microdollars: &recMicro,
		Currency:     "USD",
		PriceSource:  "rate_card",
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.RecordDurable(Row{
		Time:         base.Add(4 * time.Minute),
		RequestID:    "req-record-durable",
		User:         "alice",
		Capability:   "tool:search",
		Status:       "ok",
		Microdollars: &durMicro,
		Currency:     "USD",
		PriceSource:  "rate_card",
	}); err != nil {
		t.Fatal(err)
	}

	assertMemoryMirrorEmpty(t, l, "after SettleAttempt, Record, and RecordDurable")

	// Verify SQLite reads return all 5 rows accurately.
	recent := mustRecent(t, l, "alice", 10)
	if len(recent) != 5 {
		t.Fatalf("Recent len = %d, want 5", len(recent))
	}

	spend := mustMonthlySpend(t, l, "alice", "2026-12")
	assertApproxFloat(t, spend.Cost["USD"], 2.25, "alice USD (1.50 + 0.50 + 0.25)")
	assertApproxFloat(t, spend.Cost["EUR"], 0.80, "alice EUR")
	if spend.PendingCostRows != 1 {
		t.Fatalf("alice PendingCostRows = %d, want 1", spend.PendingCostRows)
	}

	totals := mustTotals(t, l, "alice", false, true)
	if len(totals) != 3 {
		t.Fatalf("Totals len = %d, want 3 (%+v)", len(totals), totals)
	}

	eachCount := 0
	mustEach(t, l, func(Row) { eachCount++ })
	if eachCount != 5 {
		t.Fatalf("Each count = %d, want 5", eachCount)
	}
}

func TestLEDG1b_MemoryOnlyUnchanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	usdMicro := int64(1_000_000) // $1.00
	eurMicro := int64(2_000_000) // €2.00

	t.Run("memory_only", func(t *testing.T) {
		t.Parallel()
		l := New()
		defer l.Close()

		if err := l.Record(Row{
			Time:         base,
			RequestID:    "mem-rec-1",
			User:         "alice",
			Capability:   "tool:search",
			Status:       "ok",
			Microdollars: &usdMicro,
			Currency:     "USD",
			PriceSource:  "rate_card",
			Dims:         []Dim{{Dim: "requests", Quantity: 1, Cost: 1.00, Currency: "USD", PriceStatus: "known"}},
		}); err != nil {
			t.Fatal(err)
		}

		attID, err := l.BeginAttempt(ctx, AttemptIntent{
			RequestID:  "mem-att-1",
			UserID:     "alice",
			Capability: "model:managed/eu",
			CreatedAt:  base.Add(time.Minute),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.SettleAttempt(ctx, AttemptSettlement{
			ID:           attID,
			Status:       "ok",
			Microdollars: &eurMicro,
			Currency:     "EUR",
			PriceSource:  "rate_card",
			SettledAt:    base.Add(time.Minute + time.Second),
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := l.BeginAttempt(ctx, AttemptIntent{
			RequestID:  "mem-att-pending",
			UserID:     "alice",
			Capability: "model:managed/a",
			CreatedAt:  base.Add(2 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		l.mu.RLock()
		if len(l.rows) != 2 || len(l.spend) == 0 || len(l.memEvents) != 2 {
			l.mu.RUnlock()
			t.Fatalf("memory mode should populate in-memory structures; got rows=%d spend=%d memEvents=%d",
				len(l.rows), len(l.spend), len(l.memEvents))
		}
		l.mu.RUnlock()

		recent := mustRecent(t, l, "alice", 10)
		if len(recent) != 2 {
			t.Fatalf("Recent len = %d, want 2", len(recent))
		}
		spend := mustMonthlySpend(t, l, "alice", "2026-12")
		assertApproxFloat(t, spend.Cost["USD"], 1.00, "memory USD")
		assertApproxFloat(t, spend.Cost["EUR"], 2.00, "memory EUR")
		if spend.PendingCostRows != 1 {
			t.Fatalf("memory PendingCostRows = %d, want 1", spend.PendingCostRows)
		}
		totals := mustTotals(t, l, "alice", false, true)
		if len(totals) != 2 {
			t.Fatalf("Totals len = %d, want 2", len(totals))
		}
		eachCount := 0
		mustEach(t, l, func(Row) { eachCount++ })
		if eachCount != 2 {
			t.Fatalf("Each count = %d, want 2", eachCount)
		}
	})
}
