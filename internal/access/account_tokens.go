package access

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ClassifyKeyClient 将请求的 User-Agent 归类为固定枚举值，绝不存储或透出原始 User-Agent。
func ClassifyKeyClient(userAgent string) string {
	name, _ := IdentifyClient(userAgent)
	if name == ClientMissing {
		return ClientOther
	}
	return name
}

// AdminMemberKey 是管理员查看成员有效密钥时的白名单投影，不含哈希或明文。
type AdminMemberKey struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Prefix            string     `json:"prefix"`
	CreatedAt         time.Time  `json:"created_at"`
	LastUsedAt        *time.Time `json:"last_used_at,omitempty"`
	LastClient        string     `json:"last_client,omitempty"`
	LastUsedIP        string     `json:"last_used_ip,omitempty"`
	ServiceAccount    bool       `json:"service_account"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	AllowedModels     []string   `json:"allowed_models,omitempty"`
	SubBudgetMicros   *int64     `json:"sub_budget_micros,omitempty"`
	SubBudgetCurrency string     `json:"sub_budget_currency,omitempty"`
	IPAllowlistCIDR   string     `json:"ip_allowlist_cidr,omitempty"`
	LimitsUnreadable  bool       `json:"limits_unreadable,omitempty"`
}

func advanceSessionVersion(ctx context.Context, tx *sql.Tx, subject string) error {
	_, err := advanceSessionVersionValue(ctx, tx, subject, "")
	return err
}

// advanceSessionVersionValue ends every session of subject except the one named
// by keep, whose cookie the caller issues again with the new version.
func advanceSessionVersionValue(ctx context.Context, tx *sql.Tx, subject, keep string) (string, error) {
	version := rand.Text()
	_, err := tx.ExecContext(ctx, `INSERT INTO session_versions VALUES (?,?) ON CONFLICT(subject) DO UPDATE SET version=excluded.version`, subject, version)
	if err != nil {
		return "", err
	}
	return version, endSignInsTx(ctx, tx, subject, keep, version)
}

func (s *Service) userExistsTx(ctx context.Context, tx *sql.Tx, user string) (bool, error) {
	if _, ok := s.cfg.Users[user]; ok {
		return true, nil
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM principals WHERE id = ? AND provisioned = 1 AND principal_kind != 'service')`, user).Scan(&exists)
	return exists, err
}

// ListMemberKeysForAdmin 返回指定成员全部有效个人密钥及归属该成员的有效服务账号密钥（仅含白名单字段）。
func (s *Service) ListMemberKeysForAdmin(ctx context.Context, user string) ([]AdminMemberKey, error) {
	st := s.activeStore()
	if st == nil {
		return nil, ErrNoStore
	}
	out := []AdminMemberKey{}
	err := func() error {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
			exists, err := s.userExistsTx(ctx, tx, user)
			if err != nil {
				return err
			}
			if !exists {
				return ErrNotFound
			}
			rows, err := tx.QueryContext(ctx, st.sql.rebind(`
			SELECT k.id, k.name, k.prefix, k.created_at, k.last_used_at, COALESCE(c.last_client, ''), COALESCE(k.last_used_ip, ''), k.principal_kind = 'service',
			       `+savedKeyLimitColumnsAliased+`
			FROM api_keys k
			LEFT JOIN service_accounts sa ON k.principal_kind = 'service' AND sa.id = k.user_id
			LEFT JOIN api_key_clients c ON c.key_id = k.id
			WHERE k.revoked_at IS NULL
			  AND (
				(k.principal_kind != 'service' AND k.user_id = ?)
				OR (k.principal_kind = 'service' AND sa.owner = ?)
			  )
			ORDER BY k.created_at DESC, k.id ASC
		`), user, user)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item AdminMemberKey
				var createdRaw string
				var lastRaw sql.NullString
				var limits savedKeyLimits
				if err := rows.Scan(append([]any{&item.ID, &item.Name, &item.Prefix, &createdRaw, &lastRaw, &item.LastClient, &item.LastUsedIP, &item.ServiceAccount}, limits.dest()...)...); err != nil {
					return err
				}
				item.CreatedAt, _ = parseTimeFlexible(createdRaw)
				if t, _ := parseNullTime(lastRaw); t != nil {
					lu := *t
					item.LastUsedAt = &lu
				}
				var saved StoredKey
				if saved.setLimits(limits) != nil {
					item.LimitsUnreadable = true
				} else {
					item.ExpiresAt, item.AllowedModels, item.SubBudgetMicros, item.SubBudgetCurrency, item.IPAllowlistCIDR = saved.ExpiresAt, saved.AllowedModels, saved.SubBudgetMicros, saved.SubBudgetCurrency, saved.IPAllowlistCIDR
				}
				out = append(out, item)
			}
			return rows.Err()
		})
	}()
	if err != nil {
		return nil, err
	}
	for i := range out {
		st.keyUses.applyToAdminMemberKey(&out[i])
	}
	return out, nil
}

