package access

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

// SlotGrants compares a fixed name's target with its proposed replacement.
// A retired target must have evidence from its own retirement transaction.
type SlotGrants struct {
	Groups  []string
	retired *retiredSlotGrants
}

type retiredSlotGrants struct {
	Revision uint64   `json:"revision"`
	Groups   []string `json:"groups"`
	Personal string   `json:"personal"`
}

// Capture the people covered by grant patterns, including those who have
// never called the fixed name. Overlapping grants count only once.
func (s *SQLiteStore) slotGrantHolders(ctx context.Context, q rowsReader, from, to string) (map[string]bool, map[string]bool, error) {
	rows, err := q.QueryContext(ctx, s.rebind(`SELECT user_id, capability FROM capability_grants
		WHERE capability IN (?, ?) OR capability LIKE '%*%'`), from, to)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	before, after := map[string]bool{}, map[string]bool{}
	var matcher Service
	for rows.Next() {
		var user, pattern string
		if err := rows.Scan(&user, &pattern); err != nil {
			return nil, nil, err
		}
		rule := matcher.glob(pattern)
		if rule.MatchString(from) {
			before[user] = true
		}
		if rule.MatchString(to) {
			after[user] = true
		}
	}
	return before, after, rows.Err()
}

func (g retiredSlotGrants) fingerprint(capability string, users map[string]bool) string {
	raw, _ := json.Marshal([]any{capability, g.Revision, g.Groups, slices.Sorted(maps.Keys(users))})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

// Only a fixed name that still points at this model needs retirement
// evidence. Record the new policy revision before deleting personal grants.
func (s *SQLiteStore) recordRetiredSlotTx(ctx context.Context, tx *sql.Tx, ev *AuditEvent, name string, groups []string) error {
	slots, err := readModelSlots(ctx, tx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(slots, func(slot ModelSlot) bool {
		return slot.PrimaryModel == name || slices.Contains(slot.FallbackModels, name)
	}) {
		return nil
	}
	capability := managedModelPrefix + name
	var rev uint64
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT revision FROM model_group_policies WHERE capability = ?`), capability).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	users, _, err := s.slotGrantHolders(ctx, tx, capability, "")
	if err != nil {
		return err
	}
	if ev.retiredSlots == nil {
		ev.retiredSlots = map[string]retiredSlotGrants{}
	}
	prior := retiredSlotGrants{Revision: rev, Groups: groups}
	prior.Personal = prior.fingerprint(capability, users)
	ev.retiredSlots[name] = prior
	return nil
}

// RetiredSlotGrants uses the model policy's tombstone revision to exclude
// earlier lifetimes of the same name, even when the latest record is missing.
func (s *Service) RetiredSlotGrants(ctx context.Context, name string) (SlotGrants, error) {
	missing := SlotGrants{retired: &retiredSlotGrants{}}
	st := s.SQLiteStore()
	if st == nil {
		return missing, ErrNoStore
	}
	rows, err := st.readDB().QueryContext(ctx, st.rebind(`SELECT p.revision, a.summary
		FROM model_group_policies p CROSS JOIN audit_events a
		WHERE p.capability = ? AND a.summary LIKE '%"retired_slots":%'
		ORDER BY a.created_at DESC`), managedModelPrefix+name)
	if err != nil {
		return missing, err
	}
	defer rows.Close()
	for rows.Next() {
		var ev AuditEvent
		var rev uint64
		if err := rows.Scan(&rev, &ev.Summary); err != nil {
			return missing, err
		}
		decodeAuditSummary(&ev)
		prior, ok := ev.retiredSlots[name]
		if ok && rev > 0 && rev == prior.Revision && prior.Groups != nil && ev.Failure == "" {
			return SlotGrants{Groups: prior.Groups, retired: &prior}, nil
		}
	}
	return missing, rows.Err()
}

// SamePersonalGrants checks both gains and losses. Missing evidence can
// never match, even if the proposed model has no personal grants.
func (s *Service) SamePersonalGrants(ctx context.Context, from, to string, prior SlotGrants) (bool, error) {
	st := s.SQLiteStore()
	if st == nil {
		return false, ErrNoStore
	}
	before, after, err := st.slotGrantHolders(ctx, st.readDB(), from, to)
	if err != nil {
		return false, err
	}
	if old := prior.retired; old != nil {
		return old.Personal == old.fingerprint(from, after), nil
	}
	return maps.Equal(before, after), nil
}
