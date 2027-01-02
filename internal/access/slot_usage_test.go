package access

import (
	"errors"
	"testing"
	"time"
)

func TestSlotUsageGuard(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, svc *Service) {
		ctx, st := t.Context(), svc.SQLiteStore()
		ev := AuditEvent{Actor: "alice", RequestID: "save"}
		slot, err := st.WriteModelSlot(ctx, ModelSlot{Name: "tollarch/code", PrimaryModel: "a"}, ev)
		if err != nil {
			t.Fatal(err)
		}
		other, err := st.WriteModelSlot(ctx, ModelSlot{Name: "tollarch/Code", PrimaryModel: "a"}, ev)
		if err != nil {
			t.Fatal(err)
		}
		wm, err := st.ConfigRevisionWatermark(ctx)
		if err != nil {
			t.Fatal(err)
		}
		from := time.Now().UTC().Add(-time.Hour)
		snapshot := func(count, pending int64) *SlotUsageGuard {
			t.Helper()
			got, err := svc.SlotUsageSnapshot(ctx, slot.Name, from)
			if err != nil || got != (SlotUsageGuard{From: from, Count: count, Pending: pending}) {
				t.Fatalf("snapshot: %+v, %v, want %d requests, %d pending", got, err, count, pending)
			}
			return &got
		}
		next := ModelSlot{Name: slot.Name, PrimaryModel: "b", Revision: slot.Revision, ReviewSequence: &wm.Sequence}
		refuse := func() {
			t.Helper()
			if _, err := st.WriteModelSlot(ctx, next, ev); !errors.Is(err, ErrSlotConflict) {
				t.Fatalf("accepted stale review %+v: %v", next.ReviewUsage, err)
			}
			if got, err := st.ConfigRevisionWatermark(ctx); err != nil || got != wm {
				t.Fatalf("failed review advanced configuration: %+v, %v", got, err)
			}
		}
		before := snapshot(0, 0)
		next.ReviewUsage = before
		id, err := st.InsertAttemptIntent(ctx, AttemptIntent{RequestID: "new", RequestedModel: slot.Name, SlotRevision: 1, CreatedAt: from})
		if err != nil {
			t.Fatal(err)
		}
		refuse()
		next.ReviewUsage = snapshot(1, 1)
		if err := st.SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "unknown"}); err != nil {
			t.Fatal(err)
		}
		refuse() // Only Pending changed.
		next.ReviewUsage = before
		refuse() // A whole request between review and save changes only Count.

		next.ReviewUsage = snapshot(1, 0)
		for _, row := range []AttemptIntent{
			{RequestID: "other", RequestedModel: other.Name, SlotRevision: 1, CreatedAt: from},
			{RequestID: "direct", RequestedModel: slot.Name, CreatedAt: from},
			{RequestID: "old", RequestedModel: slot.Name, SlotRevision: 1, CreatedAt: from.Add(-time.Nanosecond)},
		} {
			if _, err := st.InsertAttemptIntent(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		saved, err := st.WriteModelSlot(ctx, next, ev)
		if err != nil || saved.Revision != 2 || saved.ReviewUsage != nil || saved.ReviewSequence != nil {
			t.Fatalf("reviewed save: %+v, %v", saved, err)
		}
		if audits, err := st.QueryAuditEvents(ctx, AuditQuery{TargetID: slot.Name}); err != nil || len(audits) != 2 {
			t.Fatalf("got %d audits, %v, want only the create and successful update", len(audits), err)
		}
		snapshot(1, 0) // Previous revisions still contribute.
		if id, err := st.InsertAttemptIntent(ctx, AttemptIntent{RequestID: "late", RequestedModel: slot.Name, SlotRevision: 1}); !errors.Is(err, ErrSlotConflict) || id != "" {
			t.Fatalf("stale intent: %q, %v", id, err)
		}
	})
}

func TestSlotUsageUnreadable(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, svc *Service) {
		ctx, st := t.Context(), svc.SQLiteStore()
		ev := AuditEvent{Actor: "alice"}
		slot, err := st.WriteModelSlot(ctx, ModelSlot{Name: "coding", PrimaryModel: "a"}, ev)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := st.InsertAttemptIntent(ctx, AttemptIntent{RequestID: "missing", RequestedModel: "other", SlotRevision: 1}); !errors.Is(err, ErrSlotConflict) || id != "" {
			t.Errorf("missing binding: %q, %v", id, err)
		}
		if _, err := st.DB().ExecContext(ctx, "ALTER TABLE ledger_events RENAME TO unavailable"); err != nil {
			t.Fatal(err)
		}
		slot.PrimaryModel = "b"
		slot.ReviewUsage = &SlotUsageGuard{From: time.Now()}
		if _, err := svc.SlotUsageSnapshot(ctx, slot.Name, slot.ReviewUsage.From); err == nil {
			t.Error("reported an empty history when the ledger was unreadable")
		}
		if _, err := st.WriteModelSlot(ctx, slot, ev); err == nil {
			t.Fatal("saved after losing the ledger")
		}
	})
}
