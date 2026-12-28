package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

type ModelSlot struct {
	// Set only for a reviewed write. These guards are never persisted or returned.
	ReviewSequence *int64          `json:"-"`
	ReviewUsage    *SlotUsageGuard `json:"-"`

	Name           string   `json:"name"`
	PrimaryModel   string   `json:"primary_model"`
	FallbackModels []string `json:"fallback_models,omitempty"`
	Revision       int64    `json:"revision"`
}

var ErrSlotConflict = errors.New("slot revision changed")

func (s *SQLiteStore) ModelSlots(ctx context.Context) ([]ModelSlot, error) {
	return readModelSlots(ctx, s.db)
}

func readModelSlots(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]ModelSlot, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, primary_model, fallback_models_json, revision FROM model_slots WHERE primary_model <> '' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelSlot{}
	for rows.Next() {
		var slot ModelSlot
		var fallbacks string
		if err := rows.Scan(&slot.Name, &slot.PrimaryModel, &fallbacks, &slot.Revision); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(fallbacks), &slot.FallbackModels); err != nil || slot.FallbackModels == nil {
			return nil, fmt.Errorf("invalid model slot targets for %q", slot.Name)
		}
		out = append(out, slot)
	}
	// slotIndex and rename comparisons use byte order, regardless of SQL collation.
	slices.SortFunc(out, func(a, b ModelSlot) int { return strings.Compare(a.Name, b.Name) })
	return out, rows.Err()
}

// WriteModelSlot keeps a tombstone on deletion. A new binding of the same
// name starts above the last revision so stale clients cannot edit it.
func (s *SQLiteStore) WriteModelSlot(ctx context.Context, next ModelSlot, ev AuditEvent) (ModelSlot, error) {
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var old ModelSlot
		oldChain := "[]"
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT primary_model, fallback_models_json, revision FROM model_slots WHERE name=?`), next.Name).Scan(&old.PrimaryModel, &oldChain, &old.Revision)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := json.Unmarshal([]byte(oldChain), &old.FallbackModels); err != nil || old.FallbackModels == nil {
			return fmt.Errorf("invalid stored fallback list")
		}
		expected := old.Revision
		if old.PrimaryModel == "" {
			expected = 0
		}
		if next.Revision != expected || old.Revision == math.MaxInt64 || (next.PrimaryModel == "" && expected == 0) {
			return ErrSlotConflict
		}
		if review := next.ReviewUsage; review != nil {
			usage, err := s.slotUsage(ctx, tx, next.Name, review.From)
			if err != nil {
				return err
			}
			if usage != *review {
				return ErrSlotConflict
			}
			next.ReviewUsage = nil
		}
		next.Revision = old.Revision + 1
		ev.Action = "model_slot.update"
		if next.PrimaryModel == "" {
			ev.Action = "model_slot.delete"
		} else if expected == 0 {
			ev.Action = "model_slot.create"
		}
		ev.TargetKind, ev.TargetID = "model_slot", next.Name
		ev.ChangedFields = []string{"revision"}
		if old.PrimaryModel != next.PrimaryModel {
			ev.ChangedFields = append(ev.ChangedFields, "primary_model")
		}
		ev.Summary = fmt.Sprintf("primary_model %q -> %q (rev=%d)", old.PrimaryModel, next.PrimaryModel, next.Revision)
		var changes AuditChanges
		changes.Add("", "primary_model", old.PrimaryModel, next.PrimaryModel)
		changes.Add("", "fallback_models", strings.Join(old.FallbackModels, ", "), strings.Join(next.FallbackModels, ", "))
		ev.Changes = changes.List
		chain := "[]"
		if len(next.FallbackModels) > 0 {
			data, err := json.Marshal(next.FallbackModels)
			if err != nil {
				return err
			}
			chain = string(data)
		}
		if chain != oldChain {
			ev.ChangedFields = append(ev.ChangedFields, "fallback_models")
			ev.Summary += fmt.Sprintf(", fallback_models %s -> %s", oldChain, chain)
		}
		ev.CreatedAt = time.Now().UTC()
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO model_slots(name, primary_model, fallback_models_json, revision, updated_by, updated_at)
			VALUES(?,?,?,?,?,?) ON CONFLICT(name) DO UPDATE SET primary_model=excluded.primary_model,
			fallback_models_json=excluded.fallback_models_json, revision=excluded.revision, updated_by=excluded.updated_by, updated_at=excluded.updated_at`),
			next.Name, next.PrimaryModel, chain, next.Revision, ev.Actor, formatTimeRFC3339Nano(ev.CreatedAt))
		if err != nil {
			return err
		}
		if next.ReviewSequence != nil {
			// A concurrent policy, probe or routing change invalidates the
			// review even when the binding itself has not changed.
			res, err := tx.ExecContext(ctx, s.rebind(`UPDATE quota_settings SET revision=revision+1
				WHERE kind=? AND target='' AND revision=? AND revision < 9223372036854775806`), configWatermarkKind, *next.ReviewSequence)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n != 1 {
				return ErrSlotConflict
			}
			next.ReviewSequence = nil
		} else if err := bumpConfigWatermarkTx(ctx, tx); err != nil {
			return err
		}
		_, err = s.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	return next, err
}

// PreviousSlotBindings recovers the exact ordered targets from the audit
// record written in the same transaction as the current slot. Renames,
// recreations and old audit records without structured changes are ineligible.
func (s *Service) PreviousSlotBindings(ctx context.Context, current []ModelSlot) (map[string]ModelSlot, error) {
	out := map[string]ModelSlot{}
	if len(current) == 0 {
		return out, nil
	}
	st := s.activeStore()
	if st == nil || st.sql == nil {
		return nil, ErrNoStore
	}
	slots := make(map[string]ModelSlot, len(current))
	for _, slot := range current {
		slots[slot.Name] = slot
	}
	rows, err := st.sql.readDB().QueryContext(ctx, `SELECT s.name, s.revision, a.summary
 FROM model_slots s JOIN audit_events a ON s.name=a.target_id AND s.updated_at=a.created_at
 WHERE a.target_kind='model_slot' AND a.action='model_slot.update' AND s.primary_model <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var rev int64
		var ev AuditEvent
		if err := rows.Scan(&name, &rev, &ev.Summary); err != nil {
			return nil, err
		}
		slot, ok := slots[name]
		if !ok || slot.Revision != rev {
			continue
		}
		decodeAuditSummary(&ev)
		if len(ev.Changes) == 0 || ev.MoreChanges > 0 {
			continue
		}
		old := slot
		for _, change := range ev.Changes {
			switch change.Field {
			case "primary_model":
				if change.To != slot.PrimaryModel {
					return nil, ErrSlotConflict
				}
				old.PrimaryModel = change.From
			case "fallback_models":
				if change.To != strings.Join(slot.FallbackModels, ", ") {
					return nil, ErrSlotConflict
				}
				old.FallbackModels = []string{}
				if change.From != "" {
					old.FallbackModels = strings.Split(change.From, ", ")
				}
			}
		}
		out[name] = old
	}
	return out, rows.Err()
}
