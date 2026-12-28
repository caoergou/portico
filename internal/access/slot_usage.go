package access

import (
	"context"
	"database/sql"
	"time"
)

// SlotUsageGuard covers requests for one fixed name across all its revisions.
// A settlement changes Pending without adding another request.
type SlotUsageGuard struct {
	From           time.Time
	Count, Pending int64
	scopes         slotScopeDigest
}

// SlotUsageSnapshot starts a review before the caller scans the request history.
// The write checks the same lower bound, including any newer requests.
func (s *Service) SlotUsageSnapshot(ctx context.Context, name string, from time.Time) (SlotUsageGuard, error) {
	st := s.SQLiteStore()
	if st == nil {
		return SlotUsageGuard{}, ErrNoStore
	}
	return st.slotUsage(ctx, st.readDB(), name, from)
}

func (s *SQLiteStore) slotUsage(ctx context.Context, q interface {
	rowQuerier
	rowsReader
}, name string, from time.Time) (SlotUsageGuard, error) {
	usage := SlotUsageGuard{From: from}
	err := q.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*), COUNT(CASE WHEN status='pending' THEN 1 END)
		FROM ledger_events WHERE requested_model=? AND slot_revision>0 AND created_at>=?`),
		name, from.UTC().Format(sqliteFixedTimeLayout)).Scan(&usage.Count, &usage.Pending)
	if err == nil {
		usage.scopes, err = slotScopeSnapshot(ctx, q)
	}
	return usage, err
}

// CheckSlotRevision lets a replica check a cached binding before it resolves
// the request. The intent must check it again under the write lock.
func (s *Service) CheckSlotRevision(ctx context.Context, name string, revision int64) error {
	st := s.SQLiteStore()
	if st == nil {
		return ErrNoStore
	}
	return st.checkSlotRevision(ctx, st.readDB(), name, revision)
}

// CheckSlotRevisionTx runs under the same store lock as the intent insert.
// A request starting after a replacement must resolve the new binding.
func (s *SQLiteStore) CheckSlotRevisionTx(ctx context.Context, tx *sql.Tx, name string, revision int64) error {
	return s.checkSlotRevision(ctx, tx, name, revision)
}

func (s *SQLiteStore) checkSlotRevision(ctx context.Context, q rowQuerier, name string, revision int64) error {
	if revision == 0 {
		return nil
	}
	var current bool
	if err := q.QueryRowContext(ctx, s.rebind(`SELECT EXISTS(SELECT 1 FROM model_slots
		WHERE name=? AND revision=? AND primary_model<>'')`), name, revision).Scan(&current); err != nil {
		return err
	}
	if !current {
		return ErrSlotConflict
	}
	return nil
}
