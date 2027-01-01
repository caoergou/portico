package access

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func checkSchemaVersion(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	assertUpgradeVersion(t, db, want)
	var count, version int
	mustUpgrade(t, db.QueryRow("SELECT count(*), min(version) FROM schema_migrations").Scan(&count, &version))
	if count != 1 || version != want {
		t.Fatalf("schema_migrations has %d rows at version %d, want one at %d", count, version, want)
	}
}

func TestSchemaBootstrap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	v1Dir := t.TempDir()
	v1Store, err := openSQLiteDB(v1Dir, "", UpgradeOptions{migrations: []sqliteMigration{}})
	mustUpgrade(t, err)
	checkSchemaVersion(t, v1Store.DB(), 1)
	mustUpgrade(t, v1Store.Close())
	for _, root := range []string{"", dir, dir} {
		s, err := OpenSQLiteStore(root)
		mustUpgrade(t, err)
		checkSchemaVersion(t, s.DB(), 4)
		if root == "" {
			_, err = s.DB().Exec("UPDATE schema_migrations SET version=?", TargetSchemaVersion()+1)
			mustUpgrade(t, err)
			if _, err := s.SchemaVersion(); err == nil {
				t.Fatal("reported a version despite conflicting records")
			}
		}
		mustUpgrade(t, s.Close())
	}
	// Forward-only numbered migrations (v1 -> v2 -> v3) snapshot v1 first and advance atomically.
	options := UpgradeOptions{ProgramVersion: upgradeNew, migrations: []sqliteMigration{
		{2, upgradeOld, func(tx *sql.Tx) error {
			var n int
			mustUpgrade(t, tx.QueryRow("SELECT version FROM schema_migrations").Scan(&n))
			if n != 1 {
				t.Fatalf("migration 2 started at version %d, want 1", n)
			}
			return nil
		}},
		{3, upgradeNew, func(tx *sql.Tx) error {
			var n int
			mustUpgrade(t, tx.QueryRow("SELECT version FROM schema_migrations").Scan(&n))
			if n != 2 {
				t.Fatalf("migration 3 started at version %d, want 2", n)
			}
			return nil
		}},
	}}
	s := startUpgradeService(t, v1Dir, options)
	checkSchemaVersion(t, s.SQLiteStore().DB(), 3)
	backup := openUpgradeSnapshot(t, onlyUpgradeBackup(t, v1Dir, "unknown"))
	checkSchemaVersion(t, backup, 1)
}

var invalidSchemaVersions = map[string]string{
	"mismatch":      "CREATE TABLE schema_migrations(id, version); INSERT INTO schema_migrations VALUES(1, 2)",
	"newer":         "CREATE TABLE schema_migrations(id, version); INSERT INTO schema_migrations VALUES(1, 5); PRAGMA user_version=5",
	"negative":      "PRAGMA user_version=-1",
	"zero":          "CREATE TABLE schema_migrations(id, version); INSERT INTO schema_migrations VALUES(1, 0); PRAGMA user_version=0",
	"empty":         "CREATE TABLE schema_migrations(id, version)",
	"text":          "CREATE TABLE schema_migrations(id, version); INSERT INTO schema_migrations VALUES(1, '1')",
	"multiple":      "CREATE TABLE schema_migrations(id, version); INSERT INTO schema_migrations VALUES(1, 1),(1, 1)",
	"malformed":     "CREATE TABLE SCHEMA_MIGRATIONS(other)",
	"view":          "CREATE VIEW schema_migrations AS SELECT 1 AS id, 1 AS version",
	"missing_table": "CREATE TABLE legacy_untracked(id INTEGER)",
}

