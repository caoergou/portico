package access

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/db"
)

func TestMigrationV3BillingGroupIDPreservesSQLiteData(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "tollarch.db")

	// Seed a data version 2 database whose columns still carry the old name.
	legacy, err := openSQLiteDB(dir, path, UpgradeOptions{ProgramVersion: "v0.1.0", migrations: []sqliteMigration{}})
	mustUpgrade(t, err)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	kind := "human"
	ledgerGroup, runID, auditGroup := "ledger-group", "run-v2", "audit-group"
	attemptID, err := legacy.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID: "req-v2", UserID: "alice", Capability: "model:managed/chat",
		PrincipalKind: &kind, BillingGroupID: &ledgerGroup, RunID: &runID, CreatedAt: now,
	})
	mustUpgrade(t, err)
	micros := int64(10)
	mustUpgrade(t, legacy.SettleAttempt(ctx, AttemptSettlement{
		ID: attemptID, Status: "ok", Microdollars: &micros, Currency: "USD", PriceSource: "rate_card", SettledAt: now,
	}))
	_, err = legacy.InsertAuditEvent(ctx, AuditEvent{Actor: "alice", Action: "test.write", BillingGroupID: &auditGroup, CreatedAt: now})
	mustUpgrade(t, err)
	_, err = legacy.DB().Exec(`INSERT INTO principals (id, name, created_at, updated_at, billing_group_id) VALUES ('alice', 'Alice', '', '', 'principal-group')`)
	mustUpgrade(t, err)
	_, err = legacy.DB().Exec(`INSERT INTO api_keys (id, user_id, key_hash, created_at, billing_group_id) VALUES ('key-1', 'alice', 'hash-1', '', 'key-group')`)
	mustUpgrade(t, err)
	for _, table := range []string{"principals", "api_keys", "ledger_events", "audit_events"} {
		_, err = legacy.DB().Exec(`ALTER TABLE ` + table + ` RENAME COLUMN billing_group_id TO team_id`)
		mustUpgrade(t, err)
	}
	_, err = legacy.DB().Exec(`UPDATE schema_migrations SET version = 2 WHERE id = 1`)
	mustUpgrade(t, err)
	_, err = legacy.DB().Exec(`PRAGMA user_version = 2`)
	mustUpgrade(t, err)
	mustUpgrade(t, legacy.Close())

	// Starting the current build renames the columns in place and keeps every value.
	current := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeNew})
	if ver, err := current.SQLiteStore().SchemaVersion(); err != nil || ver != TargetSchemaVersion() {
		t.Fatalf("SchemaVersion = (%d, %v), want (%d, nil)", ver, err, TargetSchemaVersion())
	}
	db := current.SQLiteStore().DB()
	for table, want := range map[string]string{
		"principals":    "principal-group",
		"api_keys":      "key-group",
		"ledger_events": "ledger-group",
		"audit_events":  "audit-group",
	} {
		var oldColumns int
		mustUpgrade(t, db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM pragma_table_info('%s') WHERE name = 'team_id'`, table)).Scan(&oldColumns))
		if oldColumns != 0 {
			t.Errorf("%s still has a team_id column", table)
		}
		var got string
		mustUpgrade(t, db.QueryRow(`SELECT billing_group_id FROM `+table+` LIMIT 1`).Scan(&got))
		if got != want {
			t.Errorf("%s billing_group_id = %q, want %q", table, got, want)
		}
	}
	rows, err := current.SQLiteStore().QueryUsageHistory(ctx, UsageFilter{BillingGroupID: ledgerGroup, RunID: runID})
	if err != nil || len(rows) != 1 || rows[0].BillingGroupID == nil || *rows[0].BillingGroupID != ledgerGroup {
		t.Fatalf("QueryUsageHistory after migration = %+v, %v", rows, err)
	}
	audits, err := current.SQLiteStore().QueryAuditEvents(ctx, AuditQuery{Action: "test.write"})
	if err != nil || len(audits) != 1 || audits[0].BillingGroupID == nil || *audits[0].BillingGroupID != auditGroup {
		t.Fatalf("QueryAuditEvents after migration = %+v, %v", audits, err)
	}
}

func TestMigrationV3BillingGroupIDPreservesPostgresData(t *testing.T) {
	ctx := context.Background()
	dsn := postgresAccessTestDSN(t)
	pool, err := db.OpenPostgresPool(dsn, db.PGPoolConfig{})
	mustUpgrade(t, err)
	defer pool.Close()
	mustUpgrade(t, ApplyTargetSchema(ctx, db.DialectPostgres, pool))

	// Reshape the fresh schema into a data version 2 database.
	for _, table := range []string{"principals", "api_keys", "ledger_events", "audit_events"} {
		_, err := pool.ExecContext(ctx, `ALTER TABLE `+table+` RENAME COLUMN billing_group_id TO team_id`)
		mustUpgrade(t, err)
	}
	for _, stmt := range []string{
		`UPDATE schema_migrations SET version = 2 WHERE id = 1`,
		`DELETE FROM tollarch_upgrade_metadata WHERE name = 'minimum_program_3'`,
		`INSERT INTO principals (id, created_at, updated_at, team_id) VALUES ('alice', '', '', 'principal-group')`,
		`INSERT INTO api_keys (id, user_id, key_hash, created_at, team_id) VALUES ('key-1', 'alice', 'hash-1', '', 'key-group')`,
		`INSERT INTO ledger_events (id, request_id, status, created_at, team_id) VALUES ('ledger-1', 'req-1', 'ok', '2026-12-20T10:00:00Z', 'ledger-group')`,
		`INSERT INTO audit_events (id, actor, action, created_at, team_id) VALUES ('audit-1', 'alice', 'test.write', '2026-12-20T10:00:00Z', 'audit-group')`,
	} {
		_, err := pool.ExecContext(ctx, stmt)
		mustUpgrade(t, err)
	}

	mustUpgrade(t, ApplyTargetSchema(ctx, db.DialectPostgres, pool))
	mustUpgrade(t, verifyTargetSchemaVersion(ctx, db.DialectPostgres, pool))
	var version int
	mustUpgrade(t, pool.QueryRowContext(ctx, `SELECT version FROM schema_migrations WHERE id = 1`).Scan(&version))
	if version != TargetSchemaVersion() {
		t.Fatalf("schema version = %d, want %d", version, TargetSchemaVersion())
	}
	for table, want := range map[string]string{
		"principals":    "principal-group",
		"api_keys":      "key-group",
		"ledger_events": "ledger-group",
		"audit_events":  "audit-group",
	} {
		var oldColumns int
		mustUpgrade(t, pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = 'team_id'`, table).Scan(&oldColumns))
		if oldColumns != 0 {
			t.Errorf("%s still has a team_id column", table)
		}
		var got string
		mustUpgrade(t, pool.QueryRowContext(ctx, `SELECT billing_group_id FROM `+table+` LIMIT 1`).Scan(&got))
		if got != want {
			t.Errorf("%s billing_group_id = %q, want %q", table, got, want)
		}
	}
	var minimumRows int
	mustUpgrade(t, pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM tollarch_upgrade_metadata WHERE name = 'minimum_program_3'`).Scan(&minimumRows))
	if minimumRows != 1 {
		t.Fatalf("minimum_program_3 rows = %d, want 1", minimumRows)
	}
}
