package access

import (
	"testing"

	"github.com/caoergou/tollarch/internal/db"
)

// An active read is compatible with serving traffic but conflicts with ALTER
// TABLE, even when the column named by ADD COLUMN IF NOT EXISTS already exists.
func TestPostgresRestartWhileReadingLimits(t *testing.T) {
	ctx := t.Context()
	store, err := OpenPostgresStore(ctx, postgresAccessTestDSN(t), db.PGPoolConfig{MaxOpenConns: 2, MaxIdleConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	pool := store.db
	if version, err := db.MigrationVersion(ctx, pool); err != nil || version < 2 || version != int64(TargetSchemaVersion()) {
		t.Fatalf("fresh migration version %d, error %v", version, err)
	}
	replica, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	// Bound lock acquisition only. An idle or busy machine must see the
	// same incompatible lock until the reader releases its transaction.
	if _, err := replica.ExecContext(ctx, "SET lock_timeout = '300ms'"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, query string }{
		{"groups", "SELECT shared_pool_currency FROM groups LIMIT 0"},
		{"api_keys", "SELECT sub_budget_currency FROM api_keys LIMIT 0"},
		{"ledger_events", "SELECT cost_estimated FROM ledger_events LIMIT 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, err := pool.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Rollback()
			if _, err := reader.ExecContext(ctx, tc.query); err != nil {
				t.Fatal(err)
			}
			if err := ApplyTargetSchema(ctx, db.DialectPostgres, replica); err != nil {
				t.Fatalf("starting replica while reading %s: %v", tc.name, err)
			}
			if err := verifyTargetSchemaVersion(ctx, db.DialectPostgres, replica); err != nil {
				t.Fatal(err)
			}
		})
	}
}
