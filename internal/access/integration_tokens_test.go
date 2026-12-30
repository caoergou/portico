package access

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIntegrationTokenLifecycleAndRotation(t *testing.T) {
	ctx := context.Background()
	s := setupServiceStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	ev := AuditEvent{Actor: "admin", AuthMethod: "oidc_session", RequestID: "req-1"}
	tok, plain1, err := s.CreateIntegrationToken(ctx, CreateIntegrationTokenInput{
		Name:       "ci-provisioner",
		Scopes:     []string{"service-principals:read", "service-principals:write"},
		Principals: []string{"svc_alpha"},
	}, ev)
	if err != nil {
		t.Fatalf("CreateIntegrationToken: %v", err)
	}
	if !ValidateIntegrationTokenFormat(plain1) {
		t.Fatalf("expected valid pti_ token format, got %q", plain1)
	}
	if tok.Prefix == plain1 || !strings.HasPrefix(tok.Prefix, IntegrationTokenPrefix) {
		t.Fatalf("expected masked prefix, got %q", tok.Prefix)
	}
	if tok.RotationOverlap {
		t.Fatal("new token must not have rotation overlap")
	}

	// Authenticate with original token.
	got, err := s.AuthenticateIntegrationToken(ctx, plain1)
	if err != nil || got.ID != tok.ID {
		t.Fatalf("AuthenticateIntegrationToken(plain1): got=%+v err=%v", got, err)
	}
	if !got.HasScope("service-principals:read") || got.HasScope("keys:write") {
		t.Fatalf("unexpected scopes: %+v", got.Scopes)
	}
	if !got.AllowsPrincipal("svc_alpha") || got.AllowsPrincipal("svc_beta") {
		t.Fatalf("unexpected principals: %+v", got.Principals)
	}

	// Integration tokens must NEVER authenticate as data-plane keys.
	if _, err := s.Authenticate(plain1); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("data-plane Authenticate(pti_) must fail, got %v", err)
	}

	// Rotate with a 60s grace window: both old and new must work simultaneously.
	now = now.Add(time.Minute)
	rotated, plain2, err := s.RotateIntegrationToken(ctx, tok.ID, 60, AuditEvent{Actor: "admin", AuthMethod: "oidc_session", RequestID: "req-2"})
	if err != nil {
		t.Fatalf("RotateIntegrationToken: %v", err)
	}
	if plain2 == plain1 {
		t.Fatal("rotated token must differ from previous token")
	}
	if !rotated.RotationOverlap || rotated.PrevPrefix == nil || *rotated.PrevPrefix != tok.Prefix {
		t.Fatalf("expected active rotation overlap with prev prefix, got %+v", rotated)
	}
	if _, err := s.AuthenticateIntegrationToken(ctx, plain1); err != nil {
		t.Fatalf("old token must remain valid during grace window: %v", err)
	}
	if _, err := s.AuthenticateIntegrationToken(ctx, plain2); err != nil {
		t.Fatalf("new token must be valid immediately after rotation: %v", err)
	}

	// After grace window expires, old token fails while new token continues to work.
	now = now.Add(61 * time.Second)
	if _, err := s.AuthenticateIntegrationToken(ctx, plain1); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("old token must fail after grace window, got %v", err)
	}
	if _, err := s.AuthenticateIntegrationToken(ctx, plain2); err != nil {
		t.Fatalf("new token must remain valid after grace window: %v", err)
	}

	// Revoke invalidates both secrets immediately.
	if _, err := s.RevokeIntegrationToken(ctx, tok.ID, AuditEvent{Actor: "admin", AuthMethod: "oidc_session", RequestID: "req-3"}); err != nil {
		t.Fatalf("RevokeIntegrationToken: %v", err)
	}
	if _, err := s.AuthenticateIntegrationToken(ctx, plain2); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("revoked token must fail, got %v", err)
	}

	// Audit records exist for create, rotate, revoke and contain zero plaintext secrets.
	events, err := s.SQLiteStore().QueryAuditEvents(ctx, AuditQuery{TargetKind: "integration_token", TargetID: tok.ID})
	if err != nil {
		t.Fatalf("QueryAuditEvents: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 audit events, got %d", len(events))
	}
	for _, a := range events {
		if strings.Contains(a.Summary, plain1) || strings.Contains(a.Summary, plain2) {
			t.Fatalf("plaintext token leaked into audit summary: %q", a.Summary)
		}
	}
}

func TestIntegrationTokenValidationAndExpiry(t *testing.T) {
	ctx := context.Background()
	s := setupServiceStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	ev := AuditEvent{Actor: "admin", AuthMethod: "oidc_session", RequestID: "req-val"}
	cases := []CreateIntegrationTokenInput{
		{Name: "", Scopes: []string{"principals:read"}, Principals: []string{"*"}},
		{Name: "bad-scope", Scopes: []string{"root:all"}, Principals: []string{"*"}},
		{Name: "no-scope", Scopes: nil, Principals: []string{"*"}},
		{Name: "no-principal", Scopes: []string{"principals:read"}, Principals: nil},
	}
	for _, tc := range cases {
		if _, _, err := s.CreateIntegrationToken(ctx, tc, ev); !errors.Is(err, ErrInvalidIntegrationToken) {
			t.Fatalf("expected ErrInvalidIntegrationToken for %+v, got %v", tc, err)
		}
	}

	exp := now.Add(30 * time.Second)
	tok, plain, err := s.CreateIntegrationToken(ctx, CreateIntegrationTokenInput{
		Name:       "expiring",
		Scopes:     []string{"principals:read"},
		Principals: []string{"*"},
		ExpiresAt:  &exp,
	}, ev)
	if err != nil {
		t.Fatalf("create expiring: %v", err)
	}
	if _, err := s.AuthenticateIntegrationToken(ctx, plain); err != nil {
		t.Fatalf("expected valid before expiry: %v", err)
	}
	now = now.Add(31 * time.Second)
	if _, err := s.AuthenticateIntegrationToken(ctx, plain); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("expected ErrUnauthenticated after expiry, got %v", err)
	}
	if _, _, err := s.RotateIntegrationToken(ctx, tok.ID, MaxIntegrationGraceSeconds+1, ev); !errors.Is(err, ErrInvalidIntegrationToken) {
		t.Fatalf("expected invalid grace window error, got %v", err)
	}
}
