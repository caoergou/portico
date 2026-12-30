package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/db"
	"github.com/jackc/pgx/v5/pgconn"
)

var bobInEng = &Principal{User: "bob", Groups: []string{"eng"}}

// sharedAmountStore has a shared amount for eng, with bob, gina and more members.
func sharedAmountStore(t *testing.T, dsn string, more int) *SQLiteStore {
	t.Helper()
	st, err := OpenPostgresStore(t.Context(), dsn, db.PGPoolConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	eng := []string{"bob", "gina"}
	for i := range more {
		eng = append(eng, fmt.Sprintf("member%d", i))
	}
	for group, members := range map[string][]string{"eng": eng, "design": {"fred"}} {
		if err := st.SetGroupMembersBatch(t.Context(), group, members); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.UpsertGroupSharedPool(t.Context(), GroupSharedPool{GroupID: "eng", SharedPoolEnabled: true, SharedPoolDailyMicros: 1000}); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestPostgresMemberLocksEndAtTheirBound(t *testing.T) {
	for members, want := range map[int]map[string]int{
		32: {"ShareLock": 32, "ExclusiveLock": 1}, // the store and 31 others, and bob
		33: {"ExclusiveLock": 1},                  // the store
	} {
		t.Run(fmt.Sprint(members), func(t *testing.T) {
			st := sharedAmountStore(t, postgresAccessTestDSN(t), members-2)
			if err := st.WithReservationTx(t.Context(), bobInEng, func(ctx context.Context, tx QuotaTx) error {
				if tx.LocksOneMember() != (members == 32) {
					t.Errorf("member locks: %t", tx.LocksOneMember())
				}
				for _, mode := range []string{"ShareLock", "ExclusiveLock"} {
					var n int
					if err := tx.SQLTx().QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid() AND mode = ?`, mode).Scan(&n); err != nil {
						return err
					}
					if n != want[mode] {
						t.Errorf("%d locks in %s, want %d", n, mode, want[mode])
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Only two things send a reservation to the store lock before it ran: a member whose
// groups cannot be read, and a caller nobody knows. Every other error ends it.
func TestPostgresReservationFallsBackOnlyWhenItMust(t *testing.T) {
	dsn := postgresAccessTestDSN(t)
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var name string
	if err := admin.QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(`ALTER DATABASE ` + name + ` SET lock_timeout = '500ms'`); err != nil {
		t.Fatal(err)
	}
	st := sharedAmountStore(t, dsn, 0)
	reserve := func(ctx context.Context, p *Principal) (runs int, memberLocks bool, err error) {
		err = st.WithReservationTx(ctx, p, func(_ context.Context, tx QuotaTx) error {
			runs++
			memberLocks = tx.LocksOneMember()
			return nil
		})
		return runs, memberLocks, err
	}

	if runs, memberLocks, err := reserve(t.Context(), &Principal{User: "nobody", Groups: []string{"eng"}}); runs != 1 || memberLocks || err != nil {
		t.Errorf("unknown caller: ran %d times, member locks %t, %v", runs, memberLocks, err)
	}

	block, err := admin.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer block.Rollback()
	if _, err := block.Exec(`LOCK TABLE principals IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	var refused *pgconn.PgError
	if runs, _, err := reserve(t.Context(), bobInEng); runs != 0 || !errors.As(err, &refused) || refused.Code != "55P03" {
		t.Errorf("lock timeout: ran %d times, %v", runs, err)
	}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if runs, _, err := reserve(short, bobInEng); runs != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ended context: ran %d times, %v", runs, err)
	}
	if err := block.Rollback(); err != nil {
		t.Fatal(err)
	}

	if _, err := st.DB().Exec(`UPDATE principals SET groups_json = '{' WHERE id = 'fred'`); err != nil {
		t.Fatal(err)
	}
	if runs, memberLocks, err := reserve(t.Context(), bobInEng); runs != 1 || memberLocks || err != nil {
		t.Errorf("unreadable groups: ran %d times, member locks %t, %v", runs, memberLocks, err)
	}
}

// A reservation can only add up and change what it locked.
func TestPostgresReservationStaysInsideItsLocks(t *testing.T) {
	st := sharedAmountStore(t, postgresAccessTestDSN(t), 0)
	attempts := map[string]string{}
	for _, user := range []string{"bob", "fred"} {
		id, err := st.InsertAttemptIntent(t.Context(), AttemptIntent{RequestID: "of-" + user, UserID: user})
		if err != nil {
			t.Fatal(err)
		}
		attempts[user] = id
	}
	if err := st.WithReservationTx(t.Context(), bobInEng, func(ctx context.Context, tx QuotaTx) error {
		if members, err := tx.ResolveGroupMemberIDs(ctx, "eng", "bob"); err != nil || !slices.Equal(members, []string{"bob", "gina"}) {
			t.Errorf("locked members: %v, %v", members, err)
		}
		if members, err := tx.ResolveGroupMemberIDs(ctx, "design", "bob"); !errors.Is(err, errOutsideLocks) {
			t.Errorf("members without a lock: %v, %v", members, err)
		}
		if err := tx.SetPendingQuotaExemption(ctx, attempts["fred"], true); !errors.Is(err, ErrNotFound) {
			t.Errorf("attempt of somebody else: %v", err)
		}
		return tx.SetPendingQuotaExemption(ctx, attempts["bob"], true)
	}); err != nil {
		t.Fatal(err)
	}
	var exempt string
	if err := st.DB().QueryRow(`SELECT string_agg(user_id, ',') FROM ledger_events WHERE quota_exempt = 1`).Scan(&exempt); err != nil || exempt != "bob" {
		t.Errorf("exempt attempts of %q, %v", exempt, err)
	}
}

// One session has the middle one of three locks. Another one must have the first
// by then, wait for the middle and not have the last.
func TestPostgresMemberLocksAreTakenInOrder(t *testing.T) {
	st := sharedAmountStore(t, postgresAccessTestDSN(t), 0)
	keys := []db.LockKey{memberLock("bob"), memberLock("gina"), memberLock("fred")}
	slices.SortFunc(keys, func(a, b db.LockKey) int {
		if a.Key() < b.Key() {
			return -1
		}
		return 1
	})
	middle, err := st.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer middle.Rollback()
	if err := db.AcquireMemberLocks(t.Context(), db.DialectPostgres, middle, keys[1:2], nil); err != nil {
		t.Fatal(err)
	}
	all, err := st.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer all.Rollback()
	var pid int
	if err := all.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- db.AcquireMemberLocks(t.Context(), db.DialectPostgres, all, keys[2:], []db.LockKey{keys[1], keys[0]})
	}()
	got := func() (locks []string) {
		t.Helper()
		for _, key := range keys {
			state := "none"
			err := st.DB().QueryRow(`SELECT CASE WHEN granted THEN 'held' ELSE 'waits' END FROM pg_locks
				WHERE locktype = 'advisory' AND pid = ? AND (classid::bigint << 32 | objid::bigint) = ?`, pid, key.Key()).Scan(&state)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				t.Fatal(err)
			}
			locks = append(locks, state)
		}
		return locks
	}
	want := []string{"held", "waits", "none"}
	var locks []string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if locks = got(); slices.Contains(locks, "waits") {
			break
		}
	}
	if !slices.Equal(locks, want) {
		t.Errorf("locks %v, want %v", locks, want)
	}
	if err := middle.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPostgresOptionalReservationSkipsMemberLocksWhenUnused(t *testing.T) {
	st := sharedAmountStore(t, postgresAccessTestDSN(t), 0)
	blocker, err := st.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if err := db.AcquireMemberLocks(t.Context(), db.DialectPostgres, blocker, []db.LockKey{memberLock("bob")}, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := st.WithOptionalReservationTx(ctx, bobInEng, func(_ context.Context, tx QuotaTx) error {
		if tx.LocksOneMember() {
			t.Error("expected LocksOneMember() == false before LockMembers is called")
		}
		return nil
	}); err != nil {
		t.Fatalf("optional reservation blocked on member lock without calling LockMembers: %v", err)
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Must still wait on an exclusive store lock.
	storeBlocker, err := st.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer storeBlocker.Rollback()
	if _, err := storeBlocker.Exec(`SELECT pg_advisory_xact_lock($1)`, pgWriteLockKey); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer stop()
	err = st.WithOptionalReservationTx(short, bobInEng, func(context.Context, QuotaTx) error {
		t.Error("should not run while exclusive store lock is held")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected optional reservation to wait for exclusive store lock, got %v", err)
	}
}

func TestPostgresOptionalReservationLocksMembersAndGuards(t *testing.T) {
	st := sharedAmountStore(t, postgresAccessTestDSN(t), 0)
	attemptID, err := st.InsertAttemptIntent(t.Context(), AttemptIntent{RequestID: "opt-bob", UserID: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithOptionalReservationTx(t.Context(), bobInEng, func(ctx context.Context, tx QuotaTx) error {
		if _, err := tx.ResolveGroupMemberIDs(ctx, "eng", "bob"); !errors.Is(err, errOutsideLocks) {
			t.Errorf("ResolveGroupMemberIDs before LockMembers = %v, want errOutsideLocks", err)
		}
		if err := tx.SetPendingQuotaExemption(ctx, attemptID, true); !errors.Is(err, errOutsideLocks) {
			t.Errorf("SetPendingQuotaExemption before LockMembers = %v, want errOutsideLocks", err)
		}
		if err := tx.LockMembers(ctx, bobInEng); err != nil {
			return err
		}
		if !tx.LocksOneMember() {
			t.Error("expected LocksOneMember() == true after LockMembers")
		}
		for mode, want := range map[string]int{"ShareLock": 2, "ExclusiveLock": 1} {
			var n int
			if err := tx.SQLTx().QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid() AND mode = ?`, mode).Scan(&n); err != nil {
				return err
			}
			if n != want {
				t.Errorf("%s count = %d, want %d", mode, n, want)
			}
		}
		return tx.SetPendingQuotaExemption(ctx, attemptID, true)
	}); err != nil {
		t.Fatal(err)
	}

	// Falls back to exclusive store lock when group exceeds maxMemberLocks.
	big := sharedAmountStore(t, postgresAccessTestDSN(t), maxMemberLocks-1)
	if err := big.WithOptionalReservationTx(t.Context(), bobInEng, func(ctx context.Context, tx QuotaTx) error {
		if err := tx.LockMembers(ctx, bobInEng); err != nil {
			return err
		}
		if tx.LocksOneMember() {
			t.Error("expected store-lock fallback for >maxMemberLocks group")
		}
		var excl int
		if err := tx.SQLTx().QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid() AND mode = 'ExclusiveLock'`).Scan(&excl); err != nil {
			return err
		}
		if excl != 1 {
			t.Errorf("ExclusiveLock count = %d, want 1", excl)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Falls back to exclusive store lock when a member's groups cannot be read.
	bad := sharedAmountStore(t, postgresAccessTestDSN(t), 0)
	if _, err := bad.DB().Exec(`UPDATE principals SET groups_json = '{' WHERE id = 'fred'`); err != nil {
		t.Fatal(err)
	}
	if err := bad.WithOptionalReservationTx(t.Context(), bobInEng, func(ctx context.Context, tx QuotaTx) error {
		if err := tx.LockMembers(ctx, bobInEng); err != nil {
			return err
		}
		if tx.LocksOneMember() {
			t.Error("expected store-lock fallback for unreadable groups")
		}
		var excl int
		if err := tx.SQLTx().QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid() AND mode = 'ExclusiveLock'`).Scan(&excl); err != nil {
			return err
		}
		if excl != 1 {
			t.Errorf("ExclusiveLock count = %d, want 1", excl)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresMemberAttemptTx(t *testing.T) {
	st := sharedAmountStore(t, postgresAccessTestDSN(t), 0)
	// Open a reservation lock for bob.
	bobLock, err := st.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer bobLock.Rollback()
	if _, err := bobLock.Exec(`SELECT pg_advisory_xact_lock_shared($1)`, pgWriteLockKey); err != nil {
		t.Fatal(err)
	}
	if err := db.AcquireMemberLocks(t.Context(), db.DialectPostgres, bobLock, []db.LockKey{memberLock("bob")}, nil); err != nil {
		t.Fatal(err)
	}

	// fred must proceed immediately beside bob's open reservation.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := st.WithMemberAttemptTx(ctx, "fred", func(ctx context.Context, tx *sql.Tx) error {
		var share, excl int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE mode = 'ShareLock'), COUNT(*) FILTER (WHERE mode = 'ExclusiveLock')
			FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()`).Scan(&share, &excl); err != nil {
			return err
		}
		if share != 1 || excl != 1 {
			t.Errorf("locks share=%d excl=%d, want 1/1", share, excl)
		}
		return nil
	}); err != nil {
		t.Fatalf("WithMemberAttemptTx(fred) blocked by bob: %v", err)
	}

	// bob must wait on bob's member lock.
	short, stop := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer stop()
	if err := st.WithMemberAttemptTx(short, "bob", func(context.Context, *sql.Tx) error {
		t.Error("bob attempt tx should wait on open bob reservation")
		return nil
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected WithMemberAttemptTx(bob) to block, got %v", err)
	}
	if err := bobLock.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Must also wait on exclusive store lock.
	storeLock, err := st.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer storeLock.Rollback()
	if _, err := storeLock.Exec(`SELECT pg_advisory_xact_lock($1)`, pgWriteLockKey); err != nil {
		t.Fatal(err)
	}
	short2, stop2 := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer stop2()
	if err := st.WithMemberAttemptTx(short2, "fred", func(context.Context, *sql.Tx) error {
		t.Error("should wait on exclusive store lock")
		return nil
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected WithMemberAttemptTx(fred) to wait on exclusive store lock, got %v", err)
	}
}