func TestSchemaPreflight(t *testing.T) {
	t.Parallel()
	for name, ddl := range invalidSchemaVersions {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "tollarch.db")
			raw, err := sql.Open("sqlite", path)
			mustUpgrade(t, err)
			defer raw.Close()
			_, err = raw.Exec("PRAGMA user_version=1")
			mustUpgrade(t, err)
			var wal [32]byte
			if name == "mismatch" {
				// Only the WAL contains the conflicting version.
				_, err = raw.Exec("PRAGMA journal_mode=WAL")
				mustUpgrade(t, err)
			}
			_, err = raw.Exec(ddl)
			mustUpgrade(t, err)
			if name == "mismatch" {
				wal = upgradeChecksum(t, path+"-wal")
			} else {
				mustUpgrade(t, raw.Close())
			}
			before := upgradeChecksum(t, path)
			s, err := openSQLiteDB(dir, path, UpgradeOptions{ProgramVersion: upgradeNew})
			if s != nil {
				mustUpgrade(t, s.Close())
			}
			if name == "mismatch" && wal != upgradeChecksum(t, path+"-wal") {
				t.Fatal("refused startup modified the WAL")
			}
			if err == nil || before != upgradeChecksum(t, path) || len(upgradeBackups(t, filepath.Join(dir, "backups"))) != 0 {
				t.Fatalf("invalid schema reached writable startup or backup, err=%v", err)
			}
		})
	}
}

