package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"
)

// ModelRename is what moves together with the routes of a renamed model.
type ModelRename struct {
	From, To string
	// Merge joins a model that already exists. Its access rules then apply and
	// nothing that was granted for the old name carries over.
	Merge            bool
	Reviewed         []string
	UpdateFixedNames bool
	// Slots are the fixed model names to repoint, at the revisions that were read.
	Slots []ModelSlot
}

type FixedNamesChanged struct{ Names []string }

func (*FixedNamesChanged) Error() string {
	return "Fixed model names changed. Review them and try again."
}

const managedModelPrefix = "model:managed/"

// CommitModelRename saves the renamed routes, the access granted for the old
// name and the chosen fixed model names in one transaction with one audit record.
func (s *SQLiteStore) CommitModelRename(ctx context.Context, expected *RoutingRevisions, channels []ChannelRecord, probeBlobs map[string]json.RawMessage, proxies []ProxyRecord, rename ModelRename, ev AuditEvent) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		// WriteModelSlot takes this same lock. A replica can have an older
		// snapshot than the one committed before we acquired it.
		slots, err := readModelSlots(ctx, tx)
		if err != nil {
			return err
		}
		names := []string{}
		for _, slot := range slots {
			if slot.PrimaryModel == rename.From || slices.Contains(slot.FallbackModels, rename.From) {
				names = append(names, slot.Name)
			}
		}
		if !slices.Equal(names, rename.Reviewed) {
			return &FixedNamesChanged{names}
		}
		// The replica that prepared the updates must know the same names.
		// The UPDATE below also checks each chain's revision.
		if rename.UpdateFixedNames && !slices.EqualFunc(names, rename.Slots, func(name string, slot ModelSlot) bool { return name == slot.Name }) {
			return ErrSlotConflict
		}
		// A merge retires the old model without transferring its grants.
		if rename.Merge {
			if err := s.clearModelAccessTx(ctx, tx, rename.From, &ev); err != nil {
				return err
			}
		}
		if err := s.commitRoutingTx(ctx, tx, expected, channels, probeBlobs, proxies, &ev); err != nil {
			return err
		}
		if !rename.Merge {
			if err := s.moveModelAccessTx(ctx, tx, rename.From, rename.To); err != nil {
				return err
			}
		}
		now := formatTimeRFC3339Nano(time.Now().UTC())
		for _, slot := range rename.Slots {
			chain, err := json.Marshal(append([]string{}, slot.FallbackModels...))
			if err != nil {
				return err
			}
			if slot.Revision == math.MaxInt64 {
				return ErrSlotConflict
			}
			res, err := tx.ExecContext(ctx, s.rebind(`UPDATE model_slots SET primary_model = ?, fallback_models_json = ?, revision = ?, updated_by = ?, updated_at = ?
				WHERE name = ? AND revision = ?`), slot.PrimaryModel, string(chain), slot.Revision+1, ev.Actor, now, slot.Name, slot.Revision)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return errors.Join(ErrSlotConflict, err)
			}
		}
		return nil
	})
}

// moveModelAccessTx gives the new name exactly the access of the old one. No
// model has the new name, so rules left from a removed model are dropped: they
// must not widen access.
func (s *SQLiteStore) moveModelAccessTx(ctx context.Context, tx *sql.Tx, from, to string) error {
	oldCap, newCap := managedModelPrefix+from, managedModelPrefix+to
	exec := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, s.rebind(query), args...)
		return err
	}
	var groups string
	var revision, stale int64
	err := tx.QueryRowContext(ctx, s.rebind(`SELECT groups_json, revision FROM model_group_policies WHERE capability = ?`), oldCap).Scan(&groups, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		groups, err = "[]", nil
	}
	if err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT revision FROM model_group_policies WHERE capability = ?`), newCap).Scan(&stale); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// Keep revisions rising under both names, so a stale page cannot save.
	next := max(revision, stale) + 1
	for capability, value := range map[string]string{newCap: groups, oldCap: "[]"} {
		if err := exec(`INSERT INTO model_group_policies (capability, groups_json, revision) VALUES (?, ?, ?)
			ON CONFLICT(capability) DO UPDATE SET groups_json = excluded.groups_json, revision = excluded.revision`, capability, value, next); err != nil {
			return err
		}
	}
	if err := s.clearGroupGrantsTx(ctx, tx, retiredModels); err != nil {
		return err
	}
	if err := exec(`DELETE FROM capability_grants WHERE capability = ?`, newCap); err != nil {
		return err
	}
	if err := exec(`UPDATE capability_grants SET capability = ? WHERE capability = ?`, newCap, oldCap); err != nil {
		return err
	}
	if err := exec(`UPDATE access_requests SET capability = ? WHERE capability = ? AND status = 'pending'`, newCap, oldCap); err != nil {
		return err
	}
	return s.moveKeyModelsTx(ctx, tx, from, to)
}

// moveKeyModelsTx keeps a key that is limited to the old name limited to the
// same model under its new name.
func (s *SQLiteStore) moveKeyModelsTx(ctx context.Context, tx *sql.Tx, from, to string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, allowed_models_json FROM api_keys WHERE allowed_models_json IS NOT NULL`)
	if err != nil {
		return err
	}
	changed := map[string]string{}
	for rows.Next() {
		var id, raw string
		var models []string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		if json.Unmarshal([]byte(raw), &models) != nil {
			continue // an unreadable limit stays as it is
		}
		found := false
		for i, name := range models {
			for _, prefix := range []string{"", "managed/", managedModelPrefix} {
				if name == prefix+from {
					models[i], found = prefix+to, true
				}
			}
		}
		if !found {
			continue
		}
		slices.Sort(models)
		next, err := json.Marshal(slices.Compact(models))
		if err != nil {
			rows.Close()
			return err
		}
		changed[id] = string(next)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for id, value := range changed {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE api_keys SET allowed_models_json = ? WHERE id = ?`), value, id); err != nil {
			return err
		}
	}
	return nil
}
