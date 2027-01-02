package access

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func TestLockMembersSucceedsWhileNeedsMemberLockIsTrue(t *testing.T) {
	st, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "lock_guard.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if err := st.SetGroupMembersBatch(ctx, "eng", []string{"bob", "gina"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertGroupSharedPool(ctx, GroupSharedPool{
		GroupID:               "eng",
		Name:                  "Eng",
		SharedPoolEnabled:     true,
		SharedPoolDailyMicros: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	attemptID, err := st.InsertAttemptIntent(ctx, AttemptIntent{RequestID: "guard-req", UserID: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	p := &Principal{User: "bob", Groups: []string{"eng"}}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		q := &sqliteQuotaTx{st: st, tx: tx, reservation: true, member: "bob", needsMemberLock: true}
		if !q.NeedsMemberLock() {
			t.Error("expected NeedsMemberLock() == true")
		}
		if _, err := q.ResolveGroupMemberIDs(ctx, "eng", "bob"); !errors.Is(err, errOutsideLocks) {
			t.Fatalf("ResolveGroupMemberIDs before lockMembers = %v, want errOutsideLocks", err)
		}
		if err := q.SetPendingQuotaExemption(ctx, attemptID, true); !errors.Is(err, errOutsideLocks) {
			t.Fatalf("SetPendingQuotaExemption before lockMembers = %v, want errOutsideLocks", err)
		}
		// lockMembers must resolve group members through the unguarded internal helper
		// while needsMemberLock is still true (the exact path that failed on PG in 6de93f7).
		if err := q.lockMembers(ctx, p); err != nil {
			t.Fatalf("lockMembers with shared pool failed: %v", err)
		}
		q.needsMemberLock = false
		members, err := q.ResolveGroupMemberIDs(ctx, "eng", "bob")
		if err != nil || !slices.Equal(members, []string{"bob", "gina"}) {
			t.Fatalf("ResolveGroupMemberIDs after lockMembers = (%v, %v), want ([bob gina], nil)", members, err)
		}
		return q.SetPendingQuotaExemption(ctx, attemptID, true)
	}); err != nil {
		t.Fatal(err)
	}
}
