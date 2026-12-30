package access

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func setupServiceStore(t *testing.T, filename string) *Service {
	t.Helper()
	s := New(&config.Config{
		Users: map[string]config.User{
			"admin":    {Groups: []string{"admins"}},
			"backup":   {Groups: []string{"admins"}},
			"member":   {Groups: []string{"research"}},
			"teammate": {Groups: []string{"research"}},
		},
		Groups: map[string]config.Group{"admins": {Admin: true}, "research": {}},
	})
	if err := s.UseStore(filename); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func createTestService(t *testing.T, s *Service) ServiceAccount {
	t.Helper()
	a, err := s.SaveServiceAccount(context.Background(), "", ServiceAccountChange{Revision: new(uint64), Name: "CI", Owner: "admin"}, AuditEvent{Actor: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestServiceAccountHumanStateIsolation(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.json")
	s := setupServiceStore(t, path)
	a := createTestService(t, s)
	_, _, key, err := s.IssueServiceKey(ctx, a.ID, ServiceAccountChange{Revision: &a.Revision, Name: "runner"}, AuditEvent{Actor: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("human_key_list_isolation", func(t *testing.T) {
		if _, _, err := s.CreateKey("admin", "human-key"); err != nil {
			t.Fatal(err)
		}
		rev := uint64(2)
		if _, err := s.SetServiceAccountDisabled(ctx, a.ID, &rev, true, AuditEvent{Actor: "admin"}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.CreateKey("admin", "human-key-after-disable"); err != nil {
			t.Fatal(err)
		}
		humanKeys := s.ListKeys("admin")
		if len(humanKeys) != 2 {
			t.Fatalf("expected 2 human keys for admin, got %+v", humanKeys)
		}
		for _, hk := range humanKeys {
			if hk.User == a.ID || hk.Hash == hashKey(key) {
				t.Fatalf("human key list leaked service identity: %+v", hk)
			}
		}
		if len(s.ListKeys(a.ID)) != 0 {
			t.Fatalf("service account keys must not appear in personal ListKeys: %+v", s.ListKeys(a.ID))
		}
	})
	t.Run("people", func(t *testing.T) {
		if _, err := s.SQLiteStore().DB().Exec(`UPDATE principals SET provisioned = 1 WHERE id = ?`, a.ID); err != nil {
			t.Fatal(err)
		}
		defer s.SQLiteStore().DB().Exec(`UPDATE principals SET provisioned = 0 WHERE id = ?`, a.ID)
		for _, p := range s.People() {
			if p.User == a.ID {
				t.Fatal("service account in People")
			}
		}
	})
	t.Run("restore", func(t *testing.T) {
		if restored, err := s.Restore(t.Context(), a.ID, AuditEvent{}); err != nil || restored {
			t.Fatal("personal restore changed a service account")
		}
		if _, err := s.Authenticate(key); !errors.Is(err, ErrUnauthenticated) {
			t.Fatal("personal restore enabled a service key")
		}
	})
	t.Run("personal_grant", func(t *testing.T) {
		const capability = "model:test/echo"
		r, err := s.RequestAccess(a.ID, capability, "test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decide(s, r.ID, true, "admin", ""); err != nil || !s.grantedTo(a.ID, capability) {
			t.Fatalf("could not set up a personal grant: %v", err)
		}
		if s.Entitled(&Principal{User: a.ID, Kind: PrincipalKindService}, capability) {
			t.Fatal("a personal grant entitled a service account")
		}
	})
}

func TestServiceAccountOwnerDisabledInsideTransaction(t *testing.T) {
	ctx := context.Background()
	s := setupServiceStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	a := createTestService(t, s)
	// Disable the proposed owner during the revision write, after the preflight check.
	if _, err := s.SQLiteStore().DB().Exec(`CREATE TRIGGER test_offboard_owner AFTER UPDATE OF revision ON service_accounts BEGIN
		INSERT INTO principals (id, provisioned, disabled_at, created_at, updated_at)
		VALUES ('backup', 0, '2026-12-05T00:00:00Z', '2026-12-05T00:00:00Z', '2026-12-05T00:00:00Z'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := s.SaveServiceAccount(ctx, a.ID, ServiceAccountChange{Revision: &a.Revision, Name: "CI", Owner: "backup"}, AuditEvent{Actor: "admin"})
	if !errors.Is(err, ErrInvalidServiceAccount) {
		t.Fatalf("owner became disabled inside the write: %v", err)
	}
	rows, err := s.ServiceAccounts(ctx)
	if err != nil || len(rows) != 1 || rows[0].Revision != a.Revision || rows[0].Owner != a.Owner {
		t.Fatal("owner or revision changed despite rollback")
	}
}
