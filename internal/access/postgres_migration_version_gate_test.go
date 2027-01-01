package access

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/db"
)

func TestPostgresMigrationsDDLRecordsMinimumProgramAndGatesAlter792(t *testing.T) {
	t.Parallel()
	stmts := postgresMigrationsDDL()
	if len(stmts) != 6 {
		t.Fatalf("expected 6 PostgreSQL migration statements (v2 through v4 gated DO blocks + minimum_program backfills), got %d", len(stmts))
	}
	if !strings.Contains(stmts[0], "IF (SELECT version FROM schema_migrations WHERE id = 1) = 1 THEN") {
		t.Fatalf("expected version-1 guard before ALTER TABLE in postgresMigrationsDDL[0], got:\n%s", stmts[0])
	}
	if !strings.Contains(stmts[0], "'minimum_program_2', 'v0.1.0'") {
		t.Fatalf("expected minimum_program_2 recorded in v2 DO block, got:\n%s", stmts[0])
	}
	if strings.Contains(strings.ToUpper(stmts[1]), "ALTER TABLE") || !strings.Contains(stmts[1], "ON CONFLICT (name) DO NOTHING") {
		t.Fatalf("expected DML-only minimum_program_2 backfill in postgresMigrationsDDL[1], got:\n%s", stmts[1])
	}
	if !strings.Contains(stmts[2], "IF (SELECT version FROM schema_migrations WHERE id = 1) = 2 THEN") ||
		!strings.Contains(stmts[2], "RENAME COLUMN team_id TO billing_group_id") ||
		!strings.Contains(stmts[2], "'minimum_program_3', 'v0.1.0'") {
		t.Fatalf("expected version-2 guard, column rename and minimum_program_3 in postgresMigrationsDDL[2], got:\n%s", stmts[2])
	}
	if strings.Contains(strings.ToUpper(stmts[3]), "ALTER TABLE") || !strings.Contains(stmts[3], "ON CONFLICT (name) DO NOTHING") {
		t.Fatalf("expected DML-only minimum_program_3 backfill in postgresMigrationsDDL[3], got:\n%s", stmts[3])
	}
	gate := strings.Index(stmts[4], "IF (SELECT version FROM schema_migrations WHERE id = 1) = 3 THEN")
	alter := strings.Index(stmts[4], "ALTER TABLE ledger_events ADD COLUMN IF NOT EXISTS cost_estimated")
	advance := strings.Index(stmts[4], "UPDATE schema_migrations SET version = 4 WHERE id = 1 AND version = 3")
	if gate < 0 || alter <= gate || advance <= alter || advance >= strings.Index(stmts[4], "END IF;") ||
		!strings.Contains(stmts[4], "'minimum_program_4', 'v0.1.0'") {
		t.Fatalf("expected version-3 guard, ledger column and minimum_program_4 in postgresMigrationsDDL[4], got:\n%s", stmts[4])
	}
	if strings.Contains(strings.ToUpper(stmts[5]), "ALTER TABLE") || !strings.Contains(stmts[5], "'minimum_program_4', 'v0.1.0'") ||
		!strings.Contains(stmts[5], "ON CONFLICT (name) DO NOTHING") {
		t.Fatalf("expected DML-only minimum_program_4 backfill in postgresMigrationsDDL[5], got:\n%s", stmts[5])
	}
}

func TestUpgradeMinimumProgramParityAcrossSQLiteAndPostgres792(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 1. SQLite path: migrate to the latest data version, recording minimum_program_4 = "v0.1.0".
	s := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: "v0.1.0"})
	mustUpgrade(t, s.Close())

	// Same ProgramVersion ("v0.1.0", e.g. the withdrawn pre-release that supported only v1)
	// must NOT tell the operator it "requires Tollarch v0.1.0".
	refusedSame, err := openSQLiteDB(dir, "", UpgradeOptions{ProgramVersion: "v0.1.0", migrations: []sqliteMigration{}})
	if refusedSame != nil {
		mustUpgrade(t, refusedSame.Close())
	}
	if err == nil {
		t.Fatal("expected schema version 4 refusal on a version-1 SQLite binary")
	}
	if strings.Contains(err.Error(), "requires Tollarch v0.1.0") {
		t.Fatalf("SQLite refusal must not tell a binary already named v0.1.0 that it requires Tollarch v0.1.0: %v", err)
	}

	// Older ProgramVersion ("v0.0.9") MUST name minimum_program_4 ("requires Tollarch v0.1.0").
	refusedOlder, err := openSQLiteDB(dir, "", UpgradeOptions{ProgramVersion: "v0.0.9", migrations: []sqliteMigration{}})
	if refusedOlder != nil {
		mustUpgrade(t, refusedOlder.Close())
	}
	if err == nil || !strings.Contains(err.Error(), "requires Tollarch v0.1.0") {
		t.Fatalf("SQLite refusal for older binary v0.0.9 must name minimum Tollarch v0.1.0, got: %v", err)
	}

	// 2. PostgreSQL sibling path (INV-13): verifyTargetSchemaVersionForProgram honors the exact same rule.
	ctx := context.Background()
	raw, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "pg_ver.db"))
	mustUpgrade(t, err)
	defer raw.Close()
	newer := TargetSchemaVersion() + 1
	_, err = raw.Exec(`CREATE TABLE schema_migrations (id INTEGER PRIMARY KEY CHECK (id = 1), version INTEGER NOT NULL CHECK (version > 0))`)
	mustUpgrade(t, err)
	_, err = raw.Exec(`INSERT INTO schema_migrations (id, version) VALUES (1, ?)`, newer)
	mustUpgrade(t, err)
	_, err = raw.Exec(`CREATE TABLE tollarch_upgrade_metadata (name TEXT PRIMARY KEY, value TEXT NOT NULL)`)
	mustUpgrade(t, err)
	_, err = raw.Exec(`INSERT INTO tollarch_upgrade_metadata (name, value) VALUES (?, 'v0.1.0')`, fmt.Sprintf("minimum_program_%d", newer))
	mustUpgrade(t, err)

	pgSameErr := verifyTargetSchemaVersionForProgram(ctx, db.DialectSQLite, raw, "v0.1.0")
	if pgSameErr == nil {
		t.Fatalf("expected target schema version %d refusal", newer)
	}
	if strings.Contains(pgSameErr.Error(), "requires Tollarch v0.1.0") {
		t.Fatalf("target schema refusal must not tell a binary already named v0.1.0 that it requires Tollarch v0.1.0: %v", pgSameErr)
	}

	pgOlderErr := verifyTargetSchemaVersionForProgram(ctx, db.DialectSQLite, raw, "v0.0.9")
	if pgOlderErr == nil || !strings.Contains(pgOlderErr.Error(), "requires Tollarch v0.1.0") {
		t.Fatalf("target schema refusal for older binary v0.0.9 must name minimum Tollarch v0.1.0, got: %v", pgOlderErr)
	}
}
