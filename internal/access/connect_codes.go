package access

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"
)

const (
	connectCodeTTL  = 10 * time.Minute
	maxConnectCodes = 3
)

var (
	ErrConnectCodeLimit   = errors.New("three connect codes already active")
	ErrConnectCodeInvalid = errors.New("connect code is invalid, expired, or already used")
)

func (s *Service) IssueConnectCode(ctx context.Context, user, requestID string) (string, time.Time, error) {
	st := s.activeStore()
	if st == nil {
		return "", time.Time{}, ErrKeysDisabled
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", time.Time{}, err
	}
	code := base64.RawURLEncoding.EncodeToString(secret[:])
	hash := hashKey(code)
	var expires time.Time
	st.mu.Lock()
	defer st.mu.Unlock()
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC().Truncate(time.Millisecond)
		expires = now.Add(connectCodeTTL)
		if err := connectUserEnabled(ctx, tx, user); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM connect_codes WHERE expires_ms <= ?`, now.UnixMilli()); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM connect_codes WHERE user_id = ? AND used = 0`, user).Scan(&count); err != nil {
			return err
		}
		if count >= maxConnectCodes {
			return ErrConnectCodeLimit
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO connect_codes (code_hash, user_id, expires_ms) VALUES (?, ?, ?)`, hash, user, expires.UnixMilli()); err != nil {
			return err
		}
		_, err := st.sql.InsertAuditEventTx(ctx, tx, AuditEvent{RequestID: requestID, Actor: user,
			AuthMethod: "oidc_session", Action: "connect_code.issue", TargetKind: "connect_code", TargetID: hash,
			ChangedFields: []string{"expires_at"}, CreatedAt: now})
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return code, expires, nil
}

// ConnectCodePrincipal 只读取接入码绑定的成员及其当前权限。
func (s *Service) ConnectCodePrincipal(ctx context.Context, code string) (*Principal, error) {
	st := s.activeStore()
	if st == nil {
		return nil, ErrKeysDisabled
	}
	var user string
	err := st.sql.db.QueryRowContext(ctx, `SELECT user_id FROM connect_codes WHERE code_hash = ? AND used = 0 AND expires_ms > ?`,
		hashKey(code), time.Now().UnixMilli()).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrConnectCodeInvalid
	}
	if err != nil {
		return nil, err
	}
	p, err := s.PrincipalFor(user)
	if errors.Is(err, ErrUnauthenticated) {
		return nil, ErrConnectCodeInvalid
	}
	return p, err
}

// ExchangeConnectCode 在同一事务中消费接入码、签发个人 key 并写审计。
func (s *Service) ExchangeConnectCode(ctx context.Context, code, user, name, requestID string) (string, error) {
	st := s.activeStore()
	if st == nil {
		return "", ErrKeysDisabled
	}
	plain, prefix, err := GeneratePersonalKey()
	if err != nil {
		return "", err
	}
	id := newID()
	st.mu.Lock()
	defer st.mu.Unlock()
	err = st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		hash := hashKey(code)
		result, err := tx.ExecContext(ctx, `UPDATE connect_codes SET used = 1 WHERE code_hash = ? AND user_id = ? AND used = 0 AND expires_ms > ?`, hash, user, now.UnixMilli())
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 1 {
			return ErrConnectCodeInvalid
		}
		key := StoredKey{ID: id, User: user, Name: name, Prefix: prefix, Hash: hashKey(plain), Created: now}
		if _, err := st.sql.InsertAuditEventTx(ctx, tx, AuditEvent{RequestID: requestID, Actor: user,
			AuthMethod: "connect_code", Action: "connect_code.exchange", TargetKind: "api_key", TargetID: id,
			TargetName: SafeKeyLabel(name, prefix), ChangedFields: []string{"connect_code.used", "api_key.created"}, CreatedAt: now}); err != nil {
			return err
		}
		if err := st.createPersonalKeyTx(ctx, tx, key); errors.Is(err, ErrUnauthenticated) {
			return ErrConnectCodeInvalid
		} else {
			return err
		}
	})
	if err != nil {
		return "", err
	}
	return plain, nil
}

func connectUserEnabled(ctx context.Context, tx *sql.Tx, user string) error {
	var disabled sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT disabled_at FROM principals WHERE id = ?`, user).Scan(&disabled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if disabled.Valid && disabled.String != "" {
		return ErrConnectCodeInvalid
	}
	return nil
}

// deleteUnusedConnectCodesTx 作废成员尚未使用的接入码，以及已允许但终端还没领取的命令行登录，返回作废的数量。
func deleteUnusedConnectCodesTx(ctx context.Context, tx *sql.Tx, user string) (int64, error) {
	result, err := tx.ExecContext(ctx, `DELETE FROM connect_codes WHERE user_id = ? AND used = 0`, user)
	if err != nil {
		return 0, err
	}
	codes, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	result, err = tx.ExecContext(ctx, `UPDATE cli_logins SET status = ? WHERE user_id = ? AND status = ?`, CLILoginDenied, user, CLILoginApproved)
	if err != nil {
		return 0, err
	}
	logins, err := result.RowsAffected()
	return codes + logins, err
}
