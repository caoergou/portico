package access

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

// decide and revokeGrant change access as the console does, with a record of it.
func decide(s *Service, id string, approve bool, by, note string) (Request, error) {
	return s.DecideWithAudit(context.Background(), id, approve, by, note, func(r Request, _ string) AuditEvent {
		return AuditEvent{Actor: by, Action: "decision", TargetKind: "access_request", TargetID: r.ID}
	})
}

func revokeGrant(s *Service, user, capability string) (bool, error) {
	var revision string
	for _, grant := range s.Grants()[user] {
		if grant.Capability == capability {
			revision = grant.Revision
		}
	}
	return s.RevokeGrantWithAudit(context.Background(), user, capability, "", revision, func(string) AuditEvent {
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
	if ok, err := s.RevokeGrantWithAudit(t.Context(), "member", req.Capability, "", s.Grants()["member"][0].Revision, nil); ok || !errors.Is(err, errNoAuditEvent) || !s.grantedTo("member", req.Capability) {
		t.Fatalf("revoked without a record: %v %v", ok, err)
	}
}

// Older installations can have a grant without an issuing request. A reviewed
// revision must still distinguish the person who granted it and the exact time.
func TestRevokeLegacyGrantByRevision(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		const user, capability = "member", "model:managed/team-code"
		st := s.SQLiteStore()
		save := func(by, at string) string {
			t.Helper()
			_, err := st.DB().ExecContext(t.Context(), st.rebind(`
				INSERT INTO capability_grants (user_id, capability, granted_by, granted_at)
				VALUES (?, ?, ?, ?)
				ON CONFLICT(user_id, capability) DO UPDATE SET granted_by=excluded.granted_by, granted_at=excluded.granted_at`),
				user, capability, by, at)
			if err != nil {
				t.Fatal(err)
			}
			return s.Grants()[user][0].Revision
		}
		first := save("alice", "2026-12-15T12:00:00Z")
		second := save("erin", "2026-12-15T12:00:00Z")
		current := save("erin", "2026-12-15T12:00:00.000000001Z")
		if first == second || second == current || current == "" {
			t.Fatal("revision did not track the holder's grant")
		}
		for _, rev := range []string{"", first, second} {
			ok, err := s.RevokeGrantWithAudit(t.Context(), user, capability, "", rev, func(string) AuditEvent {
				t.Fatal("unexpected audit for a refused removal")
				return AuditEvent{}
			})
			if ok || !errors.Is(err, ErrGrantConflict) || !s.grantedTo(user, capability) {
				t.Fatalf("failed to protect the newer grant: %v %v", ok, err)
			}
		}
		if ok, err := revokeGrant(s, user, capability); !ok || err != nil || s.grantedTo(user, capability) {
			t.Fatalf("removal of the reviewed grant: %v %v", ok, err)
		}
	})
}

func TestRevokeLegacyGrantAfterTwoRenames(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		ctx, st := t.Context(), s.SQLiteStore()
		const user, target = "member", managedModelPrefix + "alpha"
		if known, err := s.EnsureUser(user, "Member", "", []string{"members"}); !known || err != nil {
			t.Fatalf("provisioning member: %v %v", known, err)
		}
		for _, capability := range []string{target, managedModelPrefix + "beta"} {
			if _, err := st.DB().ExecContext(ctx, st.rebind(`
				INSERT INTO capability_grants (user_id, capability, granted_by, granted_at)
				VALUES (?, ?, 'alice', '2026-12-15T12:00:00Z')`), user, capability); err != nil {
				t.Fatal(err)
			}
		}
		revision := func(grants []Grant) string {
			t.Helper()
			for _, g := range grants {
				if g.Capability == target && g.Revision != "" {
					return g.Revision
				}
			}
			t.Fatal("missing revision for alpha")
			return ""
		}
		seen := revision(s.Grants()[user])
		for _, move := range []ModelRename{{From: "alpha", To: "gamma"}, {From: "beta", To: "alpha"}} {
			if err := st.CommitModelRename(ctx, nil, nil, nil, nil, move, AuditEvent{Actor: "admin", Action: "model.rename"}); err != nil {
				t.Fatal(err)
			}
		}
		ok, err := s.RevokeGrantWithAudit(ctx, user, target, "", seen, func(string) AuditEvent {
			return AuditEvent{Actor: "admin", Action: "grant.revoke"}
		})
		if ok || !errors.Is(err, ErrGrantConflict) {
			t.Fatalf("stale removal after name reuse: revoked=%t err=%v", ok, err)
		}
		current := revision(s.Grants()[user])
		if people := s.People(); len(people) != 1 || current == seen || revision(people[0].Grants) != current {
			t.Fatal("grant lists did not identify the replacement under alpha")
		}
		if ok, err := revokeGrant(s, user, target); err != nil || !ok || !s.grantedTo(user, managedModelPrefix+"gamma") {
			t.Fatalf("removing the replacement: revoked=%t err=%v", ok, err)
		}
	})
}
