package access

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

// A key is only "no longer valid" when the store says so. While the store cannot be
// read nothing is known about the caller, who is refused with a different error.
func TestUnreadableStoreIsNotAnInvalidKey(t *testing.T) {
	ctx := context.Background()
	const configured = "FAKE-TEST-MARKER-CONFIGURED-KEY"
	cfg := &config.Config{
		OIDC: &config.OIDC{GroupsClaim: "groups", GroupMap: map[string]string{"employee": "staff"}},
		Users: map[string]config.User{
			"alice": {Groups: []string{"admins"}}, "bob": {Groups: []string{"staff"}},
		},
		Keys:   []config.Key{{Key: configured, User: "bob"}},
		Groups: map[string]config.Group{"admins": {Admin: true}, "staff": {Allow: []string{"model:*"}}},
	}
	s := New(cfg)
	if err := s.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	stored, _, err := s.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	revoked, meta, err := s.CreateKey("bob", "old")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RevokeKey("bob", meta.ID); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	account, err := s.SaveServiceAccount(ctx, "", ServiceAccountChange{Revision: new(uint64), Name: "ci", Owner: "alice", Groups: []string{"staff"}}, AuditEvent{Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, service, err := s.IssueServiceKey(ctx, account.ID, ServiceAccountChange{Revision: &account.Revision, Name: "ci"}, AuditEvent{Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := s.CreateIntegrationToken(ctx, CreateIntegrationTokenInput{Name: "erp", Scopes: []string{"usage:read"}, Principals: []string{"*"}}, AuditEvent{Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	unknown, _, err := GeneratePersonalKey()
	if err != nil {
		t.Fatal(err)
	}

	byKey := func(key string) func() (*Principal, error) {
		return func() (*Principal, error) {
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			r.Header.Set("Authorization", "Bearer "+key)
			return s.AuthenticateRequest(r)
		}
	}
	personalRead := func() (*Principal, error) {
		r := httptest.NewRequest("GET", "/portal/api/me/limits", nil)
		r.Header.Set("Authorization", "Bearer "+stored)
		return s.AuthenticatePersonalRead(r)
	}
	session := func() (*Principal, error) { return s.PrincipalFor("bob") }
	integration := func() (*Principal, error) {
		_, err := s.AuthenticateIntegrationToken(ctx, token)
		return nil, err
	}

	for name, c := range map[string]struct {
		check  func() (*Principal, error)
		tables []string // that this check reads
		normal error
	}{
		"configured key":    {byKey(configured), []string{"principals", "oidc_group_claims"}, nil},
		"stored key":        {byKey(stored), []string{"api_keys", "principals", "oidc_group_claims"}, nil},
		"personal read":     {personalRead, []string{"api_keys", "principals", "oidc_group_claims"}, nil},
		"service account":   {byKey(service), []string{"api_keys", "principals"}, nil},
		"console session":   {session, []string{"principals", "oidc_group_claims"}, nil},
		"integration token": {integration, []string{"integration_tokens"}, nil},
		"revoked key":       {byKey(revoked), []string{"api_keys"}, ErrUnauthenticated},
		"unknown key":       {byKey(unknown), []string{"api_keys"}, ErrUnauthenticated},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := c.check(); !errors.Is(err, c.normal) {
				t.Fatalf("readable store: %v, want %v", err, c.normal)
			}
			for _, table := range c.tables {
				if _, err := s.SQLiteStore().DB().Exec(`ALTER TABLE ` + table + ` RENAME TO away`); err != nil {
					t.Fatal(err)
				}
				p, err := c.check()
				if _, back := s.SQLiteStore().DB().Exec(`ALTER TABLE away RENAME TO ` + table); back != nil {
					t.Fatal(back)
				}
				if p != nil || !errors.Is(err, ErrStoreUnreadable) || errors.Is(err, ErrUnauthenticated) {
					t.Errorf("%s unreadable: principal %+v, error %v", table, p, err)
				}
			}
			if _, err := c.check(); !errors.Is(err, c.normal) {
				t.Fatalf("readable again: %v, want %v", err, c.normal)
			}
		})
	}

	// What the store does say still counts: an account that is off is off.
	if _, _, err := s.Offboard(t.Context(), "bob", AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	for name, check := range map[string]func() (*Principal, error){"configured key": byKey(configured), "stored key": byKey(stored), "console session": session} {
		if _, err := check(); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("%s of a disabled account: %v", name, err)
		}
	}
}
