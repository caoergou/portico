package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUploadConfigDefaultsAndYAML(t *testing.T) {
	dir := t.TempDir()
	loadYAML := func(body string) (*Config, error) {
		p := filepath.Join(dir, "tollarch.yaml")
		base := "listen: \":8080\"\npublic_url: \"http://localhost:8080\"\ndatabase: \"" + filepath.Join(dir, "t.db") + "\"\n"
		if err := os.WriteFile(p, []byte(base+body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}

	t.Setenv("TOLLARCH_UPLOAD_MIN_BYTES_PER_SEC", "")
	t.Setenv("TOLLARCH_UPLOAD_MAX_DURATION", "")

	var nilCfg *Config
	if nilCfg.UploadMinBytesPerSec() != DefaultUploadMinBytesPerSec ||
		nilCfg.UploadMaxDuration() != DefaultUploadMaxDuration ||
		nilCfg.HasExplicitUploadPolicy() {
		t.Fatalf("unexpected nil Config upload defaults")
	}

	def, err := loadYAML("")
	if err != nil {
		t.Fatalf("default Load: %v", err)
	}
	if def.UploadMinBytesPerSec() != DefaultUploadMinBytesPerSec ||
		def.UploadMaxDuration() != DefaultUploadMaxDuration ||
		def.HasExplicitUploadPolicy() {
		t.Fatalf("unexpected default upload policy: rate=%d max=%v explicit=%v", def.UploadMinBytesPerSec(), def.UploadMaxDuration(), def.HasExplicitUploadPolicy())
	}

	custom, err := loadYAML("upload:\n  min_bytes_per_sec: 10240\n  max_duration: 5m\n")
	if err != nil {
		t.Fatalf("custom Load: %v", err)
	}
	if custom.UploadMinBytesPerSec() != 10240 || custom.UploadMaxDuration() != 5*time.Minute || !custom.HasExplicitUploadPolicy() {
		t.Fatalf("unexpected custom upload policy: rate=%d max=%v explicit=%v", custom.UploadMinBytesPerSec(), custom.UploadMaxDuration(), custom.HasExplicitUploadPolicy())
	}

	for _, tc := range []struct {
		name string
		yaml string
	}{
		{"rate_zero", "upload:\n  min_bytes_per_sec: 0\n"},
		{"rate_too_low", "upload:\n  min_bytes_per_sec: 1023\n"},
		{"rate_too_high", "upload:\n  min_bytes_per_sec: 104857601\n"},
		{"max_bad_syntax", "upload:\n  max_duration: forever\n"},
		{"max_too_short", "upload:\n  max_duration: 4s\n"},
		{"max_too_long", "upload:\n  max_duration: 61m\n"},
		{"max_negative", "upload:\n  max_duration: -10s\n"},
	} {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if cfg, err := loadYAML(tc.yaml); err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.name, cfg.Upload)
			}
		})
	}
}

func TestUploadConfigEnvOverridesAndBuiltin(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tollarch.yaml")
	if err := os.WriteFile(p, []byte("listen: \":8080\"\npublic_url: \"http://localhost:8080\"\ndatabase: \""+filepath.Join(dir, "t.db")+"\"\nupload:\n  min_bytes_per_sec: 2048\n  max_duration: 2m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOLLARCH_UPLOAD_MIN_BYTES_PER_SEC", "8192")
	t.Setenv("TOLLARCH_UPLOAD_MAX_DURATION", "10m")

	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load with env overrides: %v", err)
	}
	if cfg.UploadMinBytesPerSec() != 8192 || cfg.UploadMaxDuration() != 10*time.Minute || !cfg.HasExplicitUploadPolicy() {
		t.Fatalf("env override mismatch: rate=%d max=%v", cfg.UploadMinBytesPerSec(), cfg.UploadMaxDuration())
	}

	for _, name := range []string{"LISTEN", "PUBLIC_URL", "OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "ADMIN_SUB", "SESSION_SECRET", "CATALOG_URL"} {
		t.Setenv("TOLLARCH_"+name, "")
	}
	t.Setenv("TOLLARCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
	bCfg, err := Builtin()
	if err != nil {
		t.Fatalf("Builtin with valid upload env: %v", err)
	}
	if bCfg.UploadMinBytesPerSec() != 8192 || bCfg.UploadMaxDuration() != 10*time.Minute {
		t.Fatalf("Builtin upload mismatch: rate=%d max=%v", bCfg.UploadMinBytesPerSec(), bCfg.UploadMaxDuration())
	}

	for _, tc := range []struct {
		name, rate, max string
	}{
		{"malformed_rate", "fast", ""},
		{"low_rate", "512", ""},
		{"high_rate", "200000000", ""},
		{"malformed_duration", "", "slow"},
		{"short_duration", "", "1s"},
		{"long_duration", "", "2h"},
	} {
		t.Run("invalid_env/"+tc.name, func(t *testing.T) {
			t.Setenv("TOLLARCH_UPLOAD_MIN_BYTES_PER_SEC", tc.rate)
			t.Setenv("TOLLARCH_UPLOAD_MAX_DURATION", tc.max)
			if c, err := Builtin(); err == nil {
				t.Fatalf("Builtin accepted invalid env %s: %+v", tc.name, c.Upload)
			}
			if c, err := Load(p); err == nil {
				t.Fatalf("Load accepted invalid env %s: %+v", tc.name, c.Upload)
			}
		})
	}
}

func TestUploadSelfhostManifests(t *testing.T) {
	checks := map[string][]string{
		"../../deploy/selfhost/compose.yaml": {
			`TOLLARCH_UPLOAD_MIN_BYTES_PER_SEC: ${TOLLARCH_UPLOAD_MIN_BYTES_PER_SEC:-}`,
			`TOLLARCH_UPLOAD_MAX_DURATION: ${TOLLARCH_UPLOAD_MAX_DURATION:-}`,
		},
		"../../deploy/selfhost/.env.example": {
			`TOLLARCH_UPLOAD_MIN_BYTES_PER_SEC=4096`,
			`TOLLARCH_UPLOAD_MAX_DURATION=15m`,
		},
	}
	for path, needles := range checks {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, needle := range needles {
			if !strings.Contains(text, needle) {
				t.Errorf("%s missing %q", path, needle)
			}
		}
	}
}
