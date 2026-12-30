package access

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/db"
)

// StoredKey is a self-service gateway key. Only its hash is kept.
type StoredKey struct {
	ID                string     `json:"id"`
	User              string     `json:"user"`
	Name              string     `json:"name"`
	Prefix            string     `json:"prefix"`
	Hash              string     `json:"-"`
	Created           time.Time  `json:"created"`
	LastUse           time.Time  `json:"last_used,omitzero"`
	LastClient        string     `json:"last_client,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	AllowedModels     []string   `json:"allowed_models,omitempty"`
	SubBudgetMicros   *int64     `json:"sub_budget_micros,omitempty"`
	SubBudgetCurrency string     `json:"sub_budget_currency,omitempty"`
	IPAllowlistCIDR   string     `json:"ip_allowlist_cidr,omitempty"`
	LastUsedIP        string     `json:"last_used_ip,omitempty"`
	LastUsedUA        string     `json:"last_used_ua,omitempty"`
	// LimitsUnreadable means that the saved limits are damaged. No limit is set
	// here then, and every request with the key is refused.
	LimitsUnreadable bool `json:"limits_unreadable,omitempty"`
	kind             string
}

// Pin is the approved fingerprint of an upstream MCP tool (name, description,
// input schema). When the upstream changes it, the tool is hidden until an
// admin approves the new version.
type Pin struct {
	Hash        string    `json:"hash"`
	Desc        string    `json:"description"`
	Pending     string    `json:"pending,omitempty"`
	PendingDesc string    `json:"pending_description,omitempty"`
	PendingAt   time.Time `json:"pending_at,omitempty"`
	Pinned      time.Time `json:"pinned"`
}

// store persists self-service keys, provisioned users, pins, grants, and policies in SQLite WAL.
type store struct {
	mu  sync.Mutex
	sql *SQLiteStore
}

func openStore(path string, upgrade UpgradeOptions) (*store, error) {
	trimmed := strings.TrimSpace(path)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		pgStore, err := openPostgresStore(context.Background(), trimmed, db.PGPoolConfig{}, upgrade.ProgramVersion)
		if err != nil {
			return nil, err
		}
		return &store{sql: pgStore}, nil
	}
	if strings.HasPrefix(lower, "sqlite://") {
		parsed, err := db.ParseDatabaseURL(trimmed)
		if err != nil {
			return nil, err
		}
		path = parsed.SQLitePath()
	}
	var dataDir, dbPath string
	if path != "" {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return nil, errors.New("state path is a directory")
		}
		dataDir = filepath.Dir(path)
		if isSQLiteFilePath(path) {
			dbPath = path
		} else {
			dbPath = filepath.Join(dataDir, "tollarch.db")
		}
	}
	sqlStore, err := openSQLiteDB(dataDir, dbPath, upgrade)
	if err != nil {
		return nil, err
	}
	return &store{sql: sqlStore}, nil
}

func (s *store) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sql == nil {
		return nil
	}
	// Keep s.sql non-nil so concurrent activeStore() readers hit SQLiteStore.closed errors rather than nil-pointer panics.
	return s.sql.Close()
}

func isSQLiteFilePath(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	return ext == ".db" || ext == ".sqlite" || ext == ".sqlite3"
}

func hashKey(k string) string {
	h := sha256.Sum256([]byte(k))
	return hex.EncodeToString(h[:])
}

func (s *Service) activeStore() *store {
	s.mu.RLock()
	st := s.store
	s.mu.RUnlock()
	return st
}

// UseStore enables self-service keys and user provisioning backed by SQLite at path.
func (s *Service) UseStore(path string, options ...UpgradeOptions) error {
	var upgrade UpgradeOptions
	if len(options) > 0 {
		upgrade = options[0]
	}
	s.mu.Lock()
	if s.store != nil {
		_ = s.store.close()
		s.store = nil
	}
	st, err := openStore(path, upgrade)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.store = st
	s.mu.Unlock()
	return nil
}

// Close closes the underlying SQLite store and releases any exclusive directory lock.
func (s *Service) Close() error {
	s.mu.Lock()
	st := s.store
	s.store = nil
	s.mu.Unlock()
	if st != nil {
		return st.close()
	}
	return nil
}

// Store returns the active Store implementation, or nil when no store is attached.
func (s *Service) Store() Store {
	st := s.activeStore()
	if st == nil {
		return nil
	}
	return st.sql
}

// SQLiteStore returns the underlying *SQLiteStore, or nil when no store is attached.
func (s *Service) SQLiteStore() *SQLiteStore {
	st := s.activeStore()
	if st == nil {
		return nil
	}
	return st.sql
}

// EnsureUser adds a person seen for the first time with the given groups.
// It returns false when the person is unknown and no default groups exist.
func (s *Service) EnsureUser(user, name, email string, defaultGroups []string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.cfg.Users[user]; ok {
		return true, nil
	}
	st := s.store
	if st == nil {
		return false, nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()

	var kind string
	var provisioned bool
	err := st.sql.db.QueryRow(st.sql.rebind(`SELECT principal_kind, provisioned FROM principals WHERE id = ?`), user).Scan(&kind, &provisioned)
	if err == nil && (kind == PrincipalKindService || provisioned) {
		return kind != PrincipalKindService, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if len(defaultGroups) == 0 {
		return false, nil
	}
	groupsJSON, err := json.Marshal(defaultGroups)
	if err != nil {
		return false, err
	}
	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	ctx := context.Background()
	err = st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, st.sql.rebind(`
			INSERT INTO principals (
				id, name, email, groups_json, source, provisioned,
				principal_kind, team_id, run_id, created_at, updated_at
			) VALUES (?, ?, ?, ?, 'sign-in', 1, 'human', NULL, NULL, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				email = excluded.email,
				groups_json = excluded.groups_json,
				source = 'sign-in',
				provisioned = 1,
				updated_at = excluded.updated_at
		`), user, name, email, string(groupsJSON), nowStr, nowStr); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) user(name string) (u config.User, known bool, err error) {
	cfgUser, inCfg := s.cfg.Users[name]
	st := s.activeStore()
	if st != nil {
		var uName, uEmail, groupsRaw string
		err := st.sql.readDB().QueryRow(st.sql.rebind(`SELECT name, email, groups_json FROM principals WHERE id = ? AND provisioned = 1 AND principal_kind != 'service'`), name).Scan(&uName, &uEmail, &groupsRaw)
		if err == nil {
			var groups []string
			if err := json.Unmarshal([]byte(groupsRaw), &groups); err != nil {
				return config.User{}, false, unreadable("groups of an account", err)
			}
			if inCfg {
				if uName == "" {
					uName = cfgUser.Name
				}
				if uEmail == "" {
					uEmail = cfgUser.Email
				}
			}
			return config.User{Name: uName, Email: uEmail, Groups: groups}, true, nil
		}
		// The saved groups replace those of the configuration file, which may allow more.
		if !errors.Is(err, sql.ErrNoRows) {
			return config.User{}, false, unreadable("account", err)
		}
	}
	return cfgUser, inCfg, nil
}

// ErrKeysDisabled indicates that the service has no state store for issuing keys.
var ErrKeysDisabled = errors.New("self-service keys are disabled (no state file)")

// CreateKey issues a new tla_ CRC32 key for a user. The plaintext is returned once.
// by says who asked, as in recordKeyTx.
func (s *Service) CreateKey(user, name string, by ...AuditEvent) (string, StoredKey, error) {
	st := s.activeStore()
	if st == nil {
		return "", StoredKey{}, ErrKeysDisabled
	}
	plain, prefix, err := GeneratePersonalKey()
	if err != nil {
		return "", StoredKey{}, err
	}
	now := time.Now().UTC()
	k := StoredKey{
		ID:      newID(),
		User:    user,
		Name:    name,
		Prefix:  prefix,
		Hash:    hashKey(plain),
		Created: now,
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	ctx := context.Background()
	err = st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		if err := st.createPersonalKeyTx(ctx, tx, k); err != nil {
			return err
		}
		return s.recordKeyTx(ctx, tx, k, "person.key.create", "key_created", by)
	})
	if err != nil {
		return "", StoredKey{}, err
	}
	return plain, k, nil
}

// recordKeyTx writes the audit record of a personal key that was created or
// revoked. by holds the request, the actor and the way of signing in; without it
// the record names the owner of the key.
func (s *Service) recordKeyTx(ctx context.Context, tx *sql.Tx, k StoredKey, action, field string, by []AuditEvent) error {
	event := AuditEvent{Actor: k.User, AuthMethod: "internal"}
	if len(by) > 0 {
		event = by[0]
	}
	store := s.SQLiteStore()
	name, err := s.principalNameTx(ctx, tx, store.rebind, k.User)
	if err != nil {
		return err
	}
	event.Action, event.TargetKind, event.TargetID, event.TargetName = action, "person", k.User, name
	event.ChangedFields, event.Summary = []string{"keys"}, "key_id="+k.ID
	if label := SafeKeyLabel(k.Name, k.Prefix); label != "" {
		event.Changes = []AuditChange{{Field: field, To: label}}
	}
	_, err = store.InsertAuditEventTx(ctx, tx, event)
	return err
}

func (s *store) createPersonalKeyTx(ctx context.Context, tx *sql.Tx, k StoredKey) error {
	if err := humanEnabledTx(ctx, tx, k.User); err != nil {
		return err
	}
	if err := insertAPIKeyDialectTx(ctx, s.sql.Dialect(), tx, k, "human", formatTimeRFC3339Nano(k.Created)); err != nil {
		return err
	}
	return nil
}

// humanEnabledTx 拒绝服务账号和已停用的成员。
func humanEnabledTx(ctx context.Context, tx *sql.Tx, user string) error {
	var disabled sql.NullString
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT disabled_at, principal_kind FROM principals WHERE id = ?`, user).Scan(&disabled, &kind)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if kind == PrincipalKindService || (disabled.Valid && disabled.String != "") {
		return ErrUnauthenticated
	}
	return nil
}

