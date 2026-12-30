package access

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func identitySyncConfig() *config.Config {
	return &config.Config{
		OIDC: &config.OIDC{UserClaim: "en_name", GroupsClaim: "groups",
			GroupMap:    map[string]string{"employee": "staff", "project": "pilot", "default-team": "members", "*": "staff"},
			AdminGroups: []string{"platform_admin", "platform_*"}},
		Users: map[string]config.User{"manual-user": {Groups: []string{"pilot"}}},
		Groups: map[string]config.Group{
			"staff": {Allow: []string{"model:test/echo"}}, "pilot": {}, "members": {}, "legacy-admin": {Admin: true},
		},
	}
}

func openIdentityTestStore(t *testing.T, cfg *config.Config, path string) *Service {
	t.Helper()
	s := New(cfg)
	if err := s.UseStore(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOIDCIdentitySync(t *testing.T) {
	parent := t
	cfg := identitySyncConfig()
	path := filepath.Join(t.TempDir(), "tollarch.db")
	s := openIdentityTestStore(t, cfg, path)
	ctx := context.Background()
	const user = "manual-user"
	sync := func(t *testing.T, user string, defaults, claims []string) {
		t.Helper()
		if ok, err := s.SyncOIDCIdentity(ctx, user, "", "", defaults, claims, "test-request"); !ok || err != nil {
			t.Fatalf("sync = %v, %v", ok, err)
		}
	}
	check := func(t *testing.T, user string, groups []string, admin bool) {
		t.Helper()
		p, err := s.PrincipalFor(user)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(p.Groups, groups) || p.Admin != admin {
			t.Fatalf("groups = %v, admin = %v; want %v, %v", p.Groups, p.Admin, groups, admin)
		}
	}
	t.Run("manual_survives", func(t *testing.T) {
		sync(t, user, nil, []string{"employee", "project", "platform_admin"})
		check(t, user, []string{"pilot", "staff"}, true)
		sync(t, user, nil, []string{})
		check(t, user, []string{"pilot"}, false)
		sync(t, "default-user", []string{"members"}, []string{"default-team", "employee"})
		sync(t, "default-user", nil, []string{})
		check(t, "default-user", []string{"members"}, false)
	})
	t.Run("claim_missing_keeps", func(t *testing.T) {
		sync(t, user, nil, []string{"employee", "platform_admin"})
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = openIdentityTestStore(parent, cfg, path)
		sync(t, user, nil, nil)
		check(t, user, []string{"pilot", "staff"}, true)
	})
	t.Run("claim_injection", func(t *testing.T) {
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(old)
		claims := []string{" employee", " platform_admin", "*", "Employee", "Platform_Admin", "STAFF", "employee ", "platform_*", "platform_admin ", "staff"}
		sync(t, user, nil, claims)
		check(t, user, []string{"pilot"}, false)
		stored, err := readOIDCGroupClaims(ctx, s.SQLiteStore().DB(), user)
		if err != nil || !slices.Equal(stored, claims) {
			t.Fatalf("stored claims changed case or whitespace: %v", err)
		}
		text := logs.String()
		if strings.Count(text, "ignored OIDC group claims") != 1 || !strings.Contains(text, "count=10 ") || strings.Contains(text, "platform_") {
			t.Fatal("ignored claim values were not counted in one redacted log")
		}
	})
	t.Run("audit_rollback", func(t *testing.T) {
		sync(t, user, nil, []string{"employee", "platform_admin"})
		sync(t, user, nil, []string{"platform_admin", "employee", "employee"})
		events, err := s.QueryAuditEvents(ctx, AuditQuery{Actor: user, Limit: 20})
		if err != nil || len(events) != 5 || !slices.Equal(events[0].ChangedFields, []string{"oidc_groups"}) {
			t.Fatalf("audit entries = %d, err = %v", len(events), err)
		}
		if _, err := s.SQLiteStore().DB().Exec(`CREATE TRIGGER reject_oidc_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'audit failure'); END`); err != nil {
			t.Fatal(err)
		}
		if ok, err := s.SyncOIDCIdentity(ctx, user, "", "", nil, []string{}, "test-request"); ok || err == nil {
			t.Fatal("sync accepted despite failed audit")
		}
		check(t, user, []string{"pilot", "staff"}, true)
		if ok, err := s.SyncOIDCIdentity(ctx, "new-user", "", "", nil, []string{"employee"}, "test-request"); ok || err == nil {
			t.Fatal("provisioned and assigned groups despite failed audit")
		}
		if _, err := s.PrincipalFor("new-user"); err == nil {
			t.Fatal("provisioned account survived rollback")
		}
	})
}

func TestOIDCIdentityUpgrade(t *testing.T) {
	cfg := identitySyncConfig()
	cfg.Users["manual-user"] = config.User{Groups: []string{"pilot", "legacy-admin"}}
	path := filepath.Join(t.TempDir(), "tollarch.db")
	// 以旧版的 principals 和 api_keys 写入方式构造数据，移除本卡的新表。
	old := openIdentityTestStore(t, cfg, path)
	if ok, err := old.EnsureUser("old-member", "Fixture", "", []string{"members"}); !ok || err != nil {
		t.Fatalf("prepare member = %v, %v", ok, err)
	}
	const oldKey = "FAKE-TEST-MARKER-OLD-PERSONAL-KEY"
	hash := sha256.Sum256([]byte(oldKey))
	if _, err := old.SQLiteStore().DB().Exec(`INSERT INTO api_keys (id,user_id,name,key_hash,created_at)
		VALUES ('old-key','old-member','fixture',?,'2026-12-01T00:00:00Z')`, hex.EncodeToString(hash[:])); err != nil {
		t.Fatal(err)
	}
	if _, err := old.SQLiteStore().DB().Exec(`DROP TABLE IF EXISTS oidc_group_claims`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := openIdentityTestStore(t, cfg, path)
	p, err := s.Authenticate(oldKey)
	if err != nil || p.KeyID != "old-key" || !slices.Equal(p.Groups, []string{"members"}) {
		t.Fatalf("legacy member or key unavailable: %v", err)
	}
	p, err = s.PrincipalFor("manual-user")
	if err != nil || !p.Admin || !slices.Equal(p.Groups, []string{"pilot", "legacy-admin"}) {
		t.Fatalf("legacy admin or manual group unavailable: %v", err)
	}
	if ok, err := s.SyncOIDCIdentity(context.Background(), "old-member", "", "", nil, []string{"employee"}, "test-upgrade"); !ok || err != nil {
		t.Fatalf("sync on upgraded store = %v, %v", ok, err)
	}
	if p, err = s.Authenticate(oldKey); err != nil || !s.Entitled(p, "model:test/echo") {
		t.Fatalf("old key did not pick up the newly assigned group: %v", err)
	}
}

func TestOIDCGroupSyncDisabled(t *testing.T) {
	cfg := identitySyncConfig()
	cfg.OIDC.GroupsClaim = ""
	cfg.OIDC.UserClaim = "sub"
	cfg.OIDC.AdminSubject = "old-admin"
	s := openIdentityTestStore(t, cfg, "")
	if _, err := s.SQLiteStore().DB().Exec(`DROP TABLE oidc_group_claims`); err != nil {
		t.Fatal(err)
	}
	ok, err := s.SyncOIDCIdentity(context.Background(), "old-admin", "", "", []string{"members"}, []string{"employee"}, "")
	if !ok || err != nil {
		t.Fatalf("legacy sign-in = %v, %v", ok, err)
	}
	p, err := s.PrincipalFor("old-admin")
	if err != nil || !p.Admin || !slices.Equal(p.Groups, []string{"members"}) {
		t.Fatalf("legacy groups or subject admin changed: %v", err)
	}
}

// A member is only said to have joined by single sign-on when a record of such a sign-in exists.
func TestJoinedNeedsEvidence(t *testing.T) {
	s := openIdentityTestStore(t, identitySyncConfig(), filepath.Join(t.TempDir(), "tollarch.db"))
	ctx := t.Context()
	if ok, err := s.SyncOIDCIdentity(ctx, "erin", "", "", nil, []string{"employee"}, "test-request"); !ok || err != nil {
		t.Fatalf("sync = %v, %v", ok, err)
	}
	for _, id := range []string{"added-by-id", "recorded", "by-password"} {
		if _, err := s.SQLiteStore().DB().Exec(`INSERT INTO principals (id, source, created_at, updated_at) VALUES (?, 'sign-in', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`, id); err != nil {
			t.Fatal(err)
		}
	}
	for id, method := range map[string]string{"recorded": SignInSingleSignOn, "by-password": SignInPassword} {
		if _, _, err := s.StartSignIn(ctx, SignIn{User: id, Method: method}, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	// These two have nothing but the audit record of a sign-in, as this version and an earlier one wrote it.
	for id, kind := range map[string]string{"audited": "person", "audited-before": "principal"} {
		if _, err := s.SQLiteStore().DB().Exec(`INSERT INTO principals (id, source, created_at, updated_at) VALUES (?, 'sign-in', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SQLiteStore().InsertAuditEvent(ctx, AuditEvent{Actor: id, Action: "oidc.sign_in", TargetKind: kind, TargetID: id}); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{"erin": JoinedSingleSignOn, "recorded": JoinedSingleSignOn, "audited": JoinedSingleSignOn, "audited-before": JoinedSingleSignOn, "added-by-id": "", "by-password": ""}
	for _, p := range s.People() {
		if joined, ok := want[p.User]; ok && p.Joined != joined {
			t.Errorf("%s joined by %q, want %q", p.User, p.Joined, joined)
		}
		delete(want, p.User)
	}
	if len(want) != 0 {
		t.Fatalf("not listed: %v", want)
	}
}
