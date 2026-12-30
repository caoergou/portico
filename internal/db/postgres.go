package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	// DefaultConnMaxIdleTime is the default maximum idle time for a pooled
	// PostgreSQL connection before it is closed.
	DefaultConnMaxIdleTime = 5 * time.Minute

	advisoryXactLockSQL = "SELECT pg_advisory_xact_lock($1)"
)

var (
	// ErrInvalidPoolConfig indicates a negative or malformed pool setting.
	ErrInvalidPoolConfig = errors.New("invalid postgres pool config")
	// ErrNilDB indicates a nil *sql.DB handle.
	ErrNilDB = errors.New("nil database pool")
	// ErrNilContext indicates a nil context.Context.
	ErrNilContext = errors.New("nil context")
	// ErrNilExecer indicates a nil TxExecer when SQL execution is required.
	ErrNilExecer = errors.New("nil transaction execer")
	// ErrNilCallback indicates a nil callback passed to WithAdvisoryXactLocks.
	ErrNilCallback = errors.New("nil advisory lock callback")
	// ErrEmptyLockKeys indicates no LockKey was provided to WithAdvisoryXactLocks.
	ErrEmptyLockKeys = errors.New("at least one advisory lock key is required")
	// ErrInvalidLockKey indicates a LockKey with an empty namespace or resource.
	ErrInvalidLockKey = errors.New("invalid advisory lock key: namespace and resource are required")
)

// TxExecer is the minimal execution interface satisfied by *sql.Tx, *sql.Conn,
// *sql.DB, and test fakes.
type TxExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

var (
	_ TxExecer = (*sql.Tx)(nil)
	_ TxExecer = (*sql.DB)(nil)
	_ TxExecer = (*sql.Conn)(nil)
)

// PGPoolConfig holds connection pool tuning parameters for PostgreSQL pools.
// Zero values are replaced with safe defaults by Normalized and ApplyPGPoolConfig;
// negative values are rejected.
type PGPoolConfig struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// DefaultPGPoolConfig returns Tollarch's recommended PostgreSQL pool defaults.
func DefaultPGPoolConfig() PGPoolConfig {
	return PGPoolConfig{
		MaxOpenConns:    DefaultMaxOpenConns,
		MaxIdleConns:    DefaultMaxIdleConns,
		ConnMaxLifetime: DefaultConnMaxLifetime,
		ConnMaxIdleTime: DefaultConnMaxIdleTime,
	}
}

// Validate rejects negative connection pool settings.
func (c PGPoolConfig) Validate() error {
	if c.MaxOpenConns < 0 {
		return fmt.Errorf("%w: max_open_conns must be >= 0", ErrInvalidPoolConfig)
	}
	if c.MaxIdleConns < 0 {
		return fmt.Errorf("%w: max_idle_conns must be >= 0", ErrInvalidPoolConfig)
	}
	if c.ConnMaxLifetime < 0 {
		return fmt.Errorf("%w: conn_max_lifetime must be >= 0", ErrInvalidPoolConfig)
	}
	if c.ConnMaxIdleTime < 0 {
		return fmt.Errorf("%w: conn_max_idle_time must be >= 0", ErrInvalidPoolConfig)
	}
	return nil
}

// Normalized validates c, fills zero fields with defaults, and clamps
// MaxIdleConns so it never exceeds MaxOpenConns.
func (c PGPoolConfig) Normalized() (PGPoolConfig, error) {
	if err := c.Validate(); err != nil {
		return PGPoolConfig{}, err
	}
	out := c
	if out.MaxOpenConns == 0 {
		out.MaxOpenConns = DefaultMaxOpenConns
	}
	if out.MaxIdleConns == 0 {
		out.MaxIdleConns = DefaultMaxIdleConns
	}
	if out.ConnMaxLifetime == 0 {
		out.ConnMaxLifetime = DefaultConnMaxLifetime
	}
	if out.ConnMaxIdleTime == 0 {
		out.ConnMaxIdleTime = DefaultConnMaxIdleTime
	}
	if out.MaxIdleConns > out.MaxOpenConns {
		out.MaxIdleConns = out.MaxOpenConns
	}
	return out, nil
}

