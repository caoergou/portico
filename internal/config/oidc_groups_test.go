package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOIDCGroupConfig(t *testing.T) {
	const base = `profile: selfhost
public_url: https://portal.example.test
database: tollarch.db
oidc:
  issuer: https://idp.example.test
  client_id: tollarch
  client_secret: FAKE-TEST-MARKER
`
	for _, tc := range []struct{ name, settings, wantErr string }{
		{"non_sub_user_claim_admin", "  user_claim: en_name\n  groups_claim: groups\n  admin_groups: [platform_admin]\n  group_map: {employee: staff}\n  scopes: [openid, profile, email, groups]\n", ""},
		{"legacy_admin_subject_requires_sub", "  user_claim: en_name\n  admin_subject: fake-subject\n", "oidc.admin_subject requires user_claim: sub"},
		{"legacy_selfhost_requires_sub", "  user_claim: en_name\n", "selfhost requires a complete OIDC client and subject claim"},
		{"unknown_target", "  user_claim: sub\n  groups_claim: groups\n  group_map: {employee: unknown}\n", "oidc.group_map refers to an unknown Tollarch group"},
		{"missing_openid", "  user_claim: sub\n  scopes: [profile, groups]\n", "oidc.scopes requires openid"},
		{"map_wildcard", "  user_claim: sub\n  groups_claim: groups\n  group_map: {'*': staff}\n", "oidc.group_map requires nonempty names without wildcards"},
		{"map_target_wildcard", "  user_claim: sub\n  groups_claim: groups\n  group_map: {employee: 'staff*'}\n", "oidc.group_map requires nonempty names without wildcards"},
		{"admin_wildcard", "  user_claim: sub\n  groups_claim: groups\n  admin_groups: ['platform_*']\n", "oidc.admin_groups requires nonempty names without wildcards"},
		{"map_requires_claim", "  user_claim: sub\n  group_map: {employee: staff}\n", "require oidc.groups_claim"},
		{"admins_require_claim", "  user_claim: sub\n  admin_groups: [platform_admin]\n", "require oidc.groups_claim"},
		{"conflicting_admin_subject", "  user_claim: en_name\n  groups_claim: groups\n  admin_groups: [platform_admin]\n  admin_subject: fake-subject\n", "oidc.admin_subject requires user_claim: sub"},
		{"no_config_unchanged", "  user_claim: sub\n  admin_subject: fake-subject\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "tollarch.yaml")
			if err := os.WriteFile(path, []byte(base+tc.settings+"groups: {staff: {}}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("validate = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "non_sub_user_claim_admin" {
				o := cfg.OIDC
				if o.UserClaim != "en_name" || o.GroupsClaim != "groups" || o.GroupMap["employee"] != "staff" ||
					!slices.Equal(o.AdminGroups, []string{"platform_admin"}) || !slices.Equal(o.Scopes, []string{"openid", "profile", "email", "groups"}) {
					t.Fatal("OIDC settings were not loaded")
				}
			}
		})
	}
}
