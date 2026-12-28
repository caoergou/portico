package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

const (
	advisorySessionLockSQL   = "SELECT pg_advisory_lock($1)"
	advisorySessionUnlockSQL = "SELECT pg_advisory_unlock($1)"
)

// OpenPostgresPool validates a PostgreSQL DSN ("postgres://" or "postgresql://"),
// opens a database/sql pool backed by the pure-Go "pgx" stdlib driver, and applies
// normalized PGPoolConfig limits. Returned errors never include raw DSN secrets.
func OpenPostgresPool(dsn string, cfg PGPoolConfig) (*sql.DB, error) {
	parsed, err := ParseDatabaseURL(dsn)
	if err != nil {
		return nil, err
	}
	if parsed.Dialect != DialectPostgres {
		return nil, errors.New("postgres pool requires a postgres:// or postgresql:// database URL")
	}
	norm, err := cfg.Normalized()
	if err != nil {
		return nil, err
	}
	pool, err := openRebindingPostgres(parsed.DSN)
	if err != nil {
		return nil, errors.New("open postgres pool failed")
	}
	if err := ApplyPGPoolConfig(pool, norm); err != nil {
		_ = pool.Close()
		return nil, err
	}
	return pool, nil
}

// WithMigrationLock serializes startup DDL migrations across concurrent PostgreSQL
// replicas using a session-level advisory lock on a dedicated *sql.Conn.
// Under DialectSQLite it runs fn directly.
func WithMigrationLock(ctx context.Context, d Dialect, pool *sql.DB, fn func(context.Context) error) error {
	if ctx == nil {
		return ErrNilContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.Validate(); err != nil {
		return err
	}
	if fn == nil {
		return ErrNilCallback
	}
	if !d.SupportsAdvisoryLock() {
		return fn(ctx)
	}
	if pool == nil {
		return ErrNilDB
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Close()

	lockID := AdvisoryLockKey("schema_migration", "global")
	if _, err := conn.ExecContext(ctx, advisorySessionLockSQL, lockID); err != nil {
		return fmt.Errorf("acquire postgres migration advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, advisorySessionUnlockSQL, lockID)
	}()
	return fn(ctx)
}
