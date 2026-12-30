package access

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestRevalidateRequestUsesLiveKeyRestrictions(t *testing.T) {
	s := New(&config.Config{
		Users:          map[string]config.User{"bob": {}},
		TrustedProxies: []string{"10.0.0.0/8"},
	})
	if err := s.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	raw, key, err := s.CreateScopedKey(t.Context(), "bob", "test", ScopedKeyOptions{
		IPAllowlistCIDR: "192.0.2.0/24",
		AllowedModels:   []string{"managed/old"},
	})
	if err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.RemoteAddr = "10.0.0.5:12345"
	r.Header.Set("X-Forwarded-For", "192.0.2.7")
	r.Header.Set("Authorization", "Bearer "+raw)
	p, err := s.RevalidateRequest(r)
	if err != nil || p == nil || p.KeyID != key.ID || !p.AllowsModel("managed/old") || p.AllowsModel("managed/new") {
		t.Fatalf("initial principal: %+v, %v", p, err)
	}
	if keys := s.ListKeys("bob"); len(keys) != 1 || !keys[0].LastUse.IsZero() || keys[0].LastUsedIP != "" {
		t.Fatalf("revalidation recorded last use: %+v", keys)
	}

	db := s.SQLiteStore().DB()
	if _, err := db.Exec(`UPDATE api_keys SET allowed_models_json = ? WHERE id = ?`, `["managed/new"]`, key.ID); err != nil {
		t.Fatal(err)
	}
	p, err = s.RevalidateRequest(r)
	if err != nil || p == nil || p.AllowsModel("managed/old") || !p.AllowsModel("managed/new") {
		t.Fatalf("principal after scope change: %+v, %v", p, err)
	}

	requireRefusal := func(want error) {
		t.Helper()
		if p, err := s.RevalidateRequest(r); p != nil || !errors.Is(err, want) {
			t.Fatalf("principal: %+v, error: %v, want %v", p, err, want)
		}
	}
	r.Header.Set("X-Forwarded-For", "198.51.100.10")
	requireRefusal(ErrUnauthenticated)
	r.Header.Set("X-Forwarded-For", "192.0.2.7")

	if _, err := db.Exec(`UPDATE api_keys SET allowed_models_json = ? WHERE id = ?`, "{", key.ID); err != nil {
		t.Fatal(err)
	}
	requireRefusal(ErrStoreUnreadable)
	if ok, err := s.RevokeKey("bob", key.ID); err != nil || !ok {
		t.Fatalf("revoke: %v, %v", ok, err)
	}
	requireRefusal(ErrUnauthenticated)
}

func TestRevalidateRequestRefusesDisabledServiceAccount(t *testing.T) {
	s := setupServiceStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	a := createTestService(t, s)
	ev := AuditEvent{Actor: "admin"}
	rev, _, raw, err := s.IssueServiceKey(t.Context(), a.ID, ServiceAccountChange{Revision: &a.Revision, Name: "test"}, ev)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer "+raw)
	if p, err := s.RevalidateRequest(r); err != nil || p == nil || p.Kind != PrincipalKindService {
		t.Fatalf("active service principal: %+v, %v", p, err)
	}
	if _, err := s.SetServiceAccountDisabled(t.Context(), a.ID, &rev, true, ev); err != nil {
		t.Fatal(err)
	}
	if p, err := s.RevalidateRequest(r); p != nil || !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("disabled service principal: %+v, %v", p, err)
	}
}
