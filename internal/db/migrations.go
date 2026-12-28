package db

import (
	"context"
	"database/sql"
	"errors"
)

// RowQuerier allows migration checks on a read-only pool or inside a transaction.
type RowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// MigrationVersion requires one positive integer version at the singleton key.
// Scan the native values so a damaged table containing text like "1" fails closed.
func MigrationVersion(ctx context.Context, q RowQuerier) (int64, error) {
	var count int
	var id, version any
	err := q.QueryRowContext(ctx, `SELECT count(*), min(id), min(version)
		FROM (SELECT id, version FROM schema_migrations LIMIT 2) AS versions`).Scan(&count, &id, &version)
	if err != nil {
		return 0, err
	}
	n, ok := version.(int64)
	if count != 1 || id != int64(1) || !ok || n <= 0 {
		return 0, errors.New("invalid schema_migrations record")
	}
	return n, nil
}

// InitMigrations creates the version record only for databases without one.
func InitMigrations(tx *sql.Tx, version int) error {
	if _, err := tx.Exec(`CREATE TABLE schema_migrations (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		version INTEGER NOT NULL CHECK (version > 0)
	)`); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO schema_migrations (id, version) VALUES (1, ?)`, version)
	return err
}

// AdvanceMigration records exactly one numbered step in its caller's transaction.
func AdvanceMigration(tx *sql.Tx, version int) error {
	result, err := tx.Exec(`UPDATE schema_migrations SET version = ? WHERE id = 1 AND version = ?`, version, version-1)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("schema_migrations version did not advance")
	}
	return nil
}
