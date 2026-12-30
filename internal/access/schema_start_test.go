package access

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/db"
)

func TestSchemaStartAfterInitialization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, setup            string
		preflight, initialized int
	}{
		{"empty", "", 0, 1},
		{"tracked-v1", `PRAGMA user_version=1; CREATE TABLE schema_migrations(id, version);
			INSERT INTO schema_migrations VALUES(1, 1)`, 1, 1},
		{"tracked-v2", `PRAGMA user_version=2; CREATE TABLE schema_migrations(id, version);
			INSERT INTO schema_migrations VALUES(1, 2)`, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer, err := db.OpenSQLiteWriter("")
			mustUpgrade(t, err)
			defer writer.Close()
			if tc.setup != "" {
				_, err = writer.Exec(tc.setup)
				mustUpgrade(t, err)
			}
			var calls []int
			step := func(version int) sqliteMigration {
				return sqliteMigration{version, upgradeNew, func(*sql.Tx) error {
					calls = append(calls, version)
					return nil
				}}
			}
			s := &SQLiteStore{db: writer}
			next := tc.initialized + 1
			err = s.applySQLiteMigrations(tc.preflight, []sqliteMigration{step(tc.initialized), step(next)})
			if len(calls) != 1 || calls[0] != next {
				t.Fatalf("selected migrations %v, want [%d]", calls, next)
			}
			mustUpgrade(t, err)
			checkSchemaVersion(t, writer, next)
		})
	}

	t.Run("untracked-positive-refused", func(t *testing.T) {
		writer, err := db.OpenSQLiteWriter("")
		mustUpgrade(t, err)
		defer writer.Close()
		_, err = writer.Exec(`PRAGMA user_version=2`)
		mustUpgrade(t, err)
		s := &SQLiteStore{db: writer}
		if err := s.applySQLiteMigrations(2, nil); err == nil || !strings.Contains(err.Error(), "initialize SQLite data version") {
			t.Fatalf("expected untracked positive version refusal, got %v", err)
		}
	})
}

func TestSchemaStartRejectsBaselineMigration(t *testing.T) {
	t.Parallel()
	s := New(&config.Config{})
	defer s.Close()
	options := UpgradeOptions{migrations: []sqliteMigration{
		{sqliteSchemaVersion, upgradeOld, func(*sql.Tx) error {
			t.Error("called an invalid baseline migration")
			return nil
		}},
	}}
	if err := s.UseStore("", options); err == nil || !strings.Contains(err.Error(), "invalid SQLite migration list") {
		t.Fatalf("expected migration list validation to reject the baseline, got %v", err)
	}
}
