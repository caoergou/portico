package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/caoergou/tollarch/internal/db"
)

// Only a missing table identifies a legacy store. An empty, unreadable or
// contradictory record must stop startup before backup and the first write.
func readSQLiteVersion(ctx context.Context, q db.RowQuerier) (version int, tracked bool, err error) {
	if err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, false, upgradeError("read SQLite data version", err)
	}
	if version < 0 {
		return 0, false, errors.New("invalid negative SQLite data version")
	}
	var kind string
	err = q.QueryRowContext(ctx, `SELECT type FROM sqlite_schema
		WHERE name='schema_migrations' COLLATE NOCASE AND type <> 'trigger'`).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return version, false, nil
	}
	if err != nil || kind != "table" {
		return 0, false, errors.New("cannot identify SQLite schema_migrations table")
	}
	n, err := db.MigrationVersion(ctx, q)
	if err != nil || n != int64(version) {
		return 0, false, errors.New("invalid or inconsistent SQLite schema_migrations and user_version")
	}
	return version, true, nil
}

func (s *SQLiteStore) initSQLiteVersion(expected int) (int, error) {
	ctx := context.Background()
	var initialized int
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		version, tracked, err := readSQLiteVersion(ctx, tx)
		if err != nil {
			return err
		}
		if version != expected {
			return errors.New("SQLite data version changed after preflight")
		}
		if _, err := tx.Exec(upgradeMetadataDDL); err != nil {
			return err
		}
		if tracked {
			initialized = version
			return nil
		}
		if version != 0 {
			return errors.New("unversioned SQLite database: missing schema_migrations table")
		}
		initialized = sqliteSchemaVersion
		if err := db.InitMigrations(tx, initialized); err != nil {
			return err
		}
		return syncSQLiteVersion(tx, initialized)
	})
	if err != nil {
		return 0, err
	}
	return initialized, nil
}

// Keep older binaries' version check in the same transaction as the new record.
func syncSQLiteVersion(tx *sql.Tx, version int) error {
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	current, tracked, err := readSQLiteVersion(context.Background(), tx)
	if err != nil || !tracked || current != version {
		return errors.New("failed to persist SQLite data version")
	}
	return nil
}
