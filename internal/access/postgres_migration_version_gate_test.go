package access

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/db"
)

func TestPostgresMigrationsDDLRecordsMinimumProgramAndGatesAlter792(t *testing.T) {
	t.Parallel()
	stmts := postgresMigrationsDDL()
	if len(stmts) != 2 {
		t.Fatalf("expected 2 PostgreSQL v2 migration statements (gated DO block + minimum_program_2 backfill), got %d", len(stmts))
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
}

func TestUpgradeMinimumProgramParityAcrossSQLiteAndPostgres792(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 1. SQLite path: migrate to data version 2, recording minimum_program_2 = "v0.1.0".
	s := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: "v0.1.0"})
	mustUpgrade(t, s.Close())

	// Same ProgramVersion ("v0.1.0", e.g. the withdrawn pre-release that supported only v1)
	// must NOT tell the operator it "requires Tollarch v0.1.0".
	refusedSame, err := openSQLiteDB(dir, "", UpgradeOptions{ProgramVersion: "v0.1.0", migrations: []sqliteMigration{}})
	if refusedSame != nil {
		mustUpgrade(t, refusedSame.Close())
	}
	if err == nil {
		t.Fatal("expected schema version 2 refusal on a version-1 SQLite binary")
	}
	if strings.Contains(err.Error(), "requires Tollarch v0.1.0") {
		t.Fatalf("SQLite refusal must not tell a binary already named v0.1.0 that it requires Tollarch v0.1.0: %v", err)
	}

	// Older ProgramVersion ("v0.0.9") MUST name minimum_program_2 ("requires Tollarch v0.1.0").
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
	_, err = raw.Exec(`
		CREATE TABLE schema_migrations (id INTEGER PRIMARY KEY CHECK (id = 1), version INTEGER NOT NULL CHECK (version > 0));
		INSERT INTO schema_migrations (id, version) VALUES (1, 3);
		CREATE TABLE tollarch_upgrade_metadata (name TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO tollarch_upgrade_metadata (name, value) VALUES ('minimum_program_3', 'v0.1.0');
	`)
	mustUpgrade(t, err)

	pgSameErr := verifyTargetSchemaVersionForProgram(ctx, db.DialectSQLite, raw, "v0.1.0")
	if pgSameErr == nil {
		t.Fatal("expected target schema version 3 refusal")
	}
	if strings.Contains(pgSameErr.Error(), "requires Tollarch v0.1.0") {
		t.Fatalf("target schema refusal must not tell a binary already named v0.1.0 that it requires Tollarch v0.1.0: %v", pgSameErr)
	}

	pgOlderErr := verifyTargetSchemaVersionForProgram(ctx, db.DialectSQLite, raw, "v0.0.9")
	if pgOlderErr == nil || !strings.Contains(pgOlderErr.Error(), "requires Tollarch v0.1.0") {
		t.Fatalf("target schema refusal for older binary v0.0.9 must name minimum Tollarch v0.1.0, got: %v", pgOlderErr)
	}
}
