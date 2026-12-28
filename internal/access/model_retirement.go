package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Grants belong to the lifetime of a managed model, not its spelling. Compare
// with the stored routes inside the writer transaction, including disabled
// routes. A second provider or another API format preserves that lifetime.
func (s *SQLiteStore) resetChangedModelsTx(ctx context.Context, tx *sql.Tx, channels []ChannelRecord, ev *AuditEvent) error {
	next := map[string]bool{}
	for _, c := range channels {
		for _, d := range c.Deployments {
			if d.ArchivedAt == nil {
				next[d.PublicModel] = true
			}
		}
	}
	old, err := queryModelNamesTx(ctx, tx, "SELECT DISTINCT public_model FROM deployments WHERE archived_at IS NULL")
	if err != nil {
		return err
	}
	for _, name := range old {
		if !next[name] {
			if err := s.clearModelAccessTx(ctx, tx, name, ev); err != nil {
				return err
			}
		}
		delete(next, name)
	}
	// Staging a new name must clear old grants before it can be enabled, even
	// when no groups were requested or a previous binary wrote the old grants.
	if len(next) == 0 {
		return nil
	}
	names, err := orphanNamesTx(ctx, tx)
	if err != nil {
		return err
	}
	for _, name := range names {
		if next[name] {
			if err := s.clearModelAccessTx(ctx, tx, name, ev); err != nil {
				return err
			}
		}
	}
	return nil
}

func queryModelNamesTx(ctx context.Context, tx *sql.Tx, query string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func orphanNamesTx(ctx context.Context, tx *sql.Tx) ([]string, error) {
	caps, err := queryModelNamesTx(ctx, tx, `
		SELECT capability FROM (
			SELECT capability FROM model_group_policies WHERE groups_json <> '[]'
			UNION SELECT capability FROM capability_grants
			UNION SELECT capability FROM access_requests WHERE status = 'pending'
		) AS policies WHERE capability LIKE 'model:managed/%'
		EXCEPT SELECT 'model:managed/' || public_model FROM deployments WHERE archived_at IS NULL`)
	var names []string
	for _, capability := range caps {
		if name, ok := strings.CutPrefix(capability, managedModelPrefix); ok {
			names = append(names, name)
		}
	}
	return names, err
}

// RetireOrphanedModels repairs grants left by older gateways on first load.
// The route check and the cleanup take the same database write lock.
func (s *Service) RetireOrphanedModels(ctx context.Context) error {
	st := s.SQLiteStore()
	if st == nil {
		return ErrNoStore
	}
	return st.WithTx(ctx, func(tx *sql.Tx) error {
		names, err := orphanNamesTx(ctx, tx)
		if err != nil || len(names) == 0 {
			return err
		}
		for _, name := range names {
			ev := AuditEvent{Actor: "system", AuthMethod: "internal", Action: "model.access.cleanup", TargetKind: "model", TargetID: managedModelPrefix + name, TargetName: name}
			if err := st.clearModelAccessTx(ctx, tx, name, &ev); err != nil {
				return err
			}
			if _, err := st.InsertAuditEventTx(ctx, tx, ev); err != nil {
				return err
			}
		}
		return bumpConfigWatermarkTx(ctx, tx)
	})
}

// retiredModels is the row whose revision counts the names that models gave up,
// by removal or rename. No model has an empty name, so it never holds a grant.
const retiredModels = managedModelPrefix

// clearGroupGrantsTx takes a capability away from every group and raises its revision.
func (s *SQLiteStore) clearGroupGrantsTx(ctx context.Context, tx *sql.Tx, capability string) error {
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO model_group_policies (capability, groups_json, revision)
		VALUES (?, '[]', 1) ON CONFLICT(capability) DO UPDATE SET groups_json = '[]', revision = model_group_policies.revision + 1`), capability)
	return err
}

// Key allowlists only narrow existing access. Never remove an allowlist entry:
// an empty allowlist would give a formerly limited key access to other models.
func (s *SQLiteStore) clearModelAccessTx(ctx context.Context, tx *sql.Tx, name string, ev *AuditEvent) error {
	capID := managedModelPrefix + name
	var raw string
	err := tx.QueryRowContext(ctx, s.rebind("SELECT groups_json FROM model_group_policies WHERE capability = ?"), capID).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	groups := []string{}
	if err == nil {
		if err := json.Unmarshal([]byte(raw), &groups); err != nil {
			return err
		}
	}
	// Keep a revision even for an ungranted removed model. A page opened
	// before removal must not be able to grant access to its replacement.
	for _, capability := range []string{capID, retiredModels} {
		if err := s.clearGroupGrantsTx(ctx, tx, capability); err != nil {
			return err
		}
	}
	if ev != nil && groups != nil {
		if err := s.recordRetiredSlotTx(ctx, tx, ev, name, groups); err != nil {
			return err
		}
	}
	var changes AuditChanges
	changes.Add(name, "groups", strings.Join(groups, ", "), "")
	actor := "system"
	if ev != nil {
		actor = ev.Actor
	}
	run := func(field, query string, args ...any) error {
		result, err := tx.ExecContext(ctx, s.rebind(query), args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		changes.Add(name, field, strconv.FormatInt(n, 10), "0")
		return nil
	}
	if err := run("grants", "DELETE FROM capability_grants WHERE capability = ?", capID); err != nil {
		return err
	}
	if err := run("pending_requests", `UPDATE access_requests SET status = 'rejected', decided_by = ?, decided_at = ?
		WHERE capability = ? AND status = 'pending'`, actor, formatTimeRFC3339Nano(time.Now()), capID); err != nil {
		return err
	}
	if ev != nil && len(changes.List) > 0 {
		for _, field := range changes.Fields() {
			if !slices.Contains(ev.ChangedFields, field) {
				ev.ChangedFields = append(ev.ChangedFields, field)
			}
		}
		for _, change := range ev.Changes {
			changes.append(change)
		}
		ev.Changes = changes.List
		ev.MoreChanges += changes.More
	}
	return nil
}
