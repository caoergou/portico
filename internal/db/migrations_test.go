package db

import "testing"

func TestMigrationVersionSequence(t *testing.T) {
	db := openWriter(t, "")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := InitMigrations(tx, 2); err != nil {
		t.Fatal(err)
	}
	if err := InitMigrations(tx, 1); err == nil {
		t.Fatal("reinitialized an existing version")
	}
	for _, target := range []int{1, 2, 4} {
		if err := AdvanceMigration(tx, target); err == nil {
			t.Fatalf("accepted version 2 -> %d", target)
		}
	}
	if err := AdvanceMigration(tx, 3); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got, err := MigrationVersion(t.Context(), db); err != nil || got != 3 {
		t.Fatalf("version = %d, want 3, err = %v", got, err)
	}
}

func TestMigrationVersionInvalid(t *testing.T) {
	for _, values := range []string{"(2,1)", "(1,NULL)", "(1,-1)", "(1,0)", "(1,1.0)", "(1,'1')", "(1,1),(1,1)"} {
		db := openWriter(t, "")
		if _, err := db.Exec("CREATE TABLE schema_migrations(id, version); INSERT INTO schema_migrations VALUES " + values); err != nil {
			t.Fatal(err)
		}
		if _, err := MigrationVersion(t.Context(), db); err == nil {
			t.Errorf("accepted invalid migration record %s", values)
		}
	}
}
