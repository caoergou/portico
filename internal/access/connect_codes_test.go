package access

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func TestConnectCodeOwnershipExpiryAndAuditRollback(t *testing.T) {
	ctx := context.Background()
	s := New(&config.Config{Users: map[string]config.User{"alice": {}, "bob": {}}})
	if err := s.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	before := time.Now()
	code, expires, err := s.IssueConnectCode(ctx, "alice", "issue")
	if err != nil || expires.Before(before.Add(10*time.Minute-time.Millisecond)) || expires.After(time.Now().Add(10*time.Minute)) {
		t.Fatalf("issue did not set ten-minute TTL: %v", err)
	}
	if _, err := s.ExchangeConnectCode(ctx, code, "bob", "test-api", "wrong-user"); !errors.Is(err, ErrConnectCodeInvalid) {
		t.Fatal("exchange must refuse a different owner")
	}
	db := s.SQLiteStore().db
	if _, err := db.Exec(`CREATE TRIGGER reject_connect_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatal(err)
	}
	if key, err := s.ExchangeConnectCode(ctx, code, "alice", "test-api", "failed-audit"); err == nil || key != "" || len(s.ListKeys("alice")) != 0 {
		t.Fatal("audit failure must roll back personal key creation")
	}
	if p, err := s.ConnectCodePrincipal(ctx, code); err != nil || p.User != "alice" {
		t.Fatal("audit failure must roll back code consumption")
	}
	if _, err := db.Exec(`UPDATE connect_codes SET expires_ms=0 WHERE code_hash=?`, hashKey(code)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConnectCodePrincipal(ctx, code); !errors.Is(err, ErrConnectCodeInvalid) {
		t.Fatal("expired code was recognized")
	}
	if _, err := s.ExchangeConnectCode(ctx, code, "alice", "test-api", "expired"); !errors.Is(err, ErrConnectCodeInvalid) {
		t.Fatal("expired code was redeemable")
	}
}

func TestConnectAndPortalPersonalKeyRowsMatch(t *testing.T) {
	ctx := context.Background()
	s := New(&config.Config{Users: map[string]config.User{"alice": {}}})
	if err := s.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	portal, _, err := s.CreateKey("alice", "portal-test")
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := s.IssueConnectCode(ctx, "alice", "issue")
	if err != nil {
		t.Fatal(err)
	}
	exchanged, err := s.ExchangeConnectCode(ctx, code, "alice", "exchange-test", "exchange")
	if events, queryErr := s.QueryAuditEvents(ctx, AuditQuery{Action: "connect_code.exchange"}); queryErr != nil || len(events) != 1 || !strings.HasPrefix(events[0].TargetName, "exchange-test (tla_") {
		t.Fatalf("the record does not say which key was created: %+v %v", events, queryErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{portal, exchanged} {
		var kind, scopes string
		var crc int
		var noTeam bool
		if err := s.SQLiteStore().DB().QueryRow(`SELECT principal_kind, scopes_json, crc32_valid, billing_group_id IS NULL FROM api_keys WHERE key_hash=?`, hashKey(secret)).Scan(&kind, &scopes, &crc, &noTeam); err != nil || kind != "human" || scopes != "[]" || crc != 1 || !noTeam {
			t.Fatalf("not a standard personal key row: %v", err)
		}
		if p, err := s.Authenticate(secret); err != nil || p.User != "alice" {
			t.Fatal("personal key did not authenticate")
		}
	}
}