func insertAPIKeyTx(ctx context.Context, tx *sql.Tx, k StoredKey, kind, createdAt string) error {
	return insertAPIKeyDialectTx(ctx, db.DialectSQLite, tx, k, kind, createdAt)
}

func insertAPIKeyDialectTx(ctx context.Context, d db.Dialect, tx *sql.Tx, k StoredKey, kind, createdAt string) error {
	_, err := tx.ExecContext(ctx, db.Rebind(d, `
		INSERT INTO api_keys (
			id, user_id, name, prefix, key_hash, crc32_valid,
			scopes_json, principal_kind, team_id, created_at
		) VALUES (?, ?, ?, ?, ?, 1, '[]', ?, NULL, ?)
	`), k.ID, k.User, k.Name, k.Prefix, k.Hash, kind, createdAt)
	return err
}

// recordedPersonalKey reads only the restrictions of a currently active
// personal key. Advice must never treat unknown restrictions as permission to
// use every model.
func (s *Service) recordedPersonalKey(user, id string) (StoredKey, bool) {
	k, err := s.recordedActiveKey(context.Background(), user, id, "human")
	return k, err == nil
}

func (s *Service) recordedActiveKey(ctx context.Context, user, id, kind string) (StoredKey, error) {
	st := s.activeStore()
	if st == nil {
		return StoredKey{}, ErrNoStore
	}
	k := StoredKey{ID: id, User: user}
	var limits savedKeyLimits
	err := st.sql.readDB().QueryRowContext(ctx, st.sql.rebind(`
		SELECT `+savedKeyLimitColumns+`
		FROM api_keys
		WHERE id = ? AND user_id = ? AND principal_kind = ? AND revoked_at IS NULL
	`), id, user, kind).Scan(limits.dest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return StoredKey{}, ErrUnauthenticated
	}
	if err != nil || k.setLimits(limits) != nil {
		return StoredKey{}, ErrStoreUnreadable
	}
	if k.IsExpired(time.Now()) {
		return StoredKey{}, ErrUnauthenticated
	}
	return k, nil
}