// RevokeMemberKeyForAdmin 吊销指定成员名下单把有效密钥（含个人密钥与归属该成员的服务账号密钥），并在同事务写入一条审计。
func (s *Service) RevokeMemberKeyForAdmin(ctx context.Context, user, keyID string, ev AuditEvent) error {
	st := s.activeStore()
	if st == nil {
		return ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		exists, err := s.userExistsTx(ctx, tx, user)
		if err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		var keyUserID, kind, keyName, keyPrefix string
		err = tx.QueryRowContext(ctx, st.sql.rebind(`
			SELECT k.user_id, k.principal_kind, COALESCE(k.name, ''), COALESCE(k.prefix, '')
			FROM api_keys k
			LEFT JOIN service_accounts sa ON k.principal_kind = 'service' AND sa.id = k.user_id
			WHERE k.id = ? AND k.revoked_at IS NULL
			  AND (
				(k.principal_kind != 'service' AND k.user_id = ?)
				OR (k.principal_kind = 'service' AND sa.owner = ?)
			  )
		`), keyID, user, user).Scan(&keyUserID, &kind, &keyName, &keyPrefix)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, nowStr, keyID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrNotFound
		}
		if kind == PrincipalKindService {
			if _, err := tx.ExecContext(ctx, `UPDATE service_accounts SET revision = revision + 1 WHERE id = ?`, keyUserID); err != nil {
				return err
			}
		}
		ev.Action = "person.key.revoke"
		ev.TargetKind = "person"
		ev.TargetID = user
		if ev.TargetName, err = s.principalNameTx(ctx, tx, st.sql.rebind, user); err != nil {
			return err
		}
		ev.ChangedFields = []string{"keys"}
		if label := SafeKeyLabel(keyName, keyPrefix); label != "" {
			ev.Changes = []AuditChange{{Field: "key_revoked", To: label}}
		}
		ev.Summary = "key_id=" + keyID
		if kind == PrincipalKindService {
			ev.Summary += " service_account=" + keyUserID
		}
		// 先在数据库事务内落库审计，再镜像写入 state.json，避免审计失败时磁盘快照先行被覆盖。
		if _, err := st.sql.InsertAuditEventTx(ctx, tx, ev); err != nil {
			return err
		}
		if kind != PrincipalKindService {
			return nil
		}
		return nil
	})
}

