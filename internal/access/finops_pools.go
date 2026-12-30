package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/db"
)

// GroupSharedPool configures shared token budget ceilings for a group.
func isISO3Currency(code string) bool {
	return len(code) == 3 && strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
}

type GroupSharedPool struct {
	GroupID                 string    `json:"group_id"`
	Name                    string    `json:"name"`
	SharedPoolEnabled       bool      `json:"shared_pool_enabled"`
	SharedPoolDailyMicros   int64     `json:"shared_pool_daily_micros"`
	SharedPoolWeeklyMicros  int64     `json:"shared_pool_weekly_micros"`
	SharedPoolMonthlyMicros int64     `json:"shared_pool_monthly_micros"`
	SharedPoolCurrency      string    `json:"shared_pool_currency"`
	CreatedAt               time.Time `json:"created_at,omitzero"`
	UpdatedAt               time.Time `json:"updated_at,omitzero"`
	// Revision changes with every write. It is 0 while nothing is stored.
	Revision int64 `json:"revision"`
}

// sharedPoolRevision is the time of the last write in microseconds. Every write moves
// it forward, and it fits the exact integers of JSON clients.
func sharedPoolRevision(updated string) int64 {
	at, err := parseTimeFlexible(updated)
	if err != nil {
		return 0
	}
	return max(0, at.UnixMicro())
}

// Currency returns the stored three-letter ISO currency code, defaulting to USD.
func (g GroupSharedPool) Currency() string {
	c := strings.ToUpper(strings.TrimSpace(g.SharedPoolCurrency))
	if c == "" {
		return "USD"
	}
	return c
}

func (g GroupSharedPool) validate() error {
	if !config.IsExactOIDCGroup(strings.TrimSpace(g.GroupID)) {
		return errors.New("invalid group_id for shared pool")
	}
	if g.SharedPoolDailyMicros < 0 || g.SharedPoolWeeklyMicros < 0 || g.SharedPoolMonthlyMicros < 0 {
		return errors.New("shared pool budget limits must be >= 0")
	}
	if !isISO3Currency(g.Currency()) {
		return errors.New("shared pool currency must be a 3-letter ISO currency code")
	}
	return nil
}

// UpsertGroupSharedPool inserts or updates shared pool settings for a group.
func (s *SQLiteStore) UpsertGroupSharedPool(ctx context.Context, g GroupSharedPool) error {
	return s.SaveGroupSharedPool(ctx, g, nil)
}

