package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestLegacyVolumePrecedesImageDefaults(t *testing.T) {
	for _, key := range []string{"TOLLARCH_DATA_DIR", "TOLLARCH_DATABASE", "TOLLARCH_DATABASE_URL", "PORTICO_DATABASE", "PORTICO_DATABASE_URL", "DATABASE_URL", "TOLLARCH_METRICS_TOKEN"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	t.Setenv("PORTICO_DATA_DIR", dir)
	t.Setenv("TOLLARCH_IMAGE_DATA_DIR", t.TempDir())
	t.Setenv("PORTICO_METRICS_TOKEN", "fixture")
	f := filepath.Join(dir, "portico.db")
	if err := os.WriteFile(f, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := importLegacySettings(); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Builtin()
	if err != nil || cfg.Database != f || os.Getenv("TOLLARCH_METRICS_TOKEN") != "fixture" {
		t.Fatalf("legacy settings lost: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tollarch.db"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Builtin(); err == nil {
		t.Fatal("ambiguous database selection")
	}
	t.Setenv("TOLLARCH_DATABASE", f)
	cfg, err = config.Builtin()
	if err != nil || cfg.Database != f {
		t.Fatalf("explicit database ignored: %v", err)
	}
	if realGateway("") == "" {
		t.Fatal("demo should refuse the existing data volume")
	}
}
