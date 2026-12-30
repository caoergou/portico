package meter

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestRollupsSettleAtomicallyAndSurvivePrune(t *testing.T) {
	ctx := context.Background()
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	defer st.Close()

	l, err := NewWithStore(st)
	if err != nil {
		t.Fatalf("NewWithStore: %v", err)
	}

	t1 := time.Date(2026, 12, 1, 10, 15, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 1, 10, 45, 0, 0, time.UTC)

	id1, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:  "req-1",
		UserID:     "alice",
		Capability: "model:chat",
		CreatedAt:  t1,
	})
	if err != nil {
		t.Fatalf("BeginAttempt 1: %v", err)
	}
	m1 := int64(1500)
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:           id1,
		Status:       "succeeded",
		Currency:     "USD",
		Microdollars: &m1,
		PriceSource:  "catalog",
		SettledAt:    t1.Add(time.Second),
	}); err != nil {
		t.Fatalf("SettleAttempt 1: %v", err)
	}

	id2, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:  "req-2",
		UserID:     "alice",
		Capability: "model:chat",
		CreatedAt:  t2,
	})
	if err != nil {
		t.Fatalf("BeginAttempt 2: %v", err)
	}
	m2 := int64(2500)
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:           id2,
		Status:       "succeeded",
		Currency:     "USD",
		Microdollars: &m2,
		PriceSource:  "catalog",
		SettledAt:    t2.Add(time.Second),
	}); err != nil {
		t.Fatalf("SettleAttempt 2: %v", err)
	}

	// Probe call must not pollute rollups.
	id3, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:  "req-probe",
		UserID:     "alice",
		Capability: "channel:probe/chat",
		CreatedAt:  t2,
	})
	if err != nil {
		t.Fatalf("BeginAttempt probe: %v", err)
	}
	m3 := int64(9999)
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:           id3,
		Status:       "succeeded",
		Currency:     "USD",
		Microdollars: &m3,
		PriceSource:  "catalog",
		SettledAt:    t2.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("SettleAttempt probe: %v", err)
	}

	totals, cnt, err := ReadRollupTotals(ctx, st, "user", "alice",
		time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
	)
	if err != nil {
		t.Fatalf("ReadRollupTotals: %v", err)
	}
	if cnt != 2 || totals["USD"] != 4000 {
		t.Fatalf("want cnt=2 USD=4000, got cnt=%d totals=%v", cnt, totals)
	}

	// Prune raw ledger_events older than 10 days; rollups must remain exact.
	deleted, err := l.PruneLedgerEvents(ctx, 10, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("PruneLedgerEvents: %v", err)
	}
	if deleted != 3 {
		t.Fatalf("expected 3 pruned raw events, got %d", deleted)
	}
	totalsAfter, cntAfter, err := ReadRollupTotals(ctx, st, "user", "alice",
		time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
	)
	if err != nil {
		t.Fatalf("ReadRollupTotals after prune: %v", err)
	}
	if cntAfter != 2 || totalsAfter["USD"] != 4000 {
		t.Fatalf("rollups altered after prune: cnt=%d totals=%v", cntAfter, totalsAfter)
	}
}