// RecordedServiceKeyPrincipal rechecks a service account for inspection only.
// Neither the secret nor the key's human-readable name is needed for that.
func (s *Service) RecordedServiceKeyPrincipal(ctx context.Context, user, id, clientIP string) (*Principal, error) {
	k, err := s.recordedActiveKey(ctx, user, id, PrincipalKindService)
	if err != nil {
		return nil, err
	}
	if !k.AllowsIP(clientIP) {
		return nil, ErrUnauthenticated
	}
	p, err := s.servicePrincipal(k)
	if err != nil {
		return nil, err
	}
	attachStoredKeyScope(p, k)
	return p, nil
}

// CountKeys counts the keys of people and service accounts that are not revoked.
func (s *Service) CountKeys(ctx context.Context) (n int, err error) {
	st := s.activeStore()
	if st == nil {
		return 0, ErrNoStore
	}
	err = st.sql.readDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM api_keys WHERE revoked_at IS NULL`).Scan(&n)
	return n, err
}

// ListKeys returns a user's active self-service keys.
func (s *Service) ListKeys(user string) []StoredKey {
	st := s.activeStore()
	if st == nil {
		return nil
	}
	rows, err := st.sql.readDB().Query(st.sql.rebind(`
		SELECT k.id, k.user_id, k.name, k.prefix, k.created_at, k.last_used_at, COALESCE(c.last_client, ''),
		       COALESCE(k.last_used_ip, ''), COALESCE(k.last_used_ua, ''), `+savedKeyLimitColumns+`
		FROM api_keys k
		LEFT JOIN api_key_clients c ON c.key_id = k.id
		WHERE k.user_id = ? AND k.revoked_at IS NULL AND k.principal_kind != 'service'
		ORDER BY k.created_at DESC
	`), user)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []StoredKey
	for rows.Next() {
		var k StoredKey
		var createdRaw string
		var lastRaw sql.NullString
		var limits savedKeyLimits
		if err := rows.Scan(append([]any{
			&k.ID, &k.User, &k.Name, &k.Prefix, &createdRaw, &lastRaw, &k.LastClient, &k.LastUsedIP, &k.LastUsedUA,
		}, limits.dest()...)...); err != nil {
			return nil
		}
		k.Created, _ = parseTimeFlexible(createdRaw)
		if t, _ := parseNullTime(lastRaw); t != nil {
			k.LastUse = *t
		}
		k.LimitsUnreadable = k.setLimits(limits) != nil
		out = append(out, k)
	}
	return out
}

// ReplacePersonalKey rotates only the secret. Both versions resolve through
// the same key row, so spending, reservations and current policy stay shared.
// The displayed prefix is the version the caller saw when confirming.
func (s *Service) ReplacePersonalKey(ctx context.Context, user, id, expectedPrefix string, graceHours int, event AuditEvent) (string, error) {
	st := s.activeStore()
	if st == nil {
		return "", ErrNoStore
	}
	if graceHours < 0 || graceHours > 24 || expectedPrefix == "" {
		return "", ErrNotFound
	}
	plain, prefix, err := GeneratePersonalKey()
	if err != nil {
		return "", err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	err = st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		if err := humanEnabledTx(ctx, tx, user); err != nil {
			return err
		}
		var hash, keyName string
		var raw sql.NullString
		err := tx.QueryRowContext(ctx, st.sql.rebind(`SELECT key_hash, expires_at, COALESCE(name, '') FROM api_keys
   WHERE id=? AND user_id=? AND prefix=? AND revoked_at IS NULL AND principal_kind='human'`), id, user, expectedPrefix).Scan(&hash, &raw, &keyName)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		expires, err := parseNullTime(raw)
		if err != nil || expires != nil && !expires.After(now) {
			return ErrNotFound
		}
		if prefix == expectedPrefix {
			return ErrNotFound
		}
		result, err := tx.ExecContext(ctx, st.sql.rebind(`UPDATE api_keys SET key_hash=?,prefix=?
   WHERE id=? AND key_hash=? AND revoked_at IS NULL`), hashKey(plain), prefix, id, hash)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrNotFound
		}
		// Never extend a grace period by rotating a second time.
		if _, err := tx.ExecContext(ctx, st.sql.rebind("DELETE FROM api_key_grace WHERE key_id=?"), id); err != nil {
			return err
		}
		personName, err := s.principalNameTx(ctx, tx, st.sql.rebind, user)
		if err != nil {
			return err
		}
		event.Action = "person.key.revoke"
		event.TargetKind, event.TargetID, event.TargetName = "person", user, personName
		event.ChangedFields = []string{"keys"}
		event.Summary = "key_id=" + id
		oldLabel := SafeKeyLabel(keyName, expectedPrefix)
		newLabel := SafeKeyLabel(keyName, prefix)
		if oldLabel != "" {
			event.Changes = []AuditChange{{Field: "key_revoked", To: oldLabel}}
		}
		if graceHours > 0 {
			until := now.Add(time.Duration(graceHours) * time.Hour)
			if expires != nil && expires.Before(until) {
				until = *expires
			}
			if _, err := tx.ExecContext(ctx, st.sql.rebind(`INSERT INTO api_key_grace(key_id,key_hash,until_ms) VALUES(?,?,?)`), id, hash, until.UnixMilli()); err != nil {
				return err
			}
			event.Action = "person.key.schedule_revoke"
			event.Summary += " until=" + formatTimeRFC3339Nano(until)
			event.Changes = append(event.Changes, AuditChange{Field: "until", To: formatTimeRFC3339Nano(until)})
		}
		if _, err := st.sql.InsertAuditEventTx(ctx, tx, event); err != nil {
			return err
		}
		event.Action, event.Summary = "person.key.create", "key_id="+id
		event.Changes = nil
		if newLabel != "" {
			event.Changes = []AuditChange{{Field: "key_created", To: newLabel}}
		}
		_, err = st.sql.InsertAuditEventTx(ctx, tx, event)
		return err
	})
	if err != nil {
		return "", err
	}
	return plain, nil
}

// RevokeKey marks one of a user's keys as revoked. by says who asked, as in recordKeyTx.
func (s *Service) RevokeKey(user, id string, by ...AuditEvent) (bool, error) {
	st := s.activeStore()
	if st == nil {
		return false, nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	ctx := context.Background()
	revoked := false
	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		k := StoredKey{ID: id, User: user}
		err := tx.QueryRowContext(ctx, st.sql.rebind(`
			UPDATE api_keys
			SET revoked_at = ?
			WHERE id = ? AND user_id = ? AND revoked_at IS NULL AND principal_kind != 'service'
			RETURNING COALESCE(name, ''), COALESCE(prefix, '')
		`), nowStr, id, user).Scan(&k.Name, &k.Prefix)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		revoked = true
		return s.recordKeyTx(ctx, tx, k, "person.key.revoke", "key_revoked", by)
	})
	if err != nil {
		return false, err
	}
	return revoked, nil
}

type joinedPrincipalRow struct {
	found             bool
	name              string
	email             string
	groupsRaw         string
	provisioned       int
	kind              string
	disabled          sql.NullString
	billingGroup      string
	billingLoaded     bool
	oidcChecked       bool
	oidcClaimsRaw     sql.NullString
	capChecked        bool
	capGroupPolicyRaw sql.NullString
	capExactGrant     bool
}

func (s *Service) oidcGroupsEnabled() bool {
	return s.cfg.OIDC != nil && s.cfg.OIDC.GroupsClaim != ""
}

func (s *Service) loadStoredKeyAndPrincipal(key string, includeBillingGroup bool, capability string) (StoredKey, joinedPrincipalRow, error) {
	st := s.activeStore()
	if st == nil {
		return StoredKey{}, joinedPrincipalRow{}, ErrUnauthenticated
	}
	h := hashKey(key)
	now := time.Now().UTC()
	sk, row, err := s.queryStoredKeyAndPrincipal(st, h, now, includeBillingGroup, capability)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && includeBillingGroup {
		// Retry without primary_billing_group_id so a billing-group-only schema
		// fault does not turn authentication into ErrStoreUnreadable; the caller
		// falls back to GetPrimaryBillingGroup and fails metered POSTs with 503.
		sk, row, err = s.queryStoredKeyAndPrincipal(st, h, now, false, capability)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return StoredKey{}, joinedPrincipalRow{}, ErrUnauthenticated
	}
	if err != nil {
		return StoredKey{}, joinedPrincipalRow{}, unreadable("key", err)
	}
	if sk.revoked {
		return StoredKey{}, joinedPrincipalRow{}, ErrUnauthenticated
	}
	if err := sk.setLimits(sk.savedLimits); err != nil {
		return StoredKey{}, joinedPrincipalRow{}, unreadable("limits of key "+sk.ID, err)
	}
	if sk.IsExpired(now) {
		return StoredKey{}, joinedPrincipalRow{}, ErrUnauthenticated
	}
	return sk.StoredKey, row, nil
}

type storedKeyScan struct {
	StoredKey
	revoked     bool
	savedLimits savedKeyLimits
}

func (s *Service) queryStoredKeyAndPrincipal(st *store, h string, now time.Time, includeBillingGroup bool, capability string) (storedKeyScan, joinedPrincipalRow, error) {
	needOIDC := s.oidcGroupsEnabled()
	needCap := capability != ""

	var (
		out        storedKeyScan
		row        joinedPrincipalRow
		createdRaw string
		lastRaw    sql.NullString
		revokedRaw sql.NullString
		pID        sql.NullString
		cgCap      sql.NullString
	)

	selectCols := []string{
		`k.id, k.user_id, k.name, k.prefix, k.key_hash, k.created_at, k.last_used_at, k.revoked_at, k.principal_kind`,
		savedKeyLimitColumnsAliased,
		`p.id, COALESCE(p.name, ''), COALESCE(p.email, ''), COALESCE(p.groups_json, ''), COALESCE(p.provisioned, 0), COALESCE(p.principal_kind, ''), p.disabled_at`,
	}
	dest := append([]any{
		&out.ID, &out.User, &out.Name, &out.Prefix, &out.Hash, &createdRaw, &lastRaw, &revokedRaw, &out.kind,
	}, out.savedLimits.dest()...)
	dest = append(dest, &pID, &row.name, &row.email, &row.groupsRaw, &row.provisioned, &row.kind, &row.disabled)

	joins := []string{`LEFT JOIN principals p ON p.id = k.user_id`}
	var args []any

	if includeBillingGroup {
		selectCols = append(selectCols, `COALESCE(p.primary_billing_group_id, '')`)
		dest = append(dest, &row.billingGroup)
	}
	if needOIDC {
		selectCols = append(selectCols, `oc.claims_json`)
		dest = append(dest, &row.oidcClaimsRaw)
		joins = append(joins, `LEFT JOIN oidc_group_claims oc ON oc.user_id = k.user_id AND k.principal_kind != 'service'`)
	}
	if needCap {
		selectCols = append(selectCols, `mgp.groups_json, cg.capability`)
		dest = append(dest, &row.capGroupPolicyRaw, &cgCap)
		joins = append(joins, `LEFT JOIN model_group_policies mgp ON mgp.capability = ?`)
		joins = append(joins, `LEFT JOIN capability_grants cg ON cg.user_id = k.user_id AND cg.capability = ? AND k.principal_kind != 'service'`)
		args = append(args, capability, capability)
	}

	args = append(args, h, h, now.UnixMilli())
	query := `SELECT ` + strings.Join(selectCols, `, `) +
		` FROM api_keys k ` + strings.Join(joins, ` `) +
		` WHERE k.key_hash = ? OR k.id = (SELECT key_id FROM api_key_grace WHERE key_hash = ? AND until_ms > ?)`

	if err := st.sql.readDB().QueryRow(st.sql.rebind(query), args...).Scan(dest...); err != nil {
		return storedKeyScan{}, joinedPrincipalRow{}, err
	}
	out.revoked = revokedRaw.Valid && revokedRaw.String != ""
	out.Created, _ = parseTimeFlexible(createdRaw)
	if t, _ := parseNullTime(lastRaw); t != nil {
		out.LastUse = *t
	}
	row.found = pID.Valid
	row.billingLoaded = includeBillingGroup
	row.oidcChecked = needOIDC && out.kind != PrincipalKindService
	row.capChecked = needCap
	row.capExactGrant = cgCap.Valid
	return out, row, nil
}

func (s *Service) loadActivePrincipalRow(user string, includeBillingGroup bool, capability string) (joinedPrincipalRow, error) {
	st := s.activeStore()
	if st == nil {
		return joinedPrincipalRow{billingLoaded: includeBillingGroup}, nil
	}
	billingLoaded := includeBillingGroup
	row, err := s.queryActivePrincipalRow(st, user, includeBillingGroup, capability)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && includeBillingGroup {
		billingLoaded = false
		row, err = s.queryActivePrincipalRow(st, user, false, capability)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return joinedPrincipalRow{billingLoaded: billingLoaded}, nil
	}
	if err != nil {
		return joinedPrincipalRow{}, unreadable("account", err)
	}
	return row, nil
}

func (s *Service) queryActivePrincipalRow(st *store, user string, includeBillingGroup bool, capability string) (joinedPrincipalRow, error) {
	needOIDC := s.oidcGroupsEnabled()
	needCap := capability != ""

	var (
		row   joinedPrincipalRow
		pID   sql.NullString
		cgCap sql.NullString
	)
	selectCols := []string{
		`p.id, COALESCE(p.name, ''), COALESCE(p.email, ''), COALESCE(p.groups_json, ''), COALESCE(p.provisioned, 0), COALESCE(p.principal_kind, ''), p.disabled_at`,
	}
	dest := []any{&pID, &row.name, &row.email, &row.groupsRaw, &row.provisioned, &row.kind, &row.disabled}

	var args []any
	var fromClause string
	if needOIDC || needCap {
		// Anchor on the requested user ID so config-only users without a
		// principals row still pick up OIDC claims and capability grants.
		fromClause = `FROM (SELECT CAST(? AS TEXT) AS id) req LEFT JOIN principals p ON p.id = req.id`
		args = append(args, user)
		if includeBillingGroup {
			selectCols = append(selectCols, `COALESCE(p.primary_billing_group_id, '')`)
			dest = append(dest, &row.billingGroup)
		}
		if needOIDC {
			selectCols = append(selectCols, `oc.claims_json`)
			dest = append(dest, &row.oidcClaimsRaw)
			fromClause += ` LEFT JOIN oidc_group_claims oc ON oc.user_id = req.id`
		}
		if needCap {
			selectCols = append(selectCols, `mgp.groups_json, cg.capability`)
			dest = append(dest, &row.capGroupPolicyRaw, &cgCap)
			fromClause += ` LEFT JOIN model_group_policies mgp ON mgp.capability = ? LEFT JOIN capability_grants cg ON cg.user_id = req.id AND cg.capability = ?`
			args = append(args, capability, capability)
		}
	} else {
		fromClause = `FROM principals p WHERE p.id = ?`
		args = append(args, user)
		if includeBillingGroup {
			selectCols = append(selectCols, `COALESCE(p.primary_billing_group_id, '')`)
			dest = append(dest, &row.billingGroup)
		}
	}

	query := `SELECT ` + strings.Join(selectCols, `, `) + ` ` + fromClause
	if err := st.sql.readDB().QueryRow(st.sql.rebind(query), args...).Scan(dest...); err != nil {
		return joinedPrincipalRow{}, err
	}
	row.found = pID.Valid
	row.billingLoaded = includeBillingGroup
	row.oidcChecked = needOIDC
	row.capChecked = needCap
	row.capExactGrant = cgCap.Valid
	return row, nil
}

func (s *Service) principalFromJoinedRow(user, keyName string, isService, session bool, row joinedPrincipalRow) (*Principal, error) {
	if isService {
		if !row.found || row.kind != PrincipalKindService || row.disabled.Valid {
			return nil, ErrUnauthenticated
		}
		p := &Principal{
			User:                      user,
			Name:                      row.name,
			KeyName:                   keyName,
			Kind:                      PrincipalKindService,
			primaryBillingGroup:       row.billingGroup,
			primaryBillingGroupLoaded: row.billingLoaded,
		}
		if err := json.Unmarshal([]byte(row.groupsRaw), &p.Groups); err != nil {
			return nil, unreadable("groups of a service account", err)
		}
		return p, nil
	}

	cfgUser, inCfg := s.cfg.Users[user]
	var (
		u     config.User
		known bool
	)
	if row.found && row.provisioned == 1 && row.kind != PrincipalKindService {
		var groups []string
		if err := json.Unmarshal([]byte(row.groupsRaw), &groups); err != nil {
			return nil, unreadable("groups of an account", err)
		}
		uName, uEmail := row.name, row.email
		if inCfg {
			if uName == "" {
				uName = cfgUser.Name
			}
			if uEmail == "" {
				uEmail = cfgUser.Email
			}
		}
		u = config.User{Name: uName, Email: uEmail, Groups: groups}
		known = true
	} else {
		u, known = cfgUser, inCfg
	}
	if !known || row.disabled.Valid {
		return nil, ErrUnauthenticated
	}
	p := s.basePrincipal(user, keyName, u)
	if row.oidcChecked {
		var claims []string
		if row.oidcClaimsRaw.Valid {
			if err := json.Unmarshal([]byte(row.oidcClaimsRaw.String), &claims); err != nil {
				return nil, unreadable("groups from sign-in", err)
			}
		}
		s.applyOIDCClaims(p, claims, session)
	}
	p.primaryBillingGroup = row.billingGroup
	p.primaryBillingGroupLoaded = row.billingLoaded
	return p, nil
}

func (s *Service) evalCapabilityFromRow(p *Principal, capability string, row joinedPrincipalRow) bool {
	if p == nil {
		return false
	}
	if strings.HasPrefix(capability, "model:managed/") && s.isAdminPrincipal(p) {
		return true
	}
	for _, g := range p.Groups {
		if s.configAllows(g, capability) {
			return true
		}
	}
	if !row.capChecked {
		return s.storedGrantApplies(p, capability)
	}
	if row.capGroupPolicyRaw.Valid {
		var allowed []string
		_ = json.Unmarshal([]byte(row.capGroupPolicyRaw.String), &allowed)
		var nonConfigMatches []string
		for _, group := range allowed {
			if !slices.Contains(p.Groups, group) {
				continue
			}
			if _, inCfg := s.cfg.Groups[group]; inCfg {
				return true
			}
			nonConfigMatches = append(nonConfigMatches, group)
		}
		if len(nonConfigMatches) > 0 && s.hasAnyPersistedGroup(nonConfigMatches) {
			return true
		}
	}
	if p.Kind != PrincipalKindService {
		if row.capExactGrant {
			return true
		}
		return s.hasWildcardPersonalGrant(p.User, capability)
	}
	return false
}

func (s *Service) hasWildcardPersonalGrant(user, capability string) bool {
	st := s.activeStore()
	if st == nil {
		return false
	}
	rows, err := st.sql.readDB().Query(st.sql.rebind(`SELECT capability FROM capability_grants WHERE user_id = ? AND capability LIKE '%*%'`), user)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var pat string
		if err := rows.Scan(&pat); err != nil {
			return false
		}
		if s.glob(pat).MatchString(capability) {
			return true
		}
	}
	return false
}

// lookupStored finds a key that is in force. Everything else is ErrUnauthenticated,
// except a store that does not answer.
func (s *Service) lookupStored(key string) (StoredKey, error) {
	sk, _, err := s.loadStoredKeyAndPrincipal(key, false, "")
	return sk, err
}

// recordStoredKeyUse 仅在密钥与关联主体均校验通过后更新 last_used_at 与归类后的 last_client。
func (s *Service) recordStoredKeyUse(keyID, clientIP, userAgent string, recordClient bool) {
	st := s.activeStore()
	if st == nil {
		return
	}
	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	ctx := context.Background()

	var ipArg, uaArg any
	if recordClient {
		if addr, ok := parseClientAddr(clientIP); ok {
			ipArg = addr.String()
		}
		if ua := sanitizeKeyTelemetryUA(userAgent); ua != "" {
			uaArg = ua
		}
	}

	if st.sql.Dialect().IsSingleWriter() {
		st.mu.Lock()
		defer st.mu.Unlock()
	}
	// Uses of one key wait for each other at its row, which comes first below.
	_ = st.sql.WithUnorderedTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var res sql.Result
		var err error
		if recordClient {
			res, err = tx.ExecContext(ctx, st.sql.rebind(`
				UPDATE api_keys
				SET last_used_at = ?,
				    last_used_ip = COALESCE(?, last_used_ip),
				    last_used_ua = COALESCE(?, last_used_ua)
				WHERE id = ? AND revoked_at IS NULL
				  AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = api_keys.user_id AND p.disabled_at IS NOT NULL)
			`), nowStr, ipArg, uaArg, keyID)
		} else {
			res, err = tx.ExecContext(ctx, st.sql.rebind(`
				UPDATE api_keys
				SET last_used_at = ?
				WHERE id = ? AND revoked_at IS NULL
				  AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = api_keys.user_id AND p.disabled_at IS NOT NULL)
			`), nowStr, keyID)
		}
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 || !recordClient {
			return err
		}
		if ipArg != nil {
			if _, err := tx.ExecContext(ctx, st.sql.rebind(`INSERT INTO api_key_ip_times(key_id, seen_at) VALUES (?, ?) ON CONFLICT(key_id) DO UPDATE SET seen_at = excluded.seen_at`), keyID, nowStr); err != nil {
				return err
			}
		}
		client, _ := IdentifyClient(userAgent)
		_, err = tx.ExecContext(ctx, st.sql.rebind(`INSERT INTO api_key_clients(key_id, last_client) VALUES (?, ?) ON CONFLICT(key_id) DO UPDATE SET last_client = excluded.last_client`), keyID, client)
		return err
	})
}

// ForgetKeyIPs removes the last-used addresses seen before the given time. An
// address from a version that did not record that time may be of any age, so it
// is removed too. The next request of the key records it again.
func (s *Service) ForgetKeyIPs(ctx context.Context, before time.Time) error {
	st := s.activeStore()
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, st.sql.rebind(`UPDATE api_keys SET last_used_ip = NULL WHERE last_used_ip IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM api_key_ip_times t WHERE t.key_id = api_keys.id AND t.seen_at >= ?)`), formatTimeRFC3339Nano(before))
		return err
	})
}

// CheckPin compares a version of a tool that its server listed with the reviewed
// one. The first version is pinned (trust on first use), another one is saved as
// pending for an admin to review. The server was asked for the list at asked and
// had answered at answered. Only a list that was asked for after the answer with a
// change replaces or clears it. With an error nothing was saved, and the tool must
// not be used.
func (s *Service) CheckPin(ctx context.Context, key, hash, desc string, asked, answered time.Time) error {
	st := s.activeStore()
	if st == nil {
		return ErrStoreUnreadable
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	desc = strings.ReplaceAll(desc, "\x00", "") // PostgreSQL has no such text, so the version could never be saved
	seenAt := formatTimeRFC3339Nano(answered)
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		var curHash, pendingHash string
		var pendingAtRaw sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT hash, pending_hash, pending_at FROM tool_pins WHERE pin_key = ?`, key).Scan(&curHash, &pendingHash, &pendingAtRaw)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx, `INSERT INTO tool_pins (pin_key, hash, description, pinned_at) VALUES (?, ?, ?, ?)`, key, hash, desc, formatTimeRFC3339Nano(time.Now()))
			return err
		}
		if err != nil {
			return err
		}
		if pendingHash != "" {
			pendingAt, err := parseNullTime(pendingAtRaw)
			if err != nil || pendingAt != nil && !asked.After(*pendingAt) {
				return err
			}
		}
		if curHash != hash {
			_, err = tx.ExecContext(ctx, `UPDATE tool_pins SET pending_hash = ?, pending_description = ?, pending_at = ? WHERE pin_key = ?`, hash, desc, seenAt, key)
		} else if pendingHash != "" {
			_, err = tx.ExecContext(ctx, `UPDATE tool_pins SET pending_hash = '', pending_description = '', pending_at = NULL WHERE pin_key = ?`, key)
		}
		return err
	})
	if err != nil {
		return unreadable("tool versions", err)
	}
	return nil
}

