package access

import (
	"fmt"
	"hash/crc32"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreRenameKeyKeepsOriginalChecksum(t *testing.T) {
	body := "ptc_" + strings.Repeat("a1", 16)
	token := fmt.Sprintf("%s%08x", body, crc32.ChecksumIEEE([]byte(body)))
	if !ValidateKeyFormat(token) || ValidateKeyFormat(KeyPrefix+token[4:]) {
		t.Fatal("the checksum must cover the original prefix")
	}
	key, _, err := GeneratePersonalKey()
	if err != nil || !strings.HasPrefix(key, "tla_") || !ValidateKeyFormat(key) {
		t.Fatal("new personal key format")
	}
}

func TestUpgradePreRenameSQLite(t *testing.T) {
	checkUpgradePreRename(t, filepath.Join(t.TempDir(), "portico.db"))
}
func TestPostgresUpgradePreRename(t *testing.T) { checkUpgradePreRename(t, postgresAccessTestDSN(t)) }
func checkUpgradePreRename(t *testing.T, path string) {
	t.Helper()
	st, err := openStore(path, UpgradeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.close()
	for _, stmt := range []string{
		"INSERT INTO tollarch_upgrade_metadata(name,value) VALUES('sample','before')",
		"ALTER TABLE tollarch_upgrade_metadata RENAME TO portico_upgrade_metadata",
	} {
		if _, err := st.sql.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		after, err := openStore(path, UpgradeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer after.close()
		var value string
		err = after.sql.db.QueryRow("SELECT value FROM tollarch_upgrade_metadata WHERE name='sample'").Scan(&value)
		if err != nil || value != "before" {
			t.Fatalf("lost earlier upgrade history: %v", err)
		}
		if err := after.close(); err != nil {
			t.Fatal(err)
		}
	}
}
