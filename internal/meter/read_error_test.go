package meter

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestMonthlySpendRejectsInvalidMonth(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	curMonth := now.Format("2006-01")
	first := time.Date(now.Year(), now.Month(), 1, 1, 0, 0, 0, time.UTC)

	check := func(t *testing.T, l *Ledger) {
		t.Helper()
		for _, bad := range []string{"2026-13", "2026-00", "not-a-month", "2026-1"} {
			if _, err := l.MonthlySpend("bob", bad); err == nil {
				t.Fatalf("MonthlySpend(bob, %q) = nil error, want parse error", bad)
			}
		}
		summary, err := l.MonthlySpend("bob", "")
		if err != nil {
			t.Fatalf("MonthlySpend(bob, \"\") unexpected error: %v", err)
		}
		if summary.Cost["USD"] < 0.99 || summary.Cost["USD"] > 1.01 {
			t.Fatalf("MonthlySpend(bob, \"\") USD = %v, want 1.0 (month %s)", summary.Cost["USD"], curMonth)
		}
	}

	row := Row{
		Time:       first,
		RequestID:  "req-month-parse-1",
		User:       "bob",
		Capability: "tool:sample",
		Status:     "ok",
		Currency:   "USD",
		Dims:       []Dim{{Dim: "input_tokens", Quantity: 1000, Cost: 1.0, Currency: "USD", PriceStatus: "known"}},
	}

	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		l := New()
		defer l.Close()
		l.Record(row)
		check(t, l)
	})

	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		st := openTestSQLiteStore(t, filepath.Join(t.TempDir(), "ledger.db"))
		defer st.Close()
		l := New()
		defer l.Close()
		if err := l.AttachStore(st); err != nil {
			t.Fatal(err)
		}
		l.Record(row)
		check(t, l)
	})
}

func TestLedgerAttachedStoreReadErrorsNeverFallbackToMemory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	st := openTestSQLiteStore(t, filepath.Join(t.TempDir(), "ledger.db"))
	defer st.Close()

	l := New()
	defer l.Close()
	if err := l.AttachStore(st); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	month := now.Format("2006-01")
	first := time.Date(now.Year(), now.Month(), 1, 1, 0, 0, 0, time.UTC)

	oneUSD := int64(1_000_000)
	l.Record(Row{
		Time:         first,
		RequestID:    "req-mem-and-db",
		User:         "bob",
		Capability:   "tool:sample",
		Status:       "ok",
		Microdollars: &oneUSD,
		Currency:     "USD",
		PriceSource:  "rate_card",
	})

	// Insert a second row directly in SQLite so SQLite differs from the in-memory copy.
	_, err := st.db.ExecContext(ctx, `
		INSERT INTO ledger_events (
			id, request_id, user_id, capability, status, microdollars, currency,
			price_source, cost_pending, latency_ms, dims_json, created_at
		) VALUES (
			'db-only-row', 'req-db-only', 'bob', 'tool:sample', 'ok', 8000000, 'USD',
			'rate_card', 0, 12, '[]', ?
		)
	`, formatTimeRFC3339Nano(first.Add(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}

	// Add a pending attempt stored only in SQLite.
	if _, err := l.BeginAttempt(ctx, AttemptIntent{
		ID:         "pending-1",
		RequestID:  "req-pending-1",
		UserID:     "bob",
		Capability: "tool:sample",
		CreatedAt:  first.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	// Healthy baseline sees $9 and 1 pending row (3 rows total).
	summary := mustMonthlySpend(t, l, "bob", month)
	if summary.Cost["USD"] != 9.0 || summary.PendingCostRows != 1 {
		t.Fatalf("healthy MonthlySpend = %+v, want USD=9 pending=1", summary)
	}

	// Fault 1: mid-scan error via non-integer latency_ms on the first row.
	if _, err := st.db.ExecContext(ctx, `UPDATE ledger_events SET latency_ms = 'bad' WHERE request_id = 'req-mem-and-db'`); err != nil {
		t.Fatal(err)
	}

	if _, err := l.MonthlySpend("bob", month); err == nil {
		t.Fatal("MonthlySpend succeeded on scan error; fell back to memory")
	}
	eachCalls := 0
	if err := l.Each(func(Row) { eachCalls++ }); err == nil || eachCalls != 0 {
		t.Fatalf("Each on scan error = (err=%v, calls=%d), want non-nil err and 0 calls", err, eachCalls)
	}
	if rows, err := l.Recent("bob", 10); err == nil || rows != nil {
		t.Fatalf("Recent on scan error = (%d rows, %v), want nil rows and error", len(rows), err)
	}
	if _, err := l.Totals("bob", false, true); err == nil {
		t.Fatal("Totals succeeded on scan error; fell back to memory")
	}
	if _, err := l.MemberTotals("bob"); err == nil {
		t.Fatal("MemberTotals succeeded on scan error; fell back to memory")
	}
	if events, err := l.QueryHistory(ctx, UsageFilter{}); err == nil || events != nil {
		t.Fatalf("QueryHistory on scan error = (%d events, %v), want nil events and error", len(events), err)
	}

	// Fault 2: ledger_events table missing.
	if _, err := st.db.ExecContext(ctx, `UPDATE ledger_events SET latency_ms = 5 WHERE request_id = 'req-mem-and-db'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `ALTER TABLE ledger_events RENAME TO ledger_events_broken`); err != nil {
		t.Fatal(err)
	}

	if _, err := l.MonthlySpend("bob", month); err == nil {
		t.Fatal("MonthlySpend succeeded with missing table")
	}
	eachCalls = 0
	if err := l.Each(func(Row) { eachCalls++ }); err == nil || eachCalls != 0 {
		t.Fatalf("Each with missing table = (err=%v, calls=%d), want err and 0 calls", err, eachCalls)
	}
	if rows, err := l.Recent("bob", 1); err == nil || rows != nil {
		t.Fatalf("Recent with missing table = (%d rows, %v), want nil rows and error", len(rows), err)
	}
	if _, err := l.Totals("bob", true, true); err == nil {
		t.Fatal("Totals succeeded with missing table")
	}
	if _, err := l.MemberTotals("bob"); err == nil {
		t.Fatal("MemberTotals succeeded with missing table")
	}

	// Recovery: restore table and verify all 3 rows and $9 + 1 pending return cleanly.
	if _, err := st.db.ExecContext(ctx, `ALTER TABLE ledger_events_broken RENAME TO ledger_events`); err != nil {
		t.Fatal(err)
	}
	recovered := mustMonthlySpend(t, l, "bob", month)
	if recovered.Cost["USD"] != 9.0 || recovered.PendingCostRows != 1 {
		t.Fatalf("recovered MonthlySpend = %+v, want USD=9 pending=1", recovered)
	}
	if rows := mustRecent(t, l, "bob", 10); len(rows) != 3 {
		t.Fatalf("recovered Recent len = %d, want 3", len(rows))
	}
}
