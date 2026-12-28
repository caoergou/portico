package access

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestRecordedServiceKeyPrincipal(t *testing.T) {
	ctx := t.Context()
	s := setupServiceStore(t, filepath.Join(t.TempDir(), "service.db"))
	a := createTestService(t, s)
	ev := AuditEvent{Actor: "admin"}
	rev, key, _, err := s.IssueServiceKey(ctx, a.ID, ServiceAccountChange{Revision: &a.Revision, Name: "private key label"}, ev)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SQLiteStore().DB().Exec(`UPDATE api_keys SET allowed_models_json = '["fixed"]',
		ip_allowlist_cidr = '192.0.2.0/24', sub_budget_micros = 13 WHERE id = ?`, key.ID); err != nil {
		t.Fatal(err)
	}
	check := func(user, ip string, want bool) {
		t.Helper()
		p, err := s.RecordedServiceKeyPrincipal(ctx, user, key.ID, ip)
		if !want {
			if p != nil || !errors.Is(err, ErrUnauthenticated) {
				t.Fatal("accepted an inactive key or a different caller")
			}
			return
		}
		if err != nil || p.User != a.ID || p.Kind != PrincipalKindService || p.CanAdminister() ||
			p.KeyName != "" || p.KeyPrefix != "" || !p.AllowsModel("fixed") || p.AllowsModel("other") ||
			p.KeySubBudgetMicros == nil || *p.KeySubBudgetMicros != 13 {
			t.Fatal("incorrect service account identity or scope")
		}
	}
	check(a.ID, "192.0.2.1", true)
	check(a.ID, "", false)
	check("admin", "192.0.2.1", false)
	if _, err := s.RevokeServiceKey(ctx, a.ID, key.ID, &rev, ev); err != nil {
		t.Fatal(err)
	}
	check(a.ID, "192.0.2.1", false)
}