// ErrPinChanged says that another version of the tool waits than the one to accept.
var ErrPinChanged = errors.New("the tool changed again")

// ApprovePin accepts the version of a tool that an administrator has read, by its
// hash, and records event with it. It returns ErrNotFound when no version waits
// and ErrPinChanged when another one does.
func (s *Service) ApprovePin(ctx context.Context, key, hash string, event AuditEvent) error {
	st := s.activeStore()
	if st == nil {
		return ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE tool_pins
			SET hash = pending_hash, description = pending_description, pending_hash = '', pending_description = '', pending_at = NULL, pinned_at = ?
			WHERE pin_key = ? AND pending_hash = ? AND pending_hash != ''
		`, formatTimeRFC3339Nano(time.Now()), key, hash)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			var waits bool
			err := tx.QueryRowContext(ctx, `SELECT pending_hash != '' FROM tool_pins WHERE pin_key = ?`, key).Scan(&waits)
			if errors.Is(err, sql.ErrNoRows) || err == nil && !waits {
				return ErrNotFound
			}
			return cmp.Or(err, ErrPinChanged)
		}
		_, err = st.sql.InsertAuditEventTx(ctx, tx, event)
		return err
	})
}

// DriftedTools names the tools that Drifted lists, and reports a failed read.
func (s *Service) DriftedTools(ctx context.Context) ([]string, error) {
	return s.listIDs(ctx, `SELECT pin_key FROM tool_pins WHERE pending_hash != '' ORDER BY pin_key`)
}

// ToolPin reads the reviewed version of one tool and the one that waits for
// review. Either is empty when there is none.
func (s *Service) ToolPin(ctx context.Context, key string) (reviewed, pending string, err error) {
	st := s.activeStore()
	if st == nil {
		return "", "", ErrStoreUnreadable
	}
	err = st.sql.readDB().QueryRowContext(ctx, st.sql.rebind(`SELECT hash, pending_hash FROM tool_pins WHERE pin_key = ?`), key).Scan(&reviewed, &pending)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", unreadable("tool versions", err)
	}
	return reviewed, pending, nil
}

// Drifted lists tools whose upstream fingerprint changed and awaits review.
// After an error it is not known which tools changed.
func (s *Service) Drifted(ctx context.Context) (map[string]Pin, error) {
	out := map[string]Pin{}
	st := s.activeStore()
	if st == nil {
		return nil, ErrStoreUnreadable
	}
	rows, err := st.sql.readDB().QueryContext(ctx, `
		SELECT pin_key, hash, description, pending_hash, pending_description, pending_at, pinned_at
		FROM tool_pins
		WHERE pending_hash != ''
	`)
	if err != nil {
		return nil, unreadable("tool versions", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, pinnedRaw string
		var pendingAtRaw sql.NullString
		var p Pin
		if err := rows.Scan(&key, &p.Hash, &p.Desc, &p.Pending, &p.PendingDesc, &pendingAtRaw, &pinnedRaw); err != nil {
			return nil, unreadable("tool versions", err)
		}
		p.Pinned, _ = parseTimeFlexible(pinnedRaw)
		if t, _ := parseNullTime(pendingAtRaw); t != nil {
			p.PendingAt = *t
		}
		out[key] = p
	}
	if err := rows.Err(); err != nil {
		return nil, unreadable("tool versions", err)
	}
	return out, nil
}