// SaveGroupSharedPool is UpsertGroupSharedPool that refuses with ErrQuotaSettingsConflict
// when expected is set and is no longer the stored revision.
func (s *SQLiteStore) SaveGroupSharedPool(ctx context.Context, g GroupSharedPool, expected *int64) error {
	if s == nil {
		return ErrNoStore
	}
	g.GroupID = strings.TrimSpace(g.GroupID)
	g.SharedPoolCurrency = g.Currency()
	if err := g.validate(); err != nil {
		return err
	}
	if g.Name == "" {
		g.Name = g.GroupID
	}
	// The store lock covers the read and the write, on PostgreSQL too.
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var stored string
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT updated_at FROM groups WHERE id = ?`), g.GroupID).Scan(&stored)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		revision := sharedPoolRevision(stored)
		if expected != nil && *expected != revision {
			return ErrQuotaSettingsConflict
		}
		// A clock that went back must not repeat a revision.
		nowStr := formatTimeRFC3339Nano(time.UnixMicro(max(time.Now().UnixMicro(), revision+1)))
		if _, err := tx.ExecContext(ctx, s.rebind(`
			INSERT INTO groups (
				id, name, shared_pool_enabled, shared_pool_daily_micros,
				shared_pool_weekly_micros, shared_pool_monthly_micros, shared_pool_currency, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				shared_pool_enabled = excluded.shared_pool_enabled,
				shared_pool_daily_micros = excluded.shared_pool_daily_micros,
				shared_pool_weekly_micros = excluded.shared_pool_weekly_micros,
				shared_pool_monthly_micros = excluded.shared_pool_monthly_micros,
				shared_pool_currency = excluded.shared_pool_currency,
				updated_at = excluded.updated_at
		`), g.GroupID, g.Name, boolToInt(g.SharedPoolEnabled),
			g.SharedPoolDailyMicros, g.SharedPoolWeeklyMicros, g.SharedPoolMonthlyMicros, g.SharedPoolCurrency,
			nowStr, nowStr); err != nil {
			return err
		}
		return bumpConfigWatermarkTx(ctx, tx)
	})
}

// GetGroupSharedPool reads the shared pool record for groupID.
func (s *SQLiteStore) GetGroupSharedPool(ctx context.Context, groupID string) (GroupSharedPool, error) {
	if s == nil {
		return GroupSharedPool{}, ErrNoStore
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var out GroupSharedPool
	var enabled int
	var currency, created, updated string
	err := s.readDB().QueryRowContext(ctx, s.rebind(`
		SELECT id, name, shared_pool_enabled, shared_pool_daily_micros,
		       shared_pool_weekly_micros, shared_pool_monthly_micros, COALESCE(shared_pool_currency, 'USD'), created_at, updated_at
		FROM groups WHERE id = ?
	`), strings.TrimSpace(groupID)).Scan(
		&out.GroupID, &out.Name, &enabled,
		&out.SharedPoolDailyMicros, &out.SharedPoolWeeklyMicros, &out.SharedPoolMonthlyMicros,
		&currency, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return GroupSharedPool{}, ErrNotFound
	}
	if err != nil {
		return GroupSharedPool{}, err
	}
	out.SharedPoolEnabled = enabled != 0
	out.SharedPoolCurrency = currency
	out.CreatedAt, _ = parseTimeFlexible(created)
	out.UpdatedAt, _ = parseTimeFlexible(updated)
	out.Revision = sharedPoolRevision(updated)
	out.SharedPoolCurrency = out.Currency()
	return out, nil
}

// ListGroupSharedPools lists all persisted group shared pool configurations.
func (s *SQLiteStore) ListGroupSharedPools(ctx context.Context) ([]GroupSharedPool, error) {
	if s == nil {
		return nil, ErrNoStore
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT id, name, shared_pool_enabled, shared_pool_daily_micros,
		       shared_pool_weekly_micros, shared_pool_monthly_micros, COALESCE(shared_pool_currency, 'USD'), created_at, updated_at
		FROM groups ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GroupSharedPool
	for rows.Next() {
		var g GroupSharedPool
		var enabled int
		var currency, created, updated string
		if err := rows.Scan(&g.GroupID, &g.Name, &enabled, &g.SharedPoolDailyMicros, &g.SharedPoolWeeklyMicros, &g.SharedPoolMonthlyMicros, &currency, &created, &updated); err != nil {
			return nil, err
		}
		g.SharedPoolEnabled = enabled != 0
		g.SharedPoolCurrency = currency
		g.SharedPoolCurrency = g.Currency()
		g.CreatedAt, _ = parseTimeFlexible(created)
		g.UpdatedAt, _ = parseTimeFlexible(updated)
		g.Revision = sharedPoolRevision(updated)
		out = append(out, g)
	}
	return out, rows.Err()
}

// UpsertGroupSharedPool forwards group shared pool updates to the attached store.
func (s *Service) UpsertGroupSharedPool(ctx context.Context, g GroupSharedPool) error {
	st := s.SQLiteStore()
	if st == nil {
		return ErrNoStore
	}
	return st.UpsertGroupSharedPool(ctx, g)
}

// SaveGroupSharedPool forwards a group shared pool update that can expect a revision.
func (s *Service) SaveGroupSharedPool(ctx context.Context, g GroupSharedPool, expected *int64) error {
	st := s.SQLiteStore()
	if st == nil {
		return ErrNoStore
	}
	return st.SaveGroupSharedPool(ctx, g, expected)
}

// GetGroupSharedPool forwards group shared pool lookups to the attached store.
func (s *Service) GetGroupSharedPool(ctx context.Context, groupID string) (GroupSharedPool, error) {
	st := s.SQLiteStore()
	if st == nil {
		return GroupSharedPool{}, ErrNoStore
	}
	return st.GetGroupSharedPool(ctx, groupID)
}

// ListGroupSharedPools lists all persisted group shared pool configurations.
func (s *Service) ListGroupSharedPools(ctx context.Context) ([]GroupSharedPool, error) {
	st := s.SQLiteStore()
	if st == nil {
		return nil, ErrNoStore
	}
	return st.ListGroupSharedPools(ctx)
}

// HasPersistedGroup 检查指定的组织分组是否存在于持久化 groups 表中。
func (s *SQLiteStore) HasPersistedGroup(ctx context.Context, groupID string) (bool, error) {
	if s == nil {
		return false, nil
	}
	trimmed := strings.TrimSpace(groupID)
	if trimmed == "" {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var exists bool
	err := s.readDB().QueryRowContext(ctx, s.rebind(`SELECT EXISTS(SELECT 1 FROM groups WHERE id = ?)`), trimmed).Scan(&exists)
	return exists, err
}

// HasPersistedGroupTx 在给定写事务内检查组织分组是否存在于 groups 表，避免 SQLite 单连接死锁。
func (s *SQLiteStore) HasPersistedGroupTx(ctx context.Context, tx *sql.Tx, groupID string) (bool, error) {
	if s == nil || tx == nil {
		return false, nil
	}
	trimmed := strings.TrimSpace(groupID)
	if trimmed == "" {
		return false, nil
	}
	var exists bool
	err := tx.QueryRowContext(ctx, s.rebind(`SELECT EXISTS(SELECT 1 FROM groups WHERE id = ?)`), trimmed).Scan(&exists)
	return exists, err
}

// IsKnownGroup 判断分组是否在静态配置或持久化 groups 表中已登记。
func (s *Service) IsKnownGroup(group string) bool {
	if _, ok := s.cfg.Groups[group]; ok {
		return true
	}
	st := s.SQLiteStore()
	if st == nil {
		return false
	}
	ok, err := st.HasPersistedGroup(context.Background(), group)
	return err == nil && ok
}

// IsKnownGroupTx 在给定写事务内判断分组是否在静态配置或持久化 groups 表中已登记。
func (s *Service) IsKnownGroupTx(ctx context.Context, tx *sql.Tx, group string) (bool, error) {
	return s.isKnownGroupTx(ctx, nil, tx, group)
}

func (s *Service) isKnownGroupTx(ctx context.Context, st *SQLiteStore, tx *sql.Tx, group string) (bool, error) {
	if _, ok := s.cfg.Groups[group]; ok {
		return true, nil
	}
	if st == nil {
		st = s.SQLiteStore()
	}
	return st.HasPersistedGroupTx(ctx, tx, group)
}

var ErrInvalidBillingGroup = errors.New("invalid billing group")

// BillingGroup is a principal's explicit assignment and its write revision.
type BillingGroup struct {
	GroupID  string `json:"primary_billing_group_id"`
	Revision string `json:"revision"`
}

// PrimaryBilling reads the assignment of exactly userID. The ID is not
// trimmed: "bob" and "bob " are two callers and must not share one.
func (s *Service) PrimaryBilling(ctx context.Context, userID string) (BillingGroup, error) {
	st := s.SQLiteStore()
	if st == nil {
		return BillingGroup{}, ErrNoStore
	}
	var out BillingGroup
	err := st.readDB().QueryRowContext(ctx, st.rebind(`
		SELECT primary_billing_group_id, updated_at FROM principals WHERE id = ?
	`), userID).Scan(&out.GroupID, &out.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		if _, ok := s.cfg.Users[userID]; ok {
			return out, nil
		}
		err = ErrNotFound
	}
	return out, err
}

func (s *Service) GetPrimaryBillingGroup(ctx context.Context, userID string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := s.PrimaryBilling(ctx, userID)
	return out.GroupID, err
}

func (s *Service) SetPrimaryBillingGroup(ctx context.Context, userID, groupID string) error {
	current, err := s.PrimaryBilling(ctx, userID)
	if err != nil {
		return err
	}
	_, err = s.SavePrimaryBilling(ctx, userID, BillingGroup{GroupID: groupID, Revision: current.Revision}, AuditEvent{Actor: "system"})
	return err
}

func (s *Service) SavePrimaryBilling(ctx context.Context, userID string, next BillingGroup, ev AuditEvent) (BillingGroup, error) {
	st := s.SQLiteStore()
	if st == nil {
		return BillingGroup{}, ErrNoStore
	}
	next.GroupID = strings.TrimSpace(next.GroupID)
	out := BillingGroup{GroupID: next.GroupID}
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if next.GroupID != "" {
			known, err := s.isKnownGroupTx(ctx, st, tx, next.GroupID)
			if err != nil {
				return err
			}
			if !config.IsExactOIDCGroup(next.GroupID) || !known {
				return ErrInvalidBillingGroup
			}
		}
		var before BillingGroup
		var kind, name string
		err := tx.QueryRowContext(ctx, st.rebind(`SELECT primary_billing_group_id, updated_at, principal_kind, name FROM principals WHERE id = ?`), userID).Scan(&before.GroupID, &before.Revision, &kind, &name)
		now := time.Now()
		if previous, parseErr := parseTimeFlexible(before.Revision); parseErr == nil && !now.After(previous) {
			now = previous.Add(time.Nanosecond)
		}
		out.Revision = formatTimeRFC3339Nano(now)
		switch {
		case err == nil:
			if next.Revision != before.Revision {
				return ErrQuotaSettingsConflict
			}
			_, err = tx.ExecContext(ctx, st.rebind(`UPDATE principals SET primary_billing_group_id = ?, updated_at = ? WHERE id = ?`), out.GroupID, out.Revision, userID)
		case errors.Is(err, sql.ErrNoRows):
			cfgUser, ok := s.cfg.Users[userID]
			if !ok {
				return ErrNotFound
			}
			if next.Revision != "" {
				return ErrQuotaSettingsConflict
			}
			kind, name = "human", cfgUser.Name
			// Store the assignment without taking over the config user's lifecycle.
			if _, err := tx.ExecContext(ctx, st.rebind(`
				INSERT INTO principals (
					id, name, email, groups_json, source, provisioned,
					principal_kind, primary_billing_group_id, created_at, updated_at
				) VALUES (?, ?, ?, '[]', 'config', 0, 'human', ?, ?, ?)
			`), userID, cfgUser.Name, cfgUser.Email, out.GroupID, out.Revision, out.Revision); err != nil {
				return err
			}
			err = nil
		}
		if err != nil {
			return err
		}
		targetKind := "person"
		if kind == PrincipalKindService {
			targetKind = "service_account"
		}
		var changes AuditChanges
		changes.Add("", "primary_billing_group_id", before.GroupID, out.GroupID)
		ev.Action, ev.TargetKind, ev.TargetID, ev.TargetName = "billing_group.update", targetKind, userID, name
		ev.Changes, ev.ChangedFields = changes.List, changes.Fields()
		_, err = st.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	return out, err
}

// GroupMembers lists the human principals stored in groupID.
func (s *Service) GroupMembers(ctx context.Context, groupID string) ([]string, error) {
	st := s.SQLiteStore()
	if st == nil {
		return nil, ErrNoStore
	}
	rows, err := st.db.QueryContext(ctx, `SELECT id, groups_json FROM principals WHERE principal_kind <> ? ORDER BY id`, PrincipalKindService)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []string
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var groups []string
		if json.Unmarshal([]byte(raw), &groups) == nil && slices.Contains(groups, groupID) {
			members = append(members, id)
		}
	}
	return members, rows.Err()
}

// SetGroupMembersBatch atomically sets the exact human membership list for groupID.
// Existing human members in userIDs gain groupID; existing human members omitted from
// userIDs lose groupID; new userIDs are provisioned as human principals in groupID.
func (s *Service) SetGroupMembersBatch(ctx context.Context, groupID string, userIDs []string) error {
	for _, u := range userIDs {
		if u == "" || strings.TrimSpace(u) != u {
			return errors.New("user_id in batch cannot be empty or have surrounding whitespace")
		}
	}
	st := s.activeStore()
	if st == nil {
		return ErrNoStore
	}
	if ctx == nil {
		ctx = context.Background()
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	resolved, err := s.memberships(ctx, st.sql.db)
	if err != nil {
		return err
	}
	userIDs, err = manualMembers(resolved, strings.TrimSpace(groupID), userIDs)
	if err != nil {
		return err
	}
	return st.sql.setGroupMembersBatchInternal(ctx, groupID, userIDs, s.cfg, func(tx *sql.Tx, id string) error {
		known, err := s.isKnownGroupTx(ctx, st.sql, tx, id)
		if err != nil {
			return ErrStoreUnreadable
		}
		if !known {
			return ErrUnknownGroup
		}
		return nil
	})
}

// manualMembers turns a complete member list into the part the console owns.
// Writing a synced member down would keep them after the identity provider
// removes them, and leaving one out cannot remove them.
func manualMembers(resolved map[string]membership, groupID string, userIDs []string) ([]string, error) {
	want := make(map[string]bool, len(userIDs))
	for _, id := range userIDs {
		want[id] = true
	}
	for id, m := range resolved {
		if slices.Contains(m.synced, groupID) && !want[id] {
			return nil, fmt.Errorf("%w: %s", ErrSignInMembership, id)
		}
	}
	return slices.DeleteFunc(slices.Clone(userIDs), func(id string) bool {
		m := resolved[id]
		return slices.Contains(m.synced, groupID) && !slices.Contains(m.manual, groupID)
	}), nil
}

// SetGroupMembersBatch atomically updates groupID membership directly on the SQLite/Postgres store.
func (s *SQLiteStore) SetGroupMembersBatch(ctx context.Context, groupID string, userIDs []string) error {
	if s == nil {
		return ErrNoStore
	}
	return s.setGroupMembersBatchInternal(ctx, groupID, userIDs, nil, nil)
}

func (s *SQLiteStore) setGroupMembersBatchInternal(
	ctx context.Context,
	groupID string,
	userIDs []string,
	cfg *config.Config,
	checkGroup func(*sql.Tx, string) error,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	groupID = strings.TrimSpace(groupID)
	if !config.IsExactOIDCGroup(groupID) {
		return errors.New("invalid group_id for batch membership update")
	}

	normalized := make([]string, 0, len(userIDs))
	wantSet := make(map[string]bool, len(userIDs))
	for _, u := range userIDs {
		if u == "" || strings.TrimSpace(u) != u {
			return errors.New("user_id in batch cannot be empty or have surrounding whitespace")
		}
		if !wantSet[u] {
			wantSet[u] = true
			normalized = append(normalized, u)
		}
	}
	slices.Sort(normalized)

	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if s.Dialect().SupportsAdvisoryLock() {
			if err := db.WithAdvisoryXactLocks(ctx, s.Dialect(), tx, []db.LockKey{
				{Namespace: "group_members", Resource: groupID},
			}, func(context.Context) error { return nil }); err != nil {
				return err
			}
		}

		// The service can resolve both configured and persisted groups. Check
		// inside this write transaction before provisioning any new people.
		if checkGroup != nil {
			if err := checkGroup(tx, groupID); err != nil {
				return err
			}
		}

		type existingPrincipal struct {
			id          string
			kind        string
			groups      []string
			provisioned int
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, principal_kind, groups_json, provisioned
			FROM principals
		`)
		if err != nil {
			return err
		}
		byID := make(map[string]existingPrincipal)
		for rows.Next() {
			var p existingPrincipal
			var groupsRaw string
			if err := rows.Scan(&p.id, &p.kind, &groupsRaw, &p.provisioned); err != nil {
				rows.Close()
				return err
			}
			_ = json.Unmarshal([]byte(groupsRaw), &p.groups)
			byID[p.id] = p
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, u := range normalized {
			if p, ok := byID[u]; ok && p.kind == PrincipalKindService {
				return fmt.Errorf("cannot add service principal %q to human group %q", u, groupID)
			}
		}

		// 1. Update existing human principals (adding or removing groupID).
		for id, p := range byID {
			if p.kind == PrincipalKindService {
				continue
			}
			shouldHave := wantSet[id]
			if p.provisioned == 0 && cfg != nil {
				if cu, ok := cfg.Users[id]; ok {
					// A billing placeholder only takes over config membership when provisioned.
					if !shouldHave {
						continue
					}
					p.groups = cu.Groups
				}
			}
			hasGroup := slices.Contains(p.groups, groupID)
			if hasGroup == shouldHave && (!shouldHave || p.provisioned == 1) {
				continue
			}
			nextGroups := make([]string, 0, len(p.groups)+1)
			for _, g := range p.groups {
				if g == groupID && !shouldHave {
					continue
				}
				if !slices.Contains(nextGroups, g) {
					nextGroups = append(nextGroups, g)
				}
			}
			if shouldHave && !slices.Contains(nextGroups, groupID) {
				nextGroups = append(nextGroups, groupID)
			}
			encoded, err := json.Marshal(nextGroups)
			if err != nil {
				return err
			}
			nextProv := p.provisioned
			if shouldHave {
				nextProv = 1
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`
				UPDATE principals
				SET groups_json = ?, provisioned = ?, updated_at = ?
				WHERE id = ?
			`), string(encoded), nextProv, nowStr, id); err != nil {
				return err
			}
		}

		// 2. Provision any userIDs not yet present in principals (including config-defined users).
		for _, u := range normalized {
			if _, exists := byID[u]; exists {
				continue
			}
			var uName, uEmail string
			var baseGroups []string
			source := "sign-in"
			if cfg != nil {
				if cu, ok := cfg.Users[u]; ok {
					uName = cu.Name
					uEmail = cu.Email
					baseGroups = append(baseGroups, cu.Groups...)
					source = "config"
				}
			}
			if !slices.Contains(baseGroups, groupID) {
				baseGroups = append(baseGroups, groupID)
			}
			encoded, err := json.Marshal(baseGroups)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`
				INSERT INTO principals (
					id, name, email, groups_json, source, provisioned,
					principal_kind, primary_billing_group_id, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, 1, 'human', '', ?, ?)
			`), u, uName, uEmail, string(encoded), source, nowStr, nowStr); err != nil {
				return err
			}
		}

		return nil
	})
}
