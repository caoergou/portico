package access

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/caoergou/tollarch/internal/db"
)

// Write transactions on PostgreSQL, from the widest lock to the narrowest.
//
//   - WithTx takes the store lock exclusively. Nothing else runs beside it. Every
//     write that is not named below uses it, and so must every write of what
//     requests decide by: limits, groups, shared amounts, people, keys.
//   - WithReservationTx takes the store lock in shared mode, then an exclusive lock
//     for the member who spends and a shared one for every other member whose
//     spending it adds up for a shared amount.
//   - WithAttemptTx takes the store lock in shared mode, then an exclusive lock for
//     the member whose attempt it is.
//   - WithUnorderedTx takes only the store lock in shared mode.
//
// This keeps limits because of three rules:
//
//  1. Whoever changes what a member spent or holds has the store lock or that
//     member's lock exclusively. Whoever adds it up has one of them too, at least
//     shared. The lock names the member and never a group: replicas may see
//     different groups for one member, from their configuration files or sign-in
//     mapping, but each locks exactly the members it adds up.
//  2. Nothing is added up before all locks are held. READ COMMITTED gives every
//     statement a new snapshot, so what others committed before is seen.
//  3. The store lock comes first and the member locks follow in ascending order,
//     all in one statement. A transaction never asks for the store lock again.
//
// A key belongs to one member for ever and its ID stands only in that member's
// rows, so the lock of the member covers the amount of a key as well.
//
// One read goes beyond the locks: quota.CheckSharedAccounts looks for money of
// service accounts that were deleted, whose groups nobody knows. A settlement may
// commit just after it. That is the same as a settlement that comes later, because
// a settlement reads nothing of others. A reservation of such an account does, and
// takes the store lock.

// errStoreLockHeld refuses a write transaction opened with the context of a
// callback of WithReservationTx, WithAttemptTx or WithUnorderedTx. It would wait
// for itself until its context ends. Nothing refuses it with another context, or
// inside WithTx and WithQuotaTx, whose callbacks get none.
var errStoreLockHeld = errors.New("a transaction that holds the store lock must not open another write transaction")

// errOutsideLocks reports a sum over a member whose spending is not locked.
var errOutsideLocks = errors.New("a shared amount includes a member who is not locked")

// maxMemberLocks bounds the member locks of one transaction. All connections share
// one lock table, by default with room for 64 locks each, and when it is full
// statements of everybody fail. A reservation also has the store lock there, its
// transaction ID, and locks on about 40 tables and indexes. PostgreSQL 18 keeps
// those apart, but before that only 16 for each connection. With 32 members
// PostgreSQL 16 had 59 locks in the table, and 34 with PostgreSQL 18. A larger
// group takes the store lock instead.
const maxMemberLocks = 32

type insideWriteKey struct{}

func insideWrite(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, insideWriteKey{}, true)
}

func isInsideWrite(ctx context.Context) bool {
	return ctx != nil && ctx.Value(insideWriteKey{}) != nil
}

func memberLock(user string) db.LockKey {
	return db.LockKey{Namespace: "member", Resource: "id:" + user}
}

// withSharedStoreLock runs fn beside other transactions that do not have the store
// lock exclusively. fn must use the context that it gets, which refuses a nested
// write transaction. SQLite has one writer, so there it is WithTx.
func (s *SQLiteStore) withSharedStoreLock(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	inside := insideWrite(ctx)
	if s.Dialect() != db.DialectPostgres {
		return s.WithTx(ctx, func(tx *sql.Tx) error { return fn(inside, tx) })
	}
	if isInsideWrite(ctx) {
		return errStoreLockHeld
	}
	return s.runTx(ctx, "SELECT pg_advisory_xact_lock_shared($1)", func(tx *sql.Tx) error { return fn(inside, tx) })
}

// WithUnorderedTx runs a write that reads nothing of other requests and may come
// before or after any of them: the record of a request that starts, and the last
// use of a key. A record that starts has no charge yet. It only names the key of a
// hold, which until then counts for every key of the member.
func (s *SQLiteStore) WithUnorderedTx(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	return s.withSharedStoreLock(ctx, fn)
}

// WithAttemptTx runs a write that ends the attempt with this ledger ID. Nobody adds
// up the member's spending meanwhile. The member of a row never changes, so it can
// be read before it is locked; fn has to read everything else itself.
func (s *SQLiteStore) WithAttemptTx(ctx context.Context, attemptID string, fn func(context.Context, *sql.Tx) error) error {
	return s.withSharedStoreLock(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if s.Dialect() == db.DialectPostgres {
			var user string
			err := tx.QueryRowContext(ctx, s.rebind(`SELECT user_id FROM ledger_events WHERE id = ?`), attemptID).Scan(&user)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err := db.AcquireMemberLocks(ctx, s.Dialect(), tx, []db.LockKey{memberLock(user)}, nil); err != nil {
				return err
			}
		}
		return fn(ctx, tx)
	})
}

// errNeedsStoreLock sends a reservation to the exclusive store lock.
var errNeedsStoreLock = errors.New("the members of a shared amount cannot be locked one by one")

