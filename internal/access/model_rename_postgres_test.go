package access

import (
	"errors"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/db"
)

func TestPostgresRenameChecksOtherReplica(t *testing.T) {
	ctx := t.Context()
	dsn := postgresAccessTestDSN(t)
	open := func() *SQLiteStore {
		st, err := OpenPostgresStore(ctx, dsn, db.PGPoolConfig{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	first, second := open(), open()
	ev := AuditEvent{Actor: "alice", Action: "model.rename"}
	var slot ModelSlot
	for _, step := range []struct {
		target            string
		reviewed, current []string
	}{
		{"old", nil, []string{"fast"}},
		{"other", []string{"fast"}, nil},
		{"old", nil, []string{"fast"}},
		{"", []string{"fast"}, nil},
	} {
		var err error
		slot, err = second.WriteModelSlot(ctx, ModelSlot{Name: "fast", PrimaryModel: step.target, Revision: slot.Revision}, ev)
		if err != nil {
			t.Fatal(err)
		}
		err = first.CommitModelRename(ctx, nil, nil, nil, nil, ModelRename{From: "old", To: "next", Reviewed: step.reviewed}, ev)
		var changed *FixedNamesChanged
		if !errors.As(err, &changed) || !slices.Equal(changed.Names, step.current) {
			t.Fatalf("after %q: %v, want %v", step.target, err, step.current)
		}
	}
}

func TestPostgresRenameWithLocalCollation(t *testing.T) {
	ctx := t.Context()
	st, err := OpenPostgresStore(ctx, postgresAccessTestDSN(t), db.PGPoolConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err = st.db.ExecContext(ctx, `ALTER TABLE model_slots ALTER COLUMN name TYPE text COLLATE "en-x-icu"`); err != nil {
		t.Fatal(err)
	}
	ev := AuditEvent{Actor: "alice", Action: "model.rename"}
	names := []string{"Zed", "alpha"}
	for _, name := range names {
		if _, err = st.WriteModelSlot(ctx, ModelSlot{Name: name, PrimaryModel: "old"}, ev); err != nil {
			t.Fatal(err)
		}
	}
	slots, err := st.ModelSlots(ctx)
	if err != nil || len(slots) != 2 || slots[0].Name != "Zed" {
		t.Fatalf("byte order: %v %v", slots, err)
	}
	rename := ModelRename{From: "old", To: "next", Reviewed: names, UpdateFixedNames: true, Slots: slots[:1]}
	if err = st.CommitModelRename(ctx, nil, nil, nil, nil, rename, ev); !errors.Is(err, ErrSlotConflict) {
		t.Fatalf("partial replica: %v", err)
	}
	for i := range slots {
		slots[i].PrimaryModel = "next"
	}
	rename.Slots = slots
	if err = st.CommitModelRename(ctx, nil, nil, nil, nil, rename, ev); err != nil {
		t.Fatal(err)
	}
}
