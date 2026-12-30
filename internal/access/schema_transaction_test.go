package access

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/db"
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
		_, err = conn.ExecContext(ctx, `CREATE TABLE tollarch_upgrade_metadata (
			name TEXT PRIMARY KEY, value TEXT NOT NULL CHECK (value = 'original')
		)`)
		mustUpgrade(t, err)
		_, err = conn.ExecContext(ctx, "INSERT INTO tollarch_upgrade_metadata VALUES ('keep', 'original')")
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
		mustUpgrade(t, conn.QueryRowContext(ctx, "SELECT count(*) FROM tollarch_upgrade_metadata WHERE name='keep' AND value='original'").Scan(&count))
		if count != 1 {
			t.Fatal("the pre-existing metadata row changed")
		}
		_, err = conn.ExecContext(ctx, "DROP TABLE tollarch_upgrade_metadata")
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
		mustUpgrade(t, pool.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='tollarch_upgrade_metadata'").Scan(&count))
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

// A rolling restart must serialize with both member and global writes.
// A second connection tries the shared lock without a timing assumption.
func TestPostgresSchemaHoldsStoreLockUntilCommit(t *testing.T) {
	ctx := t.Context()
	pool, err := db.OpenPostgresPool(postgresAccessTestDSN(t), db.PGPoolConfig{MaxOpenConns: 2, MaxIdleConns: 2})
	mustUpgrade(t, err)
	defer pool.Close()
	writer, err := pool.Conn(ctx)
	mustUpgrade(t, err)
	defer writer.Close()
	canWrite := func(want bool) {
		t.Helper()
		var got bool
		mustUpgrade(t, writer.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock_shared($1)", pgWriteLockKey).Scan(&got))
		if got != want {
			t.Fatalf("store lock available to member write = %v, want %v", got, want)
		}
	}
	mustUpgrade(t, ApplyTargetSchema(ctx, db.DialectPostgres, pool))
	canWrite(true)
	tx, err := pool.BeginTx(ctx, nil)
	mustUpgrade(t, err)
	defer tx.Rollback()
	mustUpgrade(t, ApplyTargetSchema(ctx, db.DialectPostgres, tx))
	canWrite(false)
	mustUpgrade(t, tx.Commit())
	canWrite(true)
}

// Even idempotent setup can recreate a table removed by a newer release.
// Check the database after the refusal as well as the error it returned.
func TestNewerTargetBeforeSetup(t *testing.T) {
	for _, d := range []db.Dialect{db.DialectSQLite, db.DialectPostgres} {
		t.Run(d.String(), func(t *testing.T) {
			ctx := t.Context()
			var pool *sql.DB
			var dsn string
			var err error
			countTables := "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'"
			if d == db.DialectPostgres {
				dsn = postgresAccessTestDSN(t)
				pool, err = db.OpenPostgresPool(dsn, db.PGPoolConfig{})
				countTables = "SELECT count(*) FROM information_schema.tables WHERE table_schema=current_schema()"
			} else {
				pool, err = sql.Open("sqlite", ":memory:")
			}
			mustUpgrade(t, err)
			pool.SetMaxOpenConns(1)
			defer pool.Close()
			newer := TargetSchemaVersion() + 1
			for _, stmt := range []string{
				"CREATE TABLE schema_migrations (id INTEGER PRIMARY KEY, version INTEGER NOT NULL)",
				fmt.Sprintf("INSERT INTO schema_migrations VALUES (1, %d)", newer),
				upgradeMetadataDDL,
				fmt.Sprintf("INSERT INTO tollarch_upgrade_metadata VALUES ('minimum_program_%d','v0.2.0')", newer),
			} {
				_, err = pool.ExecContext(ctx, stmt)
				mustUpgrade(t, err)
			}
			check := func(err error, minimum bool) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), "newer than supported version") || strings.Contains(err.Error(), "requires Tollarch v0.2.0") != minimum {
					t.Errorf("expected newer version refusal (include minimum %t), got %v", minimum, err)
				}
				var tables, rows int
				mustUpgrade(t, pool.QueryRowContext(ctx, countTables).Scan(&tables))
				mustUpgrade(t, pool.QueryRowContext(ctx, "SELECT count(*) FROM tollarch_upgrade_metadata").Scan(&rows))
				version, err := db.MigrationVersion(ctx, pool)
				mustUpgrade(t, err)
				if tables != 2 || rows != 1 || version != int64(newer) {
					t.Errorf("setup changed a newer database: tables %d, metadata rows %d, version %d", tables, rows, version)
				}
			}
			// Direct application is the entry point for the migration tool.
			check(ApplyTargetSchema(ctx, d, pool), true)
			_, err = OpenSQLStoreWithDB(ctx, pool, d)
			check(err, true)
			if d == db.DialectPostgres {
				store, err := openPostgresStore(ctx, dsn, db.PGPoolConfig{}, "v0.2.0")
				if store != nil {
					defer store.Close()
				}
				check(err, false)
			}
		})
	}
}
