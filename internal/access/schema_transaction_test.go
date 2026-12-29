package access

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/caoergou/portico/internal/db"
)

// A failure at the end of setup must leave the database as it was before
// startup, including on the connection reserved by a migration tool.
func TestTargetSchemaRollsBackFailedMigration(t *testing.T) {
	check := func(t *testing.T, d db.Dialect, pool *sql.DB, err error) {
		t.Helper()
		mustUpgrade(t, err)
		defer pool.Close()
		ctx := t.Context()
		conn, err := pool.Conn(ctx)
		mustUpgrade(t, err)
		defer conn.Close()
		_, err = conn.ExecContext(ctx, `CREATE TABLE portico_upgrade_metadata (
			name TEXT PRIMARY KEY, value TEXT NOT NULL CHECK (value = 'original')
		)`)
		mustUpgrade(t, err)
		_, err = conn.ExecContext(ctx, "INSERT INTO portico_upgrade_metadata VALUES ('keep', 'original')")
		mustUpgrade(t, err)
		if err := ApplyTargetSchema(ctx, d, conn); err == nil || !strings.Contains(strings.ToLower(err.Error()), "check") {
			t.Fatalf("want a rejected metadata write, got %v", err)
		}
		query := "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('schema_migrations', 'groups', 'api_keys')"
		if d == db.DialectPostgres {
			query = "SELECT count(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name IN ('schema_migrations', 'groups', 'api_keys')"
		}
		var count int
		mustUpgrade(t, conn.QueryRowContext(ctx, query).Scan(&count))
		if count != 0 {
			t.Fatalf("failed migration left %d tables behind", count)
		}
		mustUpgrade(t, conn.QueryRowContext(ctx, "SELECT count(*) FROM portico_upgrade_metadata WHERE name='keep' AND value='original'").Scan(&count))
		if count != 1 {
			t.Fatal("the pre-existing metadata row changed")
		}
		_, err = conn.ExecContext(ctx, "DROP TABLE portico_upgrade_metadata")
		mustUpgrade(t, err)
		mustUpgrade(t, ApplyTargetSchema(ctx, d, conn))
		mustUpgrade(t, verifyTargetSchemaVersion(ctx, d, conn))
	}
	t.Run("SQLite", func(t *testing.T) {
		pool, err := sql.Open("sqlite", ":memory:")
		check(t, db.DialectSQLite, pool, err)
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		pool, err := db.OpenPostgresPool(postgresAccessTestDSN(t), db.PGPoolConfig{})
		check(t, db.DialectPostgres, pool, err)
	})
}

func TestDomainSchemaAndCallerTransaction(t *testing.T) {
	ctx := t.Context()
	pool, err := sql.Open("sqlite", ":memory:")
	mustUpgrade(t, err)
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	// An older table without the indexed column forces the index to fail.
	_, err = pool.Exec("CREATE TABLE principals (id TEXT PRIMARY KEY)")
	mustUpgrade(t, err)
	if err := applyDomainSchema(ctx, db.DialectSQLite, pool); err == nil || !strings.Contains(err.Error(), "primary_billing_group_id") {
		t.Fatalf("want a missing column error, got %v", err)
	}
	checkAbsent := func() {
		t.Helper()
		var count int
		mustUpgrade(t, pool.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='portico_upgrade_metadata'").Scan(&count))
		if count != 0 {
			t.Fatal("schema creation committed a partial result")
		}
	}
	checkAbsent()
	_, err = pool.Exec("DROP TABLE principals")
	mustUpgrade(t, err)
	tx, err := pool.BeginTx(ctx, nil)
	mustUpgrade(t, err)
	defer tx.Rollback()
	mustUpgrade(t, ApplyTargetSchema(ctx, db.DialectSQLite, tx))
	mustUpgrade(t, tx.Rollback())
	checkAbsent()
	mustUpgrade(t, ApplyTargetSchema(ctx, db.DialectSQLite, pool))
	checkSchemaVersion(t, pool, TargetSchemaVersion())
}