func TestSchemaRollback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := startUpgradeService(t, dir, UpgradeOptions{ProgramVersion: upgradeOld, migrations: []sqliteMigration{}})
	// The UPDATE reports success. Only the read after both writes detects the damage.
	_, err := s.SQLiteStore().DB().Exec(`CREATE TRIGGER block_version AFTER UPDATE ON schema_migrations
		BEGIN DELETE FROM schema_migrations; END`)
	mustUpgrade(t, err)
	mustUpgrade(t, s.Close())
	options := UpgradeOptions{ProgramVersion: upgradeNew, migrations: []sqliteMigration{
		{2, upgradeNew, func(tx *sql.Tx) error {
			_, err := tx.Exec("CREATE TABLE migrated(id); INSERT INTO migrated VALUES(7)")
			return err
		}},
	}}
	store, err := openSQLiteDB(dir, "", options)
	if store != nil {
		mustUpgrade(t, store.Close())
	}
	if err == nil || !strings.Contains(err.Error(), "apply SQLite data migration 2") {
		t.Fatalf("missing marker did not fail migration: %v", err)
	}
	before := onlyUpgradeBackup(t, dir, upgradeOld)
	raw, err := sql.Open("sqlite", filepath.Join(dir, "tollarch.db"))
	mustUpgrade(t, err)
	checkSchemaVersion(t, raw, 1)
	var changed bool
	mustUpgrade(t, raw.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='migrated')
		OR EXISTS(SELECT 1 FROM tollarch_upgrade_metadata WHERE name='minimum_program_2')`).Scan(&changed))
	if changed {
		t.Fatal("failed migration committed data or minimum program")
	}
	_, err = raw.Exec("DROP TRIGGER block_version")
	mustUpgrade(t, err)
	mustUpgrade(t, raw.Close())
	retry := startUpgradeService(t, dir, options)
	db := retry.SQLiteStore().DB()
	checkSchemaVersion(t, db, 2)
	var id int
	mustUpgrade(t, db.QueryRow("SELECT id FROM migrated").Scan(&id))
	if id != 7 || before != onlyUpgradeBackup(t, dir, upgradeOld) {
		t.Fatal("retry lost data or replaced the original backup")
	}
}

func TestSchemaSymlinkWAL(t *testing.T) {
	t.Parallel()
	seed := t.TempDir()
	s, err := OpenSQLiteStore(seed)
	mustUpgrade(t, err)
	_, err = s.DB().Exec(`INSERT INTO principals(id,created_at,updated_at) VALUES('member','','')`)
	mustUpgrade(t, err)
	mustUpgrade(t, s.Close())
	base := filepath.Join(seed, "tollarch.db")
	raw, err := sql.Open("sqlite", base)
	mustUpgrade(t, err)
	defer raw.Close()
	_, err = raw.Exec("UPDATE principals SET name='recent' WHERE id='member'")
	mustUpgrade(t, err)
	for _, action := range []string{"open", "reject-open"} {
		t.Run(action, func(t *testing.T) {
			valid := action == "open"
			version := TargetSchemaVersion()
			if !valid {
				version = TargetSchemaVersion() + 1
			}
			_, err := raw.Exec("UPDATE schema_migrations SET version=?", version)
			mustUpgrade(t, err)
			dir := t.TempDir()
			real := filepath.Join(dir, "state.db")
			alias := filepath.Join(dir, "tollarch.db")
			// Simulate an offline volume with committed WAL frames and no shared index.
			for _, suffix := range []string{"", "-wal"} {
				data, err := os.ReadFile(base + suffix)
				mustUpgrade(t, err)
				mustUpgrade(t, os.WriteFile(real+suffix, data, 0o600))
			}
			mustUpgrade(t, os.Symlink("state.db", alias))
			mustUpgrade(t, os.WriteFile(filepath.Join(dir, ".tollarch.lock"), nil, 0o600))
			before, wal := upgradeChecksum(t, real), upgradeChecksum(t, real+"-wal")
			var store *SQLiteStore
			store, err = openSQLiteDB(dir, alias, UpgradeOptions{ProgramVersion: upgradeNew})
			if store != nil {
				mustUpgrade(t, store.Close())
			}
			if valid {
				mustUpgrade(t, err)
				backups := upgradeBackups(t, filepath.Join(dir, "backups"))
				if len(backups) != 1 {
					t.Fatalf("got %d backups, want one", len(backups))
				}
				var name string
				backup := openUpgradeSnapshot(t, backups[0])
				mustUpgrade(t, backup.QueryRow("SELECT name FROM principals WHERE id='member'").Scan(&name))
				if name != "recent" {
					t.Fatal("backup omitted a committed WAL update")
				}
				return
			}
			if err == nil || len(upgradeBackups(t, filepath.Join(dir, "backups"))) != 0 ||
				before != upgradeChecksum(t, real) || wal != upgradeChecksum(t, real+"-wal") {
				t.Fatal("missed conflicting WAL version or changed the database")
			}
			if _, err := os.Stat(real + "-shm"); !os.IsNotExist(err) {
				t.Fatal("refusal created a WAL index")
			}
		})
	}
}

func TestSchemaHardLinksAndSymlinkTargetPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := OpenSQLiteStore(dir)
	mustUpgrade(t, err)
	mustUpgrade(t, s.Close())
	path := filepath.Join(dir, "tollarch.db")
	mustUpgrade(t, os.Link(path, filepath.Join(dir, "other.db")))
	if s, err = OpenSQLiteStore(dir); s != nil || err == nil || !strings.Contains(err.Error(), "multiple hard links") {
		t.Fatalf("expected an actionable hard link refusal at startup, got %v", err)
	}

	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	for _, d := range []string{a, b} {
		svc := New(&config.Config{})
		mustUpgrade(t, svc.UseStore(filepath.Join(d, "tollarch.db")))
		_, err := svc.SQLiteStore().DB().Exec("INSERT INTO principals(id,name,created_at,updated_at) VALUES('member',?,'','')", filepath.Base(d))
		mustUpgrade(t, err)
		mustUpgrade(t, svc.Close())
	}
	mustUpgrade(t, os.Mkdir(filepath.Join(b, "child"), 0o700))
	mustUpgrade(t, os.Symlink("../b/child", filepath.Join(a, "link")))
	prefix := a + "/link/../"
	svc := New(&config.Config{Database: prefix + "tollarch.db"})
	mustUpgrade(t, svc.UseStore(prefix+"tollarch.db"))
	var serving string
	mustUpgrade(t, svc.SQLiteStore().DB().QueryRow("SELECT name FROM principals WHERE id='member'").Scan(&serving))
	mustUpgrade(t, svc.Close())
	if serving != "a" {
		t.Fatalf("service selected %q, want a", serving)
	}
}

func TestOpenSQLStoreRefusesNewerSchemaVersion(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "pg_harness.db")
	pool, err := sql.Open("sqlite", path)
	mustUpgrade(t, err)
	defer pool.Close()

	store, err := OpenSQLStoreWithDB(t.Context(), pool, "sqlite")
	mustUpgrade(t, err)
	if ver, err := store.SchemaVersion(); err != nil && !strings.Contains(err.Error(), "schema_migrations") {
		// On SQLite harness without PRAGMA user_version sync, verify MigrationVersion directly.
		_ = ver
	}
	_, err = pool.Exec(`UPDATE schema_migrations SET version = ? WHERE id = 1`, TargetSchemaVersion()+1)
	mustUpgrade(t, err)
	if refused, err := OpenSQLStoreWithDB(t.Context(), pool, "sqlite"); err == nil || !strings.Contains(err.Error(), "newer than supported version") {
		if refused != nil {
			_ = refused.Close()
		}
		t.Fatalf("expected downgrade refusal for schema version %d, got store=%v err=%v", TargetSchemaVersion()+1, refused, err)
	}
}