// SignOutUser 推进指定成员的会话版本号使全部旧会话失效，同时清理未使用接入码并在同事务写入一条审计。
func (s *Service) SignOutUser(ctx context.Context, user string, ev AuditEvent) error {
	st := s.activeStore()
	if st == nil {
		return ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		exists, err := s.userExistsTx(ctx, tx, user)
		if err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		if err := advanceSessionVersion(ctx, tx, user); err != nil {
			return err
		}
		if _, err := deleteUnusedConnectCodesTx(ctx, tx, user); err != nil {
			return err
		}
		ev.Action = "person.session.sign_out"
		ev.TargetKind = "person"
		ev.TargetID = user
		if ev.TargetName, err = s.principalNameTx(ctx, tx, st.sql.rebind, user); err != nil {
			return err
		}
		ev.ChangedFields = []string{"session_version", "connect_codes"}
		ev.Changes = []AuditChange{{Field: "session_version", To: "signed_out"}, {Field: "connect_codes", To: "revoked"}}
		_, err = st.sql.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
}

// RotateSessionVersion 推进调用者本人的会话版本号并返回新版本，供当前会话重签发并作废其余设备会话和未使用的接入码，同时写入一条审计。
// session 和 current 是当前会话 Cookie 里的 ID 与版本号；旧版本签发的 Cookie 没有 ID，传空串。
// 当前会话在此期间已被结束时不做任何改动，返回 ErrUnauthenticated。
func (s *Service) RotateSessionVersion(ctx context.Context, user, session, current string, ev AuditEvent) (string, error) {
	st := s.activeStore()
	if st == nil {
		return "", ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var version string
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		exists, err := s.userExistsTx(ctx, tx, user)
		if err != nil {
			return err
		}
		if !exists {
			return ErrUnauthenticated
		}
		var disabled bool
		var stored string
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM principals WHERE id = ? AND disabled_at IS NOT NULL),
			COALESCE((SELECT version FROM session_versions WHERE subject = ?), '')`, user, user).Scan(&disabled, &stored); err != nil {
			return err
		}
		if disabled || stored != current {
			return ErrUnauthenticated
		}
		version, err = advanceSessionVersionValue(ctx, tx, user, session)
		if err != nil {
			return err
		}
		if _, err := deleteUnusedConnectCodesTx(ctx, tx, user); err != nil {
			return err
		}
		ev.Action = "session.sign_out_others"
		ev.TargetKind = "person"
		ev.TargetID = user
		if ev.TargetName, err = s.principalNameTx(ctx, tx, st.sql.rebind, user); err != nil {
			return err
		}
		ev.ChangedFields = []string{"session_version", "connect_codes"}
		ev.Changes = []AuditChange{{Field: "session_version", To: "other_devices_signed_out"}, {Field: "connect_codes", To: "revoked"}}
		_, err = st.sql.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	if err != nil {
		return "", err
	}
	return version, nil
}

func (s *SQLiteStore) SessionVersion(ctx context.Context, user string) (string, error) {
	version, _, err := s.Session(ctx, user, "")
	return version, err
}

// Session reads, in one statement, what decides whether a session cookie still
// counts: the session version of the member and, for a cookie with an ID, that
// its sign-in is on record, has not ended and still belongs to the current
// session version. It also tells when the session was last active.
func (s *SQLiteStore) Session(ctx context.Context, user, session string) (version string, active time.Time, err error) {
	var disabled bool
	var activeMS sql.NullInt64
	err = s.readDB().QueryRowContext(ctx, s.rebind(`SELECT COALESCE((SELECT version FROM session_versions WHERE subject=?),''),
		EXISTS(SELECT 1 FROM principals WHERE id=? AND disabled_at IS NOT NULL),
		(SELECT active_ms FROM sign_ins WHERE id=? AND user_id=? AND ended_ms IS NULL AND version = COALESCE((SELECT version FROM session_versions WHERE subject=?),''))`),
		user, user, SignInID(session), user, user).Scan(&version, &disabled, &activeMS)
	if err != nil {
		return "", time.Time{}, unreadable("session", err)
	}
	if disabled || session != "" && !activeMS.Valid {
		return "", time.Time{}, ErrUnauthenticated
	}
	return version, time.UnixMilli(activeMS.Int64).UTC(), nil
}

func (s *SQLiteStore) LocalLogin(ctx context.Context, email string) (user, hash, version string, err error) {
	err = s.db.QueryRowContext(ctx, s.rebind(`SELECT a.subject,a.password_hash,COALESCE(v.version,'') FROM local_accounts a JOIN principals p ON p.id=a.subject LEFT JOIN session_versions v ON v.subject=a.subject WHERE a.email=? AND p.disabled_at IS NULL`), email).Scan(&user, &hash, &version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		err = unreadable("sign-in", err)
	}
	return
}

type AccountToken struct {
	Digest, Kind, Target, Name string
	Groups                     []string
	Expires                    time.Time
}

type accountTokenPayload struct {
	Groups []string `json:"groups"`
	Name   string   `json:"name,omitempty"`
}

func encodeAccountTokenPayload(groups []string, name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		b, err := json.Marshal(groups)
		return string(b), err
	}
	b, err := json.Marshal(accountTokenPayload{Groups: groups, Name: trimmed})
	return string(b), err
}

func decodeAccountTokenPayload(raw string) ([]string, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "", nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var groups []string
		err := json.Unmarshal([]byte(trimmed), &groups)
		return groups, "", err
	}
	var payload accountTokenPayload
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return nil, "", err
	}
	return payload.Groups, strings.TrimSpace(payload.Name), nil
}

func (s *SQLiteStore) IssueAccountToken(ctx context.Context, t AccountToken, ev AuditEvent) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if t.Kind == "reset" {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM local_accounts a JOIN principals p ON p.id=a.subject WHERE a.subject=? AND p.disabled_at IS NULL)`, t.Target).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return ErrNotFound
			}
		}
		if t.Kind == "invite" {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM local_accounts WHERE email=?)`, t.Target).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return ErrAlreadyDecided
			}
		}
		payload, err := encodeAccountTokenPayload(t.Groups, t.Name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_tokens WHERE kind=? AND target=?`, t.Kind, t.Target); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_tokens VALUES (?,?,?,?,?)`, t.Digest, t.Kind, t.Target, payload, t.Expires.Unix()); err != nil {
			return err
		}
		_, err = s.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
}

func accountTokenError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

type AccountLinkInfo struct {
	Email      string `json:"email"`
	Group      string `json:"group,omitempty"`
	GroupLabel string `json:"group_label,omitempty"`
	Name       string `json:"name,omitempty"`
}

func (s *SQLiteStore) AccountTokenInfo(ctx context.Context, digest, kind string, now time.Time) (out AccountLinkInfo, err error) {
	var groups string
	err = s.db.QueryRowContext(ctx, `SELECT CASE WHEN t.kind='invite' THEN t.target ELSE a.email END,t.groups_json
 FROM account_tokens t LEFT JOIN local_accounts a ON t.kind='reset' AND a.subject=t.target
 LEFT JOIN principals p ON p.id=a.subject
 WHERE t.digest=? AND t.kind=? AND t.expires>? AND (t.kind='invite' OR (t.kind='reset' AND a.subject IS NOT NULL AND p.disabled_at IS NULL))`, digest, kind, now.Unix()).Scan(&out.Email, &groups)
	if err != nil {
		return out, accountTokenError(err)
	}
	if kind == "invite" {
		names, inviteName, parseErr := decodeAccountTokenPayload(groups)
		if parseErr != nil {
			return out, parseErr
		}
		out.Name = inviteName
		if len(names) == 1 {
			out.Group = names[0]
			var customLabel string
			if err := s.readDB().QueryRowContext(ctx, s.rebind(`SELECT name FROM groups WHERE id = ?`), out.Group).Scan(&customLabel); err == nil {
				customLabel = strings.TrimSpace(customLabel)
				if customLabel != "" && customLabel != out.Group {
					out.GroupLabel = customLabel
				}
			}
		}
	}
	return out, nil
}

func (s *SQLiteStore) RedeemAccountToken(ctx context.Context, digest, kind, hash, requestID string, now time.Time) error {
	_, _, err := s.RedeemAccountTokenWithSession(ctx, digest, kind, hash, "", requestID, now)
	return err
}

func (s *SQLiteStore) RedeemAccountTokenWithSession(ctx context.Context, digest, kind, hash, displayName, requestID string, now time.Time) (redeemedUser, sessionVersion string, err error) {
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var target, groups string
		err := tx.QueryRowContext(ctx, `DELETE FROM account_tokens WHERE digest=? AND kind=? AND expires>? RETURNING target,groups_json`, digest, kind, now.Unix()).Scan(&target, &groups)
		if err != nil {
			return accountTokenError(err)
		}
		user := target
		fields := []string{"password"}
		if kind == "invite" {
			parsedGroups, storedName, parseErr := decodeAccountTokenPayload(groups)
			if parseErr != nil {
				return parseErr
			}
			groupsBytes, marshalErr := json.Marshal(parsedGroups)
			if marshalErr != nil {
				return marshalErr
			}
			resolvedName := strings.TrimSpace(displayName)
			if resolvedName == "" {
				resolvedName = storedName
			}
			if resolvedName == "" {
				resolvedName = target
			}
			user = "local:" + rand.Text()
			stamp := formatTimeRFC3339Nano(now)
			if _, err := tx.ExecContext(ctx, `INSERT INTO principals (id,name,email,groups_json,source,provisioned,principal_kind,created_at,updated_at) VALUES (?,?,?,?, 'local',1,'human',?,?)`, user, resolvedName, target, string(groupsBytes), stamp, stamp); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO local_accounts VALUES (?,?,?)`, user, target, hash); err != nil {
				return err
			}
			ver, verErr := advanceSessionVersionValue(ctx, tx, user, "")
			if verErr != nil {
				return verErr
			}
			sessionVersion = ver
			fields = append(fields, "groups")
			if resolvedName != target {
				fields = append(fields, "name")
			}
		} else {
			res, err := tx.ExecContext(ctx, `UPDATE local_accounts SET password_hash=? WHERE subject=? AND EXISTS(SELECT 1 FROM principals WHERE id=? AND disabled_at IS NULL)`, hash, user, user)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrNotFound
			}
			ver, verErr := advanceSessionVersionValue(ctx, tx, user, "")
			if verErr != nil {
				return verErr
			}
			sessionVersion = ver
		}
		redeemedUser = user
		_, err = s.InsertAuditEventTx(ctx, tx, AuditEvent{RequestID: requestID, Actor: user, AuthMethod: kind + "_token", Action: "account." + kind + ".redeem", TargetKind: "person", TargetID: user, ChangedFields: fields})
		return err
	})
	return redeemedUser, sessionVersion, err
}