func (c *serviceQuotaCoordinator) WithReservationTx(ctx context.Context, p *Principal, fn func(context.Context, QuotaTx) error) error {
	return c.st.withReservationTx(ctx, c.svc, p, fn)
}

// WithReservationTx satisfies QuotaCoordinator without a Service configuration.
func (s *SQLiteStore) WithReservationTx(ctx context.Context, p *Principal, fn func(context.Context, QuotaTx) error) error {
	return s.withReservationTx(ctx, nil, p, fn)
}

func (s *SQLiteStore) withReservationTx(ctx context.Context, svc *Service, p *Principal, fn func(context.Context, QuotaTx) error) error {
	return s.runReservationTx(ctx, svc, p, true, fn)
}

func (c *serviceQuotaCoordinator) WithOptionalReservationTx(ctx context.Context, p *Principal, fn func(context.Context, QuotaTx) error) error {
	return c.st.withOptionalReservationTx(ctx, c.svc, p, fn)
}

// WithOptionalReservationTx satisfies QuotaCoordinator without a Service configuration.
func (s *SQLiteStore) WithOptionalReservationTx(ctx context.Context, p *Principal, fn func(context.Context, QuotaTx) error) error {
	return s.withOptionalReservationTx(ctx, nil, p, fn)
}

func (s *SQLiteStore) withOptionalReservationTx(ctx context.Context, svc *Service, p *Principal, fn func(context.Context, QuotaTx) error) error {
	return s.runReservationTx(ctx, svc, p, false, fn)
}

func (s *SQLiteStore) runReservationTx(ctx context.Context, svc *Service, p *Principal, eagerLock bool, fn func(context.Context, QuotaTx) error) error {
	err := errNeedsStoreLock
	var member string
	if p != nil {
		member = p.User
	}
	if s.Dialect() != db.DialectPostgres || p != nil {
		err = s.withSharedStoreLock(ctx, func(ctx context.Context, tx *sql.Tx) error {
			q := &sqliteQuotaTx{
				svc:             svc,
				st:              s,
				tx:              tx,
				reservation:     true,
				member:          member,
				needsMemberLock: s.Dialect() == db.DialectPostgres && !eagerLock,
			}
			if s.Dialect() == db.DialectPostgres && eagerLock {
				if err := q.lockMembers(ctx, p); err != nil {
					return err
				}
			}
			return fn(ctx, q)
		})
	}
	if !errors.Is(err, errNeedsStoreLock) {
		return err
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return fn(insideWrite(ctx), &sqliteQuotaTx{
			svc:                svc,
			st:                 s,
			tx:                 tx,
			reservation:        true,
			exclusiveStoreLock: true,
			member:             member,
		})
	})
}

// WithMemberAttemptTx acquires the shared store lock and userID's exclusive
// member lock in a single PostgreSQL round trip (preserving lock ordering:
// store lock first, member lock second) so SettleAttempt avoids pre-reading
// ledger_events.user_id when the caller already knows it.
func (s *SQLiteStore) WithMemberAttemptTx(ctx context.Context, userID string, fn func(context.Context, *sql.Tx) error) error {
	inside := insideWrite(ctx)
	if s.Dialect() != db.DialectPostgres {
		return s.WithTx(ctx, func(tx *sql.Tx) error { return fn(inside, tx) })
	}
	if isInsideWrite(ctx) {
		return errStoreLockHeld
	}
	return s.runTxWithLocks(ctx, []int64{pgWriteLockKey, memberLock(userID).Key()}, []bool{false, true}, func(tx *sql.Tx) error {
		return fn(inside, tx)
	})
}

// lockMembers locks the caller and everybody whose spending counts toward a shared
// amount of the caller. The groups and their amounts cannot change while the store
// lock is held, so what is read here is still true once the locks are there.
func (q *sqliteQuotaTx) lockMembers(ctx context.Context, p *Principal) error {
	pools, err := q.ReadEnabledGroupSharedPools(ctx, p.Groups)
	if err != nil {
		return err
	}
	if len(pools) > 0 {
		// A service account that was deleted meanwhile is in nobody's groups, so
		// nobody locks it. Two of them would not see each other.
		all, err := q.memberships(ctx)
		if err != nil {
			return err
		}
		if _, known := all[p.User]; !known {
			return errNeedsStoreLock
		}
	}
	locked := map[string]bool{p.User: true}
	for _, pool := range pools {
		members, err := q.resolveGroupMemberIDs(ctx, pool.GroupID, p.User)
		if errors.Is(err, errGroupsUnreadable) {
			// Whether that refuses the request is not decided here: an exempt
			// model does not ask.
			return errNeedsStoreLock
		}
		if err != nil {
			return err
		}
		for _, id := range members {
			locked[id] = true
		}
	}
	if len(locked) > maxMemberLocks {
		return errNeedsStoreLock
	}
	others := make([]db.LockKey, 0, len(locked))
	for id := range locked {
		others = append(others, memberLock(id))
	}
	if err := db.AcquireMemberLocks(ctx, q.st.Dialect(), q.tx, []db.LockKey{memberLock(p.User)}, others); err != nil {
		return err
	}
	q.locked, q.lockedGroups, q.lockedPools = locked, slices.Clone(p.Groups), pools
	return nil
}
