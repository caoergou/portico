package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHostedSearchConfigDefaultsAndYAML(t *testing.T) {
	dir := t.TempDir()
	loadYAML := func(body string) (*Config, error) {
		p := filepath.Join(dir, "tollarch.yaml")
		base := "listen: \":8080\"\npublic_url: \"http://localhost:8080\"\ndatabase: \"" + filepath.Join(dir, "t.db") + "\"\n"
		if err := os.WriteFile(p, []byte(base+body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}

	for _, env := range []string{
		"TOLLARCH_HOSTED_SEARCH_DEFAULT_CAP",
		"TOLLARCH_HOSTED_SEARCH_MAX_CAP",
		"TOLLARCH_HOSTED_SEARCH_CONTEXT_BUFFER_TOKENS",
		"TOLLARCH_HOSTED_SEARCH_STRICT_ZERO_OVERDRAFT",
	} {
		t.Setenv(env, "")
	}

	var nilCfg *Config
	if nilCfg.HostedSearchMaxCap() != DefaultHostedSearchMaxCap ||
		nilCfg.HostedSearchDefaultCap(0, true) != DefaultHostedSearchCap ||
		nilCfg.HostedSearchDefaultCap(0, false) != DefaultHostedSearchUnboundedCap ||
		nilCfg.HostedSearchDefaultCap(8, true) != 8 ||
		nilCfg.HostedSearchContextBufferTokens() != DefaultHostedSearchContextBuffer ||
		nilCfg.HostedSearchStrictZeroOverdraft() {
		t.Fatalf("unexpected nil Config hosted search defaults")
	}

	def, err := loadYAML("")
	if err != nil {
		t.Fatalf("default Load: %v", err)
	}
	if def.HostedSearchMaxCap() != 20 ||
		def.HostedSearchDefaultCap(0, true) != 8 ||
		def.HostedSearchDefaultCap(0, false) != 10 ||
		def.HostedSearchDefaultCap(8, true) != 8 ||
		def.HostedSearchContextBufferTokens() != 8192 ||
		def.HostedSearchStrictZeroOverdraft() {
		t.Fatalf("unexpected default hosted search config: max=%d defW=%d defU=%d buf=%d strict=%t",
			def.HostedSearchMaxCap(), def.HostedSearchDefaultCap(0, true), def.HostedSearchDefaultCap(0, false),
			def.HostedSearchContextBufferTokens(), def.HostedSearchStrictZeroOverdraft())
	}

	custom, err := loadYAML("hosted_search:\n  default_cap: 4\n  max_cap: 12\n  context_buffer_tokens_per_search: 0\n  strict_zero_overdraft: true\n")
	if err != nil {
		t.Fatalf("custom Load: %v", err)
	}
	if custom.HostedSearchMaxCap() != 12 ||
		custom.HostedSearchDefaultCap(8, true) != 4 ||
		custom.HostedSearchDefaultCap(10, false) != 4 ||
		custom.HostedSearchContextBufferTokens() != 0 ||
		!custom.HostedSearchStrictZeroOverdraft() {
		t.Fatalf("unexpected custom hosted search config: %+v", custom.HostedSearch)
	}

	clamped, err := loadYAML("hosted_search:\n  max_cap: 5\n")
	if err != nil {
		t.Fatalf("clamped Load: %v", err)
	}
	if clamped.HostedSearchMaxCap() != 5 ||
		clamped.HostedSearchDefaultCap(8, true) != 5 ||
		clamped.HostedSearchDefaultCap(10, false) != 5 {
		t.Fatalf("expected rule default to clamp to max_cap=5: got w=%d u=%d",
			clamped.HostedSearchDefaultCap(8, true), clamped.HostedSearchDefaultCap(10, false))
	}

	for _, tc := range []struct {
		name string
		yaml string
	}{
		{"default_cap_zero", "hosted_search:\n  default_cap: 0\n"},
		{"default_cap_neg", "hosted_search:\n  default_cap: -1\n"},
		{"default_cap_gt_default_max", "hosted_search:\n  default_cap: 21\n"},
		{"default_cap_gt_explicit_max", "hosted_search:\n  default_cap: 6\n  max_cap: 5\n"},
		{"max_cap_zero", "hosted_search:\n  max_cap: 0\n"},
		{"max_cap_too_high", "hosted_search:\n  max_cap: 101\n"},
		{"buffer_negative", "hosted_search:\n  context_buffer_tokens_per_search: -1\n"},
		{"buffer_too_high", "hosted_search:\n  context_buffer_tokens_per_search: 262145\n"},
	} {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if cfg, err := loadYAML(tc.yaml); err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.name, cfg.HostedSearch)
			}
		})
	}
}

