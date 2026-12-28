package access

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const modelScopedKeys = "k.revoked_at IS NULL AND k.allowed_models_json IS NOT NULL"

// ReachesSlotTarget checks the ordered fallback path. Dispatch stops at
// the first authorization error, even if a later target would be allowed.
func ReachesSlotTarget(earlier []string, allows func(string) bool) bool {
	for _, target := range earlier {
		if !allows(target) {
			return false
		}
	}
	return true
}

// SameSlotKeyAccess runs after the group and personal grants matched.
// A key for the fixed name works on both targets. Otherwise a change in
// scope matters only for an active owner with a base grant on the model.
func (s *Service) SameSlotKeyAccess(ctx context.Context, slot, from, to string, earlier []string) (bool, error) {
	st := s.SQLiteStore()
	if st == nil {
		return false, ErrNoStore
	}
	rows, err := st.readDB().QueryContext(ctx, `SELECT k.id, k.user_id, k.principal_kind, `+savedKeyLimitColumns+`
		FROM api_keys k WHERE `+modelScopedKeys)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	// Reuse the data plane's key parsing and matcher. Resolve each affected
	// owner once, after closing the cursor, without reading key material.
	now := time.Now()
	type owner struct{ user, kind string }
	changed := make(map[owner]string)
	for rows.Next() {
		var k StoredKey
		var limits savedKeyLimits
		if err := rows.Scan(append([]any{&k.ID, &k.User, &k.kind}, limits.dest()...)...); err != nil {
			return false, err
		}
		if k.setLimits(limits) != nil {
			return false, ErrStoreUnreadable
		}
		if k.IsExpired(now) || k.AllowsModel(slot) {
			continue
		}
		if k.AllowsModel(from) != k.AllowsModel(to) && ReachesSlotTarget(earlier, k.AllowsModel) {
			changed[owner{k.User, k.kind}] = k.ID
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	for owner, id := range changed {
		var p *Principal
		if owner.kind == PrincipalKindService {
			p, err = s.servicePrincipal(StoredKey{ID: id, User: owner.user})
		} else {
			p, err = s.keyPrincipal(owner.user, "")
		}
		if errors.Is(err, ErrUnauthenticated) {
			continue
		}
		if err != nil {
			return false, err
		}
		// Use the live target. The old one may already be retired and
		// its equivalent grants checked from the retirement snapshot.
		if s.BaseEntitled(p, to) && ReachesSlotTarget(earlier, func(target string) bool { return s.BaseEntitled(p, target) }) {
			return false, nil
		}
	}
	return true, nil
}

// Key issuance and identity changes do not advance the configuration
// watermark. Check the same restrictions and memberships under the slot
// writer lock, without retaining IDs or recording key usage.
type slotScopeDigest [sha256.Size]byte

func slotScopeSnapshot(ctx context.Context, q rowsReader) (out slotScopeDigest, err error) {
	rows, err := q.QueryContext(ctx, `SELECT k.id,k.user_id,k.principal_kind,k.allowed_models_json,k.expires_at,
		p.principal_kind,p.provisioned,p.disabled_at,p.groups_json,c.claims_json
		FROM api_keys k LEFT JOIN principals p ON p.id=k.user_id
		LEFT JOIN oidc_group_claims c ON c.user_id=k.user_id
		WHERE `+modelScopedKeys+` ORDER BY k.id`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	h := sha256.New()
	enc := json.NewEncoder(h)
	hasScopedKeys := false
	for rows.Next() {
		var fields [10]sql.NullString
		args := make([]any, len(fields))
		for i := range fields {
			args[i] = &fields[i]
		}
		if err := rows.Scan(args...); err != nil {
			return out, err
		}
		if err := enc.Encode(fields); err != nil {
			return out, err
		}
		hasScopedKeys = true
	}
	if hasScopedKeys {
		h.Sum(out[:0])
	}
	return out, rows.Err()
}
