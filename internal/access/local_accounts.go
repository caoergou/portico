package access

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// This reserved ID is stored in the first administrator's group list.
// Keep a single identity across upgrades so no second group gains admin.
const LocalAdminGroup = "portico-local-admin"

func (s *SQLiteStore) SetupURL(ctx context.Context) (string, error) {
	var url string
	err := s.db.QueryRowContext(ctx, `SELECT public_url FROM installation WHERE singleton=1`).Scan(&url)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return url, err
}

func (s *SQLiteStore) CreateFirstAdmin(ctx context.Context, subject, name, email, hash, publicURL, requestID string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO installation VALUES (1, ?)`), publicURL); err != nil {
			return err
		}
		now := formatTimeRFC3339Nano(time.Now().UTC())
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO principals (id,name,email,groups_json,source,provisioned,principal_kind,created_at,updated_at) VALUES (?,?,?,?, 'local',1,'human',?,?)`), subject, name, email, `["`+LocalAdminGroup+`"]`, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO local_accounts VALUES (?, ?, ?)`), subject, email, hash); err != nil {
			return err
		}
		_, err := s.InsertAuditEventTx(ctx, tx, AuditEvent{RequestID: requestID, Actor: subject, AuthMethod: "setup_token", Action: "installation.complete", TargetKind: "installation", TargetID: "1", ChangedFields: []string{"public_url", "admin"}})
		return err
	})
}

func (s *SQLiteStore) LocalAccount(ctx context.Context, email string) (subject, hash string, err error) {
	err = s.db.QueryRowContext(ctx, s.rebind(`SELECT subject,password_hash FROM local_accounts WHERE email=?`), email).Scan(&subject, &hash)
	return
}

// RequiresExistingCredentialKey prevents accidental key replacement after data loss.
func (s *SQLiteStore) RequiresExistingCredentialKey(ctx context.Context) (bool, error) {
	var required bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM installation)
  OR EXISTS(SELECT 1 FROM channels WHERE sealed_secret <> '')
  OR EXISTS(SELECT 1 FROM proxies WHERE sealed_secret <> '')`).Scan(&required)
	return required, err
}
