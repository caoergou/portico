package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExchangeRatesLoad(t *testing.T) {
	for _, tc := range []struct {
		value string
		valid bool
	}{{"0.14", true}, {"0", false}, {"-0.1", false}, {".inf", false}, {".nan", false}} {
		t.Run(tc.value, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte("exchange_rates: {CNY: "+tc.value+"}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tc.valid && (err != nil || cfg.ExchangeRates["CNY"] != 0.14) || !tc.valid && err == nil {
				t.Fatalf("config=%+v err=%v", cfg, err)
			}
		})
	}
}

func TestBudgetTimezoneLoad(t *testing.T) {
	for _, tc := range []struct{ name, yaml, want string }{
		{"default", "", "UTC"},
		{"iana", "timezone: Asia/Shanghai\n", "Asia/Shanghai"},
		{"unknown", "timezone: Not/AZone\n", ""},
		{"system local", "timezone: Local\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte("listen: ':8080'\n"+tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tc.want == "" {
				if err == nil {
					t.Fatal("invalid timezone accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			loc, err := cfg.BudgetLocation()
			if err != nil || cfg.Timezone != tc.want || loc.String() != tc.want {
				t.Fatalf("timezone=%q location=%v err=%v", cfg.Timezone, loc, err)
			}
		})
	}
}
