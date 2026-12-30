package meter

import (
	"errors"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func seedMeterSlot(t *testing.T, st *access.SQLiteStore, name, target string, from, to int64) {
	t.Helper()
	for rev := from; rev < to; rev++ {
		if _, err := st.WriteModelSlot(t.Context(), access.ModelSlot{Name: name, PrimaryModel: target, Revision: rev}, access.AuditEvent{Actor: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSlotIntentRechecksBinding(t *testing.T) {
	ctx := t.Context()
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	const name = "tollarch/code"
	seedMeterSlot(t, st, name, "a", 0, 1)
	seedMeterSlot(t, st, name, "b", 1, 2)
	refuse := func(intent AttemptIntent) {
		t.Helper()
		if id, err := l.BeginAttempt(ctx, intent); id != "" || !errors.Is(err, access.ErrSlotConflict) {
			t.Errorf("%s intent: %q, %v", intent.RequestID, id, err)
		}
	}
	refuse(AttemptIntent{RequestID: "replaced", RequestedModel: name, SlotRevision: 1})
	refuse(AttemptIntent{RequestID: "different", RequestedModel: "tollarch/Code", SlotRevision: 2})
	id, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: "current", RequestedModel: name, SlotRevision: 2})
	if err != nil {
		t.Fatal(err)
	}
	seedMeterSlot(t, st, name, "", 2, 3)
	refuse(AttemptIntent{RequestID: "deleted", RequestedModel: name, SlotRevision: 3})
	if err := l.SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	rows, err := l.QueryHistory(ctx, UsageFilter{})
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].SlotRevision != 2 || rows[0].Status != "ok" {
		t.Fatalf("wanted only the call already underway, got %d rows, %v", len(rows), err)
	}
}
