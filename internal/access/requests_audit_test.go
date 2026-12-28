package access

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/caoergou/portico/internal/config"
)

// decide and revokeGrant change access as the console does, with a record of it.
func decide(s *Service, id string, approve bool, by, note string) (Request, error) {
	return s.DecideWithAudit(context.Background(), id, approve, by, note, func(r Request, _ string) AuditEvent {
		return AuditEvent{Actor: by, Action: "decision", TargetKind: "access_request", TargetID: r.ID}
	})
}

func revokeGrant(s *Service, user, capability string) (bool, error) {
	return s.RevokeGrantWithAudit(context.Background(), user, capability, "", func(string) AuditEvent {
		return AuditEvent{Actor: "admin", Action: "revocation", TargetKind: "grant", TargetID: user + "/" + capability}
	})
}

func TestDecideWithAuditConcurrent(t *testing.T) {
	onBothTestStores(t, checkConcurrentDecisions)
}

func checkConcurrentDecisions(t *testing.T, s *Service) {
	req, err := s.RequestAccess("member", "model:managed/team-code", "pilot")
	if err != nil {
		t.Fatal(err)
	}

	type result struct {
		request Request
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, approve := range []bool{true, false} {
		go func() {
			<-start
			out, err := s.DecideWithAudit(t.Context(), req.ID, approve, "admin", "", func(decided Request, _ string) AuditEvent {
				return AuditEvent{
					Actor: "admin", Action: "decision", TargetKind: "access_request", TargetID: decided.ID,
					Changes: []AuditChange{{Field: "status", From: "pending", To: decided.Status}},
				}
			})
			results <- result{out, err}
		}()
	}
	close(start)

	var winner Request
	for range 2 {
		r := <-results
		switch {
		case r.err == nil:
			if winner.ID != "" {
				t.Fatal("both decisions succeeded")
			}
			winner = r.request
		case !errors.Is(r.err, ErrAlreadyDecided):
			t.Errorf("losing decision returned %v", r.err)
		}
	}
	saved := s.Requests(req.User, "")
	if winner.ID != req.ID || len(saved) != 1 || saved[0].Status != winner.Status ||
		s.grantedTo(req.User, req.Capability) != (winner.Status == "approved") {
		t.Fatalf("winner %+v disagrees with saved request or grant: %+v", winner, saved)
	}
	events, err := s.QueryAuditEvents(t.Context(), AuditQuery{TargetID: req.ID})
	if err != nil || len(events) != 1 || len(events[0].Changes) != 1 || events[0].Changes[0].To != winner.Status {
		t.Fatalf("expected one audit record for the winning decision, got %+v (%v)", events, err)
	}
}

func TestAccessNeedsAnAuditEvent(t *testing.T) {
	s := openIdentityTestStore(t, &config.Config{}, filepath.Join(t.TempDir(), "access.db"))
	req, err := s.RequestAccess("member", "model:managed/team-code", "pilot")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DecideWithAudit(t.Context(), req.ID, true, "admin", "", nil); !errors.Is(err, errNoAuditEvent) || s.grantedTo("member", req.Capability) {
		t.Fatalf("decided without a record: %v", err)
	}
	if _, err := decide(s, req.ID, true, "admin", ""); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RevokeGrantWithAudit(t.Context(), "member", req.Capability, "", nil); ok || !errors.Is(err, errNoAuditEvent) || !s.grantedTo("member", req.Capability) {
		t.Fatalf("revoked without a record: %v %v", ok, err)
	}
}
