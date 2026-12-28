package access

import (
	"errors"
	"testing"
)

func TestSlotReviewConflictsWithPersonalGrantChange(t *testing.T) {
	for _, action := range []string{"approve", "revoke"} {
		t.Run(action, func(t *testing.T) {
			onBothTestStores(t, func(t *testing.T, s *Service) {
				ctx, st := t.Context(), s.SQLiteStore()
				ev := AuditEvent{Actor: "admin"}
				slot, err := st.WriteModelSlot(ctx, ModelSlot{Name: "code", PrimaryModel: "alpha"}, ev)
				if err != nil {
					t.Fatal(err)
				}
				approve := func(model string) {
					t.Helper()
					req, err := s.RequestAccess("member", managedModelPrefix+model, "")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := decide(s, req.ID, true, "admin", ""); err != nil {
						t.Fatal(err)
					}
				}
				if action == "revoke" {
					approve("alpha")
					approve("beta")
				}
				// Both models have the same access at review time.
				wm, err := st.ConfigRevisionWatermark(ctx)
				if err != nil {
					t.Fatal(err)
				}
				slot.PrimaryModel, slot.ReviewSequence = "beta", &wm.Sequence
				if action == "approve" {
					approve("beta")
				} else if ok, err := revokeGrant(s, "member", managedModelPrefix+"beta"); err != nil || !ok {
					t.Fatalf("revoke: %v, %v", ok, err)
				}
				if _, err := st.WriteModelSlot(ctx, slot, ev); !errors.Is(err, ErrSlotConflict) {
					t.Fatalf("stale approval of a replacement survived %s: %v", action, err)
				}
				if rows, err := st.ModelSlots(ctx); err != nil || len(rows) != 1 || rows[0].PrimaryModel != "alpha" {
					t.Fatalf("stale write changed binding: %v, %v", rows, err)
				}
			})
		})
	}
}
