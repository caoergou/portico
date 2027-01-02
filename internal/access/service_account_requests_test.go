package access

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestServiceAccountRequestDecisionIsAtomic(t *testing.T) {
	s := setupServiceStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	ctx := t.Context()
	admin := AuditEvent{Actor: "admin"}
	member := AuditEvent{Actor: "member", ID: "request-audit"}
	if err := s.UpsertGroupSharedPool(ctx, GroupSharedPool{GroupID: "project", Name: "Project"}); err != nil {
		t.Fatal(err)
	}
	in := ServiceAccountChange{Revision: new(uint64), Name: "  Weekly research  ", Owner: admin.Actor, Groups: []string{"admins"}}
	r, err := s.RequestServiceAccount(ctx, in, member)
	if err != nil || r.AccountID != "" || r.Name != "Weekly research" || r.Requester != member.Actor || r.Status != serviceRequestPending || r.Revision != 1 {
		t.Fatalf("request = %+v, %v", r, err)
	}
	other, err := s.RequestServiceAccount(ctx, in, admin)
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := s.ServiceAccountRequests(ctx, ""); err != nil || len(pending) != 2 {
		t.Fatalf("admin queue = %+v, %v", pending, err)
	}
	if mine, err := s.ServiceAccountRequests(ctx, member.Actor); err != nil || !slices.Equal(mine, []ServiceAccountRequest{r}) {
		t.Fatalf("member requests = %+v, %v", mine, err)
	}
	if _, err := s.DecideServiceAccountRequest(ctx, other.ID, false, ServiceAccountChange{Revision: &other.Revision}, admin); !errors.Is(err, ErrInvalidServiceAccount) {
		t.Fatalf("self decision: %v", err)
	}
	if _, err := s.DecideServiceAccountRequest(ctx, r.ID, true, ServiceAccountChange{Revision: &r.Revision}, member); !errors.Is(err, ErrNotFound) {
		t.Fatalf("member decision: %v", err)
	}
	approve := ServiceAccountChange{Revision: &r.Revision, Name: "Changed name", Owner: admin.Actor, Groups: []string{"research", "project"}}
	if _, err := s.DecideServiceAccountRequest(ctx, r.ID, true, approve, AuditEvent{Actor: admin.Actor, ID: member.ID}); err == nil {
		t.Fatal("approval persisted despite duplicate audit ID")
	}
	if accounts, err := s.ServiceAccounts(ctx); err != nil || len(accounts) != 0 {
		t.Fatalf("accounts before a committed approval = %+v, %v", accounts, err)
	}
	if mine, err := s.ServiceAccountRequests(ctx, member.Actor); err != nil || !slices.Equal(mine, []ServiceAccountRequest{r}) {
		t.Fatalf("request changed despite rollback: %+v, %v", mine, err)
	}

	type outcome struct {
		r   ServiceAccountRequest
		err error
	}
	results := make(chan outcome, 2)
	for _, actor := range []string{"admin", "backup"} {
		go func() {
			request, err := s.DecideServiceAccountRequest(ctx, r.ID, true, approve, AuditEvent{Actor: actor})
			results <- outcome{r: request, err: err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	approved := first.r
	if first.err != nil || !errors.Is(second.err, ErrServiceRevision) || approved.Status != serviceRequestApproved ||
		approved.Revision != r.Revision+1 || !IsServiceAccountID(approved.AccountID) {
		t.Fatalf("approval race = %+v, %+v", first, second)
	}
	if _, err := s.DecideServiceAccountRequest(ctx, r.ID, false, ServiceAccountChange{Revision: &approved.Revision}, admin); !errors.Is(err, ErrServiceRevision) {
		t.Fatalf("second decision with current revision = %v", err)
	}
	if accounts, err := s.OwnedServiceAccounts(ctx, r.Requester); err != nil || len(accounts) != 1 || accounts[0].ID != approved.AccountID ||
		accounts[0].Name != r.Name || accounts[0].Owner != r.Requester || !slices.Equal(accounts[0].Groups, []string{"project", "research"}) || len(accounts[0].Keys) != 0 {
		t.Fatalf("approved accounts = %+v, %v", accounts, err)
	}
	if pending, err := s.ServiceAccountRequests(ctx, ""); err != nil || !slices.Equal(pending, []ServiceAccountRequest{other}) {
		t.Fatalf("queue after approval = %+v, %v", pending, err)
	}
	if mine, err := s.ServiceAccountRequests(ctx, member.Actor); err != nil || !slices.Equal(mine, []ServiceAccountRequest{approved}) {
		t.Fatalf("approved history = %+v, %v", mine, err)
	}
	if logs, err := s.SQLiteStore().QueryAuditEvents(ctx, AuditQuery{TargetID: r.ID}); err != nil || len(logs) != 2 {
		t.Fatalf("audit should contain exactly request and approval: %+v, %v", logs, err)
	}
}

func TestServiceAccountRejectOffboardedRequester(t *testing.T) {
	s := setupServiceStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	ctx := t.Context()
	admin := AuditEvent{Actor: "admin"}
	member := AuditEvent{Actor: "member"}
	in := ServiceAccountChange{Revision: new(uint64), Name: "Reports"}
	r, err := s.RequestServiceAccount(ctx, in, member)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Offboard(ctx, member.Actor, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestServiceAccount(ctx, in, member); !errors.Is(err, ErrNotFound) {
		t.Fatalf("offboarded member request = %v", err)
	}
	if _, err := s.DecideServiceAccountRequest(ctx, r.ID, true, ServiceAccountChange{Revision: &r.Revision}, admin); !errors.Is(err, ErrInvalidServiceAccount) {
		t.Fatalf("offboarded requester approval = %v", err)
	}
	r, err = s.DecideServiceAccountRequest(ctx, r.ID, false, ServiceAccountChange{Revision: &r.Revision}, admin)
	if err != nil || r.Status != serviceRequestRejected || r.AccountID != "" {
		t.Fatalf("rejection = %+v, %v", r, err)
	}
	if accounts, err := s.ServiceAccounts(ctx); err != nil || len(accounts) != 0 {
		t.Fatalf("rejection created an account: %+v, %v", accounts, err)
	}
}

func TestDelegatedServiceAccountTransferAndKeys(t *testing.T) {
	s := setupServiceStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	ctx := t.Context()
	admin := AuditEvent{Actor: "admin"}
	member := AuditEvent{Actor: "member"}
	teammate := AuditEvent{Actor: "teammate"}
	a, err := s.SaveServiceAccount(ctx, "", ServiceAccountChange{Revision: new(uint64), Name: "Weekly research", Owner: admin.Actor, Groups: []string{"research"}}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SQLiteStore().DB().Exec(`UPDATE principals SET primary_billing_group_id = 'department' WHERE id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	_, _, raw, err := s.IssueServiceKey(ctx, a.ID, ServiceAccountChange{Revision: &a.Revision, Name: "schedule"}, admin)
	if err != nil {
		t.Fatal(err)
	}
	a, err = s.GetServiceAccount(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferServiceAccount(ctx, a.ID, ServiceAccountChange{Revision: &a.Revision, Owner: teammate.Actor}, member); !errors.Is(err, ErrNotFound) {
		t.Fatalf("member transfer = %v", err)
	}
	handedOff, err := s.TransferServiceAccount(ctx, a.ID, ServiceAccountChange{Revision: &a.Revision, Owner: member.Actor, Name: "Ignored", Groups: []string{"admins"}}, admin)
	if err != nil {
		t.Fatal(err)
	}
	current, err := s.GetServiceAccount(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := a
	want.Owner, want.Revision = member.Actor, a.Revision+1
	if !reflect.DeepEqual(current, want) || handedOff.ID != current.ID || handedOff.Revision != current.Revision {
		t.Fatalf("transfer = %+v, want %+v", current, want)
	}
	if _, err := s.TransferServiceAccount(ctx, a.ID, ServiceAccountChange{Revision: &a.Revision, Owner: teammate.Actor}, admin); !errors.Is(err, ErrServiceRevision) {
		t.Fatalf("stale transfer = %v", err)
	}
	if _, err := s.Authenticate(raw); err != nil {
		t.Fatalf("transfer invalidated the existing key: %v", err)
	}
	if pending, err := s.ServiceAccountsWithOffboardedOwners(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("ordinary delegated owner still needs review: %+v, %v", pending, err)
	}
	if own, err := s.OwnedServiceAccounts(ctx, admin.Actor); err != nil || len(own) != 0 {
		t.Fatalf("old owner's accounts = %+v, %v", own, err)
	}

	updated, err := s.SaveServiceAccount(ctx, a.ID, ServiceAccountChange{Revision: &current.Revision, Owner: member.Actor, Name: current.Name, Groups: []string{"admins", "research"}}, admin)
	if err != nil {
		t.Fatalf("administrator metadata edit removed the delegated owner: %v", err)
	}
	if _, _, plaintext, err := s.IssueOwnedServiceKey(ctx, a.ID, ServiceAccountChange{Revision: &a.Revision, Name: "unauthorized"}, teammate); !errors.Is(err, ErrNotFound) || plaintext != "" {
		t.Fatalf("unrelated member issue with a stale revision = %v", err)
	}
	if _, err := s.RevokeOwnedServiceKey(ctx, a.ID, a.Keys[0].ID, &updated.Revision, teammate); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unrelated member revoke = %v", err)
	}
	rev, newKey, _, err := s.IssueOwnedServiceKey(ctx, a.ID, ServiceAccountChange{Revision: &updated.Revision, Name: "new schedule"}, member)
	if err != nil {
		t.Fatalf("owner issue = %v", err)
	}
	disabled, err := s.SetServiceAccountDisabled(ctx, a.ID, &rev, true, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.IssueOwnedServiceKey(ctx, a.ID, ServiceAccountChange{Revision: &disabled.Revision, Name: "disabled"}, member); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled issue = %v", err)
	}
	rev, err = s.RevokeOwnedServiceKey(ctx, a.ID, newKey.ID, &disabled.Revision, member)
	if err != nil {
		t.Fatalf("owner could not clean up a disabled account: %v", err)
	}
	enabled, err := s.SetServiceAccountDisabled(ctx, a.ID, &rev, false, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Offboard(ctx, member.Actor, admin); err != nil {
		t.Fatal(err)
	}
	if own, err := s.OwnedServiceAccounts(ctx, member.Actor); err != nil || len(own) != 0 {
		t.Fatalf("offboarded owner can still see accounts: %+v, %v", own, err)
	}
	if _, err := s.RevokeOwnedServiceKey(ctx, a.ID, a.Keys[0].ID, &enabled.Revision, member); !errors.Is(err, ErrNotFound) {
		t.Fatalf("offboarded owner can revoke: %v", err)
	}
	if pending, err := s.ServiceAccountsWithOffboardedOwners(ctx); err != nil || len(pending) != 1 || pending[0].ID != a.ID || pending[0].OwnerUnknown {
		t.Fatalf("delegated account missing from owner review: %+v, %v", pending, err)
	}
	if _, err := s.Authenticate(raw); err != nil {
		t.Fatalf("owner offboarding invalidated the existing key: %v", err)
	}
}
