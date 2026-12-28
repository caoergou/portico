package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
)

var ErrQuotaSettingsConflict = errors.New("quota settings revision changed")

const configWatermarkKind = "_watermark"

const configWatermarkBumpSQL = `
	INSERT INTO quota_settings (kind, target, revision, value)
	VALUES (
		'_watermark',
		'',
		COALESCE((SELECT MAX(revision) FROM quota_settings WHERE kind <> '_watermark' AND revision < 9223372036854775806), 0) + 1,
		'{}'
	)
	ON CONFLICT(kind, target) DO UPDATE SET revision = CASE
		WHEN quota_settings.revision < 9223372036854775806 THEN quota_settings.revision + 1
		ELSE quota_settings.revision
	END`

// bumpConfigWatermarkTx monotonically advances the shared configuration sequence
// counter inside tx so stateless replicas observe every setting, routing, fixed-name,
// and pause write or deletion regardless of per-row revision numbers.
func bumpConfigWatermarkTx(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, configWatermarkBumpSQL)
	return err
}

// ReadQuotaSetting leaves the caller's defaults in value when no override exists.
func ReadQuotaSetting(ctx context.Context, tx *sql.Tx, kind, target string, value any) (int64, error) {
	return readQuotaSetting(ctx, tx, nil, kind, target, value)
}

// WriteQuotaSettingTx commits the override and its audit event together.
func (s *SQLiteStore) WriteQuotaSettingTx(ctx context.Context, tx *sql.Tx, expected int64, value any, event AuditEvent) (int64, error) {
	if event.TargetKind == configWatermarkKind {
		return 0, ErrQuotaSettingsConflict
	}
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT revision FROM quota_settings WHERE kind=? AND target=?`, event.TargetKind, event.TargetID).Scan(&revision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if revision != expected || revision == math.MaxInt64 {
		return 0, ErrQuotaSettingsConflict
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO quota_settings(kind,target,revision,value) VALUES(?,?,?,?)
		ON CONFLICT(kind,target) DO UPDATE SET revision=excluded.revision, value=excluded.value`,
		event.TargetKind, event.TargetID, revision+1, string(raw)); err != nil {
		return 0, err
	}
	if err := bumpConfigWatermarkTx(ctx, tx); err != nil {
		return 0, err
	}
	if _, err := s.InsertAuditEventTx(ctx, tx, event); err != nil {
		return 0, err
	}
	return revision + 1, nil
}

// MarkQuotaSettingTx says something about one revision of a document in a row of
// its own. The next write of the document has another revision and ends the mark.
// The caller has written that revision, with its audit event, in the same transaction.
func MarkQuotaSettingTx(ctx context.Context, tx *sql.Tx, mark, target string, revision int64) error {
	if mark == configWatermarkKind {
		return ErrQuotaSettingsConflict
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO quota_settings(kind,target,revision,value) VALUES(?,?,?,'true')
		ON CONFLICT(kind,target) DO UPDATE SET revision=excluded.revision, value=excluded.value`, mark, target, revision); err != nil {
		return err
	}
	return bumpConfigWatermarkTx(ctx, tx)
}

// QuotaMemberExistsTx includes offboarded members and excludes service principals.
func (s *Service) QuotaMemberExistsTx(ctx context.Context, tx *sql.Tx, user string) (bool, error) {
	if _, ok := s.cfg.Users[user]; ok {
		return true, nil
	}
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM principals WHERE id=? AND provisioned=1 AND principal_kind != 'service')`, user).Scan(&exists)
	return exists, err
}
