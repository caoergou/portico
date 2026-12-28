package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGatewayNonTestFilesZeroConcreteSQLiteOrDatabaseSQL enforces #379's architectural
// boundary: internal/gateway production code must depend only on narrow repository
// interfaces, never concrete *access.SQLiteStore or database/sql.
func TestGatewayNonTestFilesZeroConcreteSQLiteOrDatabaseSQL(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Clean(name))
		if err != nil {
			t.Fatalf("ReadFile %s: %v", name, err)
		}
		src := string(raw)
		if strings.Contains(src, "SQLiteStore") {
			t.Errorf("%s still references concrete SQLiteStore", name)
		}
		if strings.Contains(src, `"database/sql"`) {
			t.Errorf("%s still imports database/sql", name)
		}
	}
}