// ApplyPGPoolConfig validates, normalizes, and applies cfg to pool.
func ApplyPGPoolConfig(pool *sql.DB, cfg PGPoolConfig) error {
	if pool == nil {
		return ErrNilDB
	}
	norm, err := cfg.Normalized()
	if err != nil {
		return err
	}
	pool.SetMaxOpenConns(norm.MaxOpenConns)
	pool.SetMaxIdleConns(norm.MaxIdleConns)
	pool.SetConnMaxLifetime(norm.ConnMaxLifetime)
	pool.SetConnMaxIdleTime(norm.ConnMaxIdleTime)
	return nil
}

// LockKey identifies a logical advisory lock scope (for example,
// {Namespace: "personal", Resource: "u1"} or {Namespace: "dept_pool", Resource: "d1"}).
type LockKey struct {
	Namespace string
	Resource  string
}

// Validate checks that both Namespace and Resource are non-empty.
func (k LockKey) Validate() error {
	if strings.TrimSpace(k.Namespace) == "" || strings.TrimSpace(k.Resource) == "" {
		return ErrInvalidLockKey
	}
	return nil
}

// Key computes the deterministic int64 advisory lock identifier for k.
func (k LockKey) Key() int64 {
	return AdvisoryLockKey(k.Namespace, k.Resource)
}

// SortedAdvisoryLockKeys validates keys, computes their deterministic int64
// advisory lock IDs, and returns them sorted in ascending order with duplicates
// removed to prevent cross-pod deadlocks on multi-scope transactions.
func SortedAdvisoryLockKeys(keys ...LockKey) ([]int64, error) {
	if len(keys) == 0 {
		return nil, ErrEmptyLockKeys
	}
	ids := make([]int64, 0, len(keys))
	for _, k := range keys {
		if err := k.Validate(); err != nil {
			return nil, err
		}
		ids = append(ids, k.Key())
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return ids, nil
}

// WithAdvisoryXactLocks acquires transactional advisory locks in deterministic
// ascending order (deduplicated) before invoking fn.
//
// Under DialectPostgres, each lock key is acquired via
// `SELECT pg_advisory_xact_lock($1)` on exec (typically an active *sql.Tx).
// Under DialectSQLite, lock acquisition is a safe no-op because SQLite already
// serializes writes through a single writer connection; inputs are still
// strictly validated so bugs surface identically across dialects.
func WithAdvisoryXactLocks(
	ctx context.Context,
	d Dialect,
	exec TxExecer,
	keys []LockKey,
	fn func(context.Context) error,
) error {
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
	ids, err := SortedAdvisoryLockKeys(keys...)
	if err != nil {
		return err
	}

	if d.SupportsAdvisoryLock() {
		if exec == nil {
			return ErrNilExecer
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := exec.ExecContext(ctx, advisoryXactLockSQL, id); err != nil {
				return fmt.Errorf("acquire advisory xact lock %d: %w", id, err)
			}
		}
	}

	return fn(ctx)
}

// AcquireMemberLocks takes one transaction lock per key in a single statement:
// exclusive for the keys in write, shared for the keys in read. A key in both is
// taken once, exclusive. All callers get their locks in the same ascending order,
// so they cannot wait for each other in a circle. The locks end with the
// transaction. It does nothing under DialectSQLite, which has one writer.
func AcquireMemberLocks(ctx context.Context, d Dialect, exec TxExecer, write, read []LockKey) error {
	exclusive := make(map[int64]bool, len(write)+len(read))
	for _, k := range read {
		if err := k.Validate(); err != nil {
			return err
		}
		exclusive[k.Key()] = false
	}
	for _, k := range write {
		if err := k.Validate(); err != nil {
			return err
		}
		exclusive[k.Key()] = true
	}
	if len(exclusive) == 0 || !d.SupportsAdvisoryLock() {
		return nil
	}
	if exec == nil {
		return ErrNilExecer
	}
	ids := slices.Sorted(maps.Keys(exclusive))
	modes := make([]bool, len(ids))
	for i, id := range ids {
		modes[i] = exclusive[id]
	}
	// A function scan returns its rows, and so takes the locks, in array order.
	if _, err := exec.ExecContext(ctx, `SELECT CASE WHEN k.exclusive THEN pg_advisory_xact_lock(k.id) ELSE pg_advisory_xact_lock_shared(k.id) END
		FROM unnest($1::bigint[], $2::boolean[]) AS k(id, exclusive)`, ids, modes); err != nil {
		return fmt.Errorf("acquire member locks: %w", err)
	}
	return nil
}
