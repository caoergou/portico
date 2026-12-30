package access

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestModelGroupPermissionLifecycle(t *testing.T) {
	const capability = "model:managed/team"
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	cfg := &config.Config{Groups: map[string]config.Group{"pilot": {}, "ops": {Allow: []string{"model:managed/*"}}}}
	s := New(cfg)
	if err := s.UseStore(path); err != nil {
		t.Fatal(err)
	}
	member := &Principal{User: "bob", Groups: []string{"pilot"}}
	if s.Entitled(member, capability) || !slices.Equal(s.InheritedGroups(capability), []string{"ops"}) {
		t.Fatal("unexpected initial grants")
	}
	grant, err := s.SetModelGroups(capability, 0, []string{"pilot", "pilot"})
	if err != nil || grant.Revision != 1 || !s.Entitled(member, capability) || len(grant.Groups) != 1 {
		t.Fatalf("grant: %+v %v", grant, err)
	}
	if _, err = s.SetModelGroups(capability, 0, []string{}); !errors.Is(err, ErrGroupPolicyConflict) {
		t.Fatalf("stale removal: %v", err)
	}
	if _, err = s.SetModelGroups(capability, 1, []string{"missing"}); !errors.Is(err, ErrUnknownGroup) {
		t.Fatalf("unknown group: %v", err)
	}
	if _, err := s.SQLiteStore().DB().Exec(`
		CREATE TRIGGER fail_mgp_upd BEFORE UPDATE ON model_group_policies BEGIN SELECT RAISE(ABORT, 'simulated failure'); END;
		CREATE TRIGGER fail_mgp_del BEFORE DELETE ON model_group_policies BEGIN SELECT RAISE(ABORT, 'simulated failure'); END;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetModelGroups(capability, 1, []string{}); err == nil || !s.Entitled(member, capability) {
		t.Fatal("failed save revoked a grant")
	}
	if _, err := s.SQLiteStore().DB().Exec(`DROP TRIGGER fail_mgp_upd; DROP TRIGGER fail_mgp_del;`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := New(cfg)
	if err = reopened.UseStore(path); err != nil || !reopened.Entitled(member, capability) {
		t.Fatal("grant missing after restart", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if _, err = reopened.SetModelGroups(capability, 1, []string{}); err != nil || reopened.Entitled(member, capability) {
		t.Fatal("grant not withdrawn", err)
	}
	if !reopened.Entitled(&Principal{Groups: []string{"ops"}}, capability) {
		t.Fatal("file-based access removed")
	}
}

func TestSetModelGroupsWithAudit(t *testing.T) {
	const capability = "model:managed/team"
	s := New(&config.Config{Groups: map[string]config.Group{"pilot": {}, "ops": {}}})
	if err := s.UseStore(""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	event := AuditEvent{Actor: "admin", RequestID: "grant-request"}
	want := []string{"ops", "pilot"}
	check := func() {
		t.Helper()
		if policy := s.ModelGroups(capability); policy.Revision != 1 || !slices.Equal(policy.Groups, want) {
			t.Fatalf("unexpected model group policy: %+v", policy)
		}
		rows, err := s.QueryAuditEvents(context.Background(), AuditQuery{})
		if err != nil || len(rows) != 1 {
			t.Fatalf("want exactly one audit record, got %d: %v", len(rows), err)
		}
		row := rows[0]
		if row.Action != "model.groups.update" || row.TargetID != capability || row.RequestID != event.RequestID || row.Summary != `groups=["ops","pilot"]` {
			t.Fatalf("unexpected model group audit: %+v", row)
		}
	}
	if _, err := s.SetModelGroupsWithAudit(capability, 0, []string{"pilot", "ops", "pilot"}, event); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err := s.SetModelGroupsWithAudit(capability, 0, nil, AuditEvent{RequestID: "stale"}); !errors.Is(err, ErrGroupPolicyConflict) {
		t.Fatalf("stale write: %v", err)
	}
	check()
	if _, err := s.SetModelGroupsWithAudit(capability, 1, []string{"pilot", "ops"}, AuditEvent{RequestID: "no-change"}); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err := s.SetModelGroupsWithAudit(capability, 1, nil, event); err != nil {
		t.Fatal(err)
	}
	rows, err := s.QueryAuditEvents(context.Background(), AuditQuery{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("want two audit records after clearing grants, got %d: %v", len(rows), err)
	}
	if !slices.ContainsFunc(rows, func(row AuditEvent) bool { return row.Summary == "groups=[]" }) {
		t.Fatalf("no explicit empty group set in audit: %+v", rows)
	}
}

func TestPersistedGroupRecognizedWithoutYAMLConfig(t *testing.T) {
	const capability = "model:managed/m1"
	s := New(&config.Config{})
	if err := s.UseStore(""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	// 仅通过持久化 groups 表写入组，不写进 cfg.Groups。
	if err := s.UpsertGroupSharedPool(context.Background(), GroupSharedPool{
		GroupID:                 "engineering",
		Name:                    "Platform & AI Engineering",
		SharedPoolEnabled:       true,
		SharedPoolMonthlyMicros: 400_000_000,
	}); err != nil {
		t.Fatal(err)
	}

	list := s.GroupList()
	if !slices.ContainsFunc(list, func(g GroupInfo) bool { return g.Name == "engineering" && !g.Admin }) {
		t.Fatalf("expected persisted engineering group in GroupList, got %+v", list)
	}

	grant, err := s.SetModelGroups(capability, 0, []string{"engineering"})
	if err != nil || grant.Revision != 1 {
		t.Fatalf("SetModelGroups failed for persisted group: %+v %v", grant, err)
	}

	member := &Principal{User: "maya", Groups: []string{"engineering"}}
	if !s.Entitled(member, capability) {
		t.Fatal("expected member in persisted engineering group to be entitled to model:managed/m1")
	}
}

func TestAdminPrincipalsEntitledToAdminsOnlyManagedModels(t *testing.T) {
	const managedCap = "model:managed/staged-opus"
	const staticCap = "model:fixture/private"
	cfg := &config.Config{
		OIDC: &config.OIDC{
			UserClaim:    "sub",
			AdminSubject: "oidc-sub-admin",
			GroupsClaim:  "groups",
			AdminGroups:  []string{"idp-admins"},
		},
		Groups: map[string]config.Group{
			LocalAdminGroup: {Admin: true},
			"members":       {},
		},
		Users: map[string]config.User{
			"alice":          {Name: "Alice Admin", Groups: []string{LocalAdminGroup}},
			"oidc-sub-admin": {Name: "OIDC Subject Admin", Groups: []string{"members"}},
			"bob":            {Name: "Bob Member", Groups: []string{"members"}},
		},
	}
	s := New(cfg)
	if err := s.UseStore(""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if ok, err := s.SyncOIDCIdentity(context.Background(), "oidc-claim-admin", "Claim Admin", "claim@example.test", []string{"members"}, []string{"idp-admins"}, "req-sync"); !ok || err != nil {
		t.Fatalf("SyncOIDCIdentity = %v, %v", ok, err)
	}

	for _, user := range []string{"alice", "oidc-sub-admin", "oidc-claim-admin"} {
		sess, err := s.PrincipalFor(user)
		if err != nil {
			t.Fatalf("PrincipalFor(%s): %v", user, err)
		}
		if !s.Entitled(sess, managedCap) {
			t.Fatalf("expected admin session %s entitled to %s without wildcard Allow", user, managedCap)
		}
		if s.Entitled(sess, staticCap) {
			t.Fatalf("admin without explicit static allow must not inherit unrelated static capability %s", staticCap)
		}
		rawKey, _, err := s.CreateKey(user, "laptop")
		if err != nil {
			t.Fatalf("CreateKey(%s): %v", user, err)
		}
		keyPrincipal, err := s.Authenticate(rawKey)
		if err != nil {
			t.Fatalf("Authenticate(%s key): %v", user, err)
		}
		if keyPrincipal.CanAdminister() {
			t.Fatalf("personal key for %s must never carry control-plane CanAdminister", user)
		}
		if !s.Entitled(keyPrincipal, managedCap) {
			t.Fatalf("expected personal key for admin %s entitled to %s", user, managedCap)
		}
	}

	bob, err := s.PrincipalFor("bob")
	if err != nil || s.Entitled(bob, managedCap) {
		t.Fatalf("non-admin bob must not be entitled to admins-only model: %v", err)
	}
	svc := &Principal{User: "sa-1", Kind: PrincipalKindService, Admin: true, Groups: []string{LocalAdminGroup}}
	if s.Entitled(svc, managedCap) {
		t.Fatal("service account must never gain implicit admin model access")
	}
}
