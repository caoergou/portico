package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTrustedProxyLoadAndEnvOverride(t *testing.T) {
	t.Run("default empty", func(t *testing.T) {
		t.Setenv("TOLLARCH_TRUSTED_PROXIES", "")
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("listen: ':8080'\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if len(cfg.TrustedProxies) != 0 || cfg.TrustedProxyPrefixes() != nil {
			t.Fatalf("expected empty trusted proxies, got %v / %v", cfg.TrustedProxies, cfg.TrustedProxyPrefixes())
		}
	})

	t.Run("yaml valid IPs and CIDRs with normalization", func(t *testing.T) {
		t.Setenv("TOLLARCH_TRUSTED_PROXIES", "   ")
		path := filepath.Join(t.TempDir(), "config.yaml")
		yamlBody := strings.Join([]string{
			"listen: ':8080'",
			"trusted_proxies:",
			"  - ' 127.0.0.1 '",
			"  - '10.0.0.5/8'",
			"  - '::1'",
			"  - '2001:db8::1/32'",
			"  - '::ffff:192.168.1.10'",
			"  - '::ffff:172.16.0.0/108'",
			"",
		}, "\n")
		if err := os.WriteFile(path, []byte(yamlBody), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		got := cfg.TrustedProxyPrefixes()
		want := []netip.Prefix{
			netip.MustParsePrefix("127.0.0.1/32"),
			netip.MustParsePrefix("10.0.0.0/8"),
			netip.MustParsePrefix("::1/128"),
			netip.MustParsePrefix("2001:db8::/32"),
			netip.MustParsePrefix("192.168.1.10/32"),
			netip.MustParsePrefix("172.16.0.0/12"),
		}
		if !slices.Equal(got, want) {
			t.Fatalf("TrustedProxyPrefixes() = %v, want %v", got, want)
		}
	})

	t.Run("env overrides yaml and trims blanks", func(t *testing.T) {
		t.Setenv("TOLLARCH_TRUSTED_PROXIES", " 10.0.0.0/8 , , 127.0.0.1 , ::1 , ")
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("listen: ':8080'\ntrusted_proxies: ['192.168.0.0/16']\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		wantRaw := []string{"10.0.0.0/8", "127.0.0.1", "::1"}
		if !slices.Equal(cfg.TrustedProxies, wantRaw) {
			t.Fatalf("TrustedProxies = %v, want %v", cfg.TrustedProxies, wantRaw)
		}
		wantPrefixes := []netip.Prefix{
			netip.MustParsePrefix("10.0.0.0/8"),
			netip.MustParsePrefix("127.0.0.1/32"),
			netip.MustParsePrefix("::1/128"),
		}
		if !slices.Equal(cfg.TrustedProxyPrefixes(), wantPrefixes) {
			t.Fatalf("TrustedProxyPrefixes() = %v, want %v", cfg.TrustedProxyPrefixes(), wantPrefixes)
		}
	})

	t.Run("builtin honors TOLLARCH_TRUSTED_PROXIES", func(t *testing.T) {
		for _, name := range []string{"LISTEN", "PUBLIC_URL", "OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "ADMIN_SUB", "SESSION_SECRET", "CATALOG_URL"} {
			t.Setenv("TOLLARCH_"+name, "")
		}
		t.Setenv("TOLLARCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
		t.Setenv("TOLLARCH_TRUSTED_PROXIES", "127.0.0.1, 172.16.0.0/12")
		cfg, err := Builtin()
		if err != nil {
			t.Fatalf("Builtin failed: %v", err)
		}
		want := []netip.Prefix{
			netip.MustParsePrefix("127.0.0.1/32"),
			netip.MustParsePrefix("172.16.0.0/12"),
		}
		if !slices.Equal(cfg.TrustedProxyPrefixes(), want) {
			t.Fatalf("Builtin TrustedProxyPrefixes() = %v, want %v", cfg.TrustedProxyPrefixes(), want)
		}
	})
}

func TestTrustedProxyRejectInvalidEntries(t *testing.T) {
	// 非法配置必须 fail-closed 拒绝启动（INV-03）。
	invalidCases := []struct {
		name  string
		entry string
	}{
		{"empty item", ""},
		{"whitespace item", "   "},
		{"hostname", "reverse-proxy.internal"},
		{"url", "http://127.0.0.1"},
		{"host and port", "127.0.0.1:8080"},
		{"out of range ipv4", "999.0.0.1"},
		{"ipv4 mask too wide", "10.0.0.0/33"},
		{"ipv6 mask too wide", "::1/129"},
		{"non-numeric mask", "10.0.0.0/abc"},
		{"ipv6 with zone", "fe80::1%eth0"},
	}

	for _, tc := range invalidCases {
		t.Run("yaml/"+tc.name, func(t *testing.T) {
			t.Setenv("TOLLARCH_TRUSTED_PROXIES", "")
			path := filepath.Join(t.TempDir(), "config.yaml")
			body := "listen: ':8080'\ntrusted_proxies:\n  - '127.0.0.1'\n  - '" + tc.entry + "'\n"
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if cfg, err := Load(path); err == nil {
				t.Fatalf("expected error for invalid YAML entry %q, got config %+v", tc.entry, cfg.TrustedProxies)
			}
		})
	}

	for _, envVal := range []string{",", " , , ", "127.0.0.1, bad-proxy", "10.0.0.1/33", "127.0.0.1:8080", "fe80::1%eth0"} {
		t.Run("env/"+envVal, func(t *testing.T) {
			for _, name := range []string{"LISTEN", "PUBLIC_URL", "OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "ADMIN_SUB", "SESSION_SECRET", "CATALOG_URL"} {
				t.Setenv("TOLLARCH_"+name, "")
			}
			t.Setenv("TOLLARCH_DATA_DIR", filepath.Join(t.TempDir(), "data"))
			t.Setenv("TOLLARCH_TRUSTED_PROXIES", envVal)
			if cfg, err := Builtin(); err == nil {
				t.Fatalf("Builtin accepted invalid TOLLARCH_TRUSTED_PROXIES=%q: %+v", envVal, cfg.TrustedProxies)
			}
		})
	}
}

func TestTrustedProxySelfhostManifests(t *testing.T) {
	for path, expected := range map[string]string{
		"../../deploy/selfhost/compose.yaml": `TOLLARCH_TRUSTED_PROXIES: ${TOLLARCH_TRUSTED_PROXIES:-}`,
		"../../deploy/selfhost/.env.example": `TOLLARCH_TRUSTED_PROXIES=`,
	} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), expected) {
			t.Errorf("%s missing %q", path, expected)
		}
	}
}