func TestHostedSearchConfigEnvOverridesAndBuiltin(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "tollarch.yaml")
	base := "listen: \":8080\"\npublic_url: \"http://localhost:8080\"\ndatabase: \"" + filepath.Join(dir, "t.db") + "\"\n" +
		"hosted_search:\n  default_cap: 3\n  max_cap: 10\n  context_buffer_tokens_per_search: 4096\n  strict_zero_overdraft: false\n"
	if err := os.WriteFile(p, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOLLARCH_HOSTED_SEARCH_DEFAULT_CAP", "6")
	t.Setenv("TOLLARCH_HOSTED_SEARCH_MAX_CAP", "15")
	t.Setenv("TOLLARCH_HOSTED_SEARCH_CONTEXT_BUFFER_TOKENS", "16384")
	t.Setenv("TOLLARCH_HOSTED_SEARCH_STRICT_ZERO_OVERDRAFT", "true")

	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("Load with env overrides: %v", err)
	}
	if cfg.HostedSearchDefaultCap(8, true) != 6 ||
		cfg.HostedSearchMaxCap() != 15 ||
		cfg.HostedSearchContextBufferTokens() != 16384 ||
		!cfg.HostedSearchStrictZeroOverdraft() {
		t.Fatalf("env override mismatch: %+v", cfg.HostedSearch)
	}

	for _, name := range []string{"LISTEN", "PUBLIC_URL", "OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "ADMIN_SUB", "SESSION_SECRET", "CATALOG_URL"} {
		t.Setenv("TOLLARCH_"+name, "")
	}
	t.Setenv("TOLLARCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
	bCfg, err := Builtin()
	if err != nil {
		t.Fatalf("Builtin with valid hosted search env: %v", err)
	}
	if bCfg.HostedSearchDefaultCap(8, true) != 6 ||
		bCfg.HostedSearchMaxCap() != 15 ||
		bCfg.HostedSearchContextBufferTokens() != 16384 ||
		!bCfg.HostedSearchStrictZeroOverdraft() {
		t.Fatalf("Builtin hosted search mismatch: %+v", bCfg.HostedSearch)
	}

	for _, tc := range []struct {
		name, defCap, maxCap, buf, strict string
	}{
		{"malformed_def", "eight", "", "", ""},
		{"malformed_max", "", "twenty", "", ""},
		{"malformed_buf", "", "", "large", ""},
		{"malformed_strict", "", "", "", "maybe"},
		{"def_gt_max", "25", "20", "", ""},
		{"max_gt_100", "", "101", "", ""},
		{"buf_neg", "", "", "-5", ""},
		{"buf_gt_max", "", "", "300000", ""},
	} {
		t.Run("invalid_env/"+tc.name, func(t *testing.T) {
			t.Setenv("TOLLARCH_HOSTED_SEARCH_DEFAULT_CAP", tc.defCap)
			t.Setenv("TOLLARCH_HOSTED_SEARCH_MAX_CAP", tc.maxCap)
			t.Setenv("TOLLARCH_HOSTED_SEARCH_CONTEXT_BUFFER_TOKENS", tc.buf)
			t.Setenv("TOLLARCH_HOSTED_SEARCH_STRICT_ZERO_OVERDRAFT", tc.strict)
			if c, err := Builtin(); err == nil {
				t.Fatalf("Builtin accepted invalid env %s: %+v", tc.name, c.HostedSearch)
			}
			if c, err := Load(p); err == nil {
				t.Fatalf("Load accepted invalid env %s: %+v", tc.name, c.HostedSearch)
			}
		})
	}
}
