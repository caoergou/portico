package access

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRetiredSlotGrantHistory(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		ctx, st := t.Context(), s.SQLiteStore()
		const from, to = "model:managed/alpha", "model:managed/beta"
		if _, err := st.WriteModelSlot(ctx, ModelSlot{Name: "code", PrimaryModel: "alpha"}, AuditEvent{Actor: "admin", ID: "slot-create"}); err != nil {
			t.Fatal(err)
		}
		for _, pattern := range []string{from, "model:managed/a*", to} {
			req, err := s.RequestAccess("holder", pattern, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decide(s, req.ID, true, "admin", ""); err != nil {
				t.Fatal(err)
			}
		}
		merge := func(id string) error {
			return st.CommitModelRename(ctx, nil, nil, nil, nil, ModelRename{From: "alpha", To: "beta", Merge: true, Reviewed: []string{"code"}},
				AuditEvent{Actor: "admin", Action: "model.rename", ID: id})
		}
		if err := merge("slot-create"); err == nil || len(s.Grants()["holder"]) != 3 {
			t.Fatal("failed retirement audit did not roll back")
		}
		if err := merge("first"); err != nil {
			t.Fatal(err)
		}
		check := func(want bool) {
			t.Helper()
			prior, err := s.RetiredSlotGrants(ctx, "alpha")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := s.SamePersonalGrants(ctx, from, to, prior); err != nil || got != want {
				t.Fatalf("matching access = %v, want %v: %v", got, want, err)
			}
		}
		check(true) // The wildcard and the direct grant covered the same person.
		events, err := st.QueryAuditEvents(ctx, AuditQuery{Action: "model.rename"})
		if err != nil || len(events) != 1 {
			t.Fatalf("got %d retirement records: %v", len(events), err)
		}
		raw, err := json.Marshal(events[0])
		if err != nil || strings.Contains(string(raw), "retired_slots") || strings.Contains(string(raw), "holder") {
			t.Fatal("private grant evidence exposed in audit response")
		}
		if err := merge("second"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().ExecContext(ctx, "DELETE FROM audit_events WHERE id = 'second'"); err != nil {
			t.Fatal(err)
		}
		check(false) // A previous model of the same name cannot stand in for the missing record.
	})
}

func TestRetiredSlotStandbyHistory(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		st, ctx := s.SQLiteStore(), t.Context()
		slot := ModelSlot{Name: "code", PrimaryModel: "alpha", FallbackModels: []string{"gamma", "delta"}}
		if _, err := st.WriteModelSlot(ctx, slot, AuditEvent{Actor: "admin", ID: "slot-create"}); err != nil {
			t.Fatal(err)
		}
		rename := ModelRename{From: "delta", To: "beta", Merge: true, Reviewed: []string{"code"}}
		if err := st.CommitModelRename(ctx, nil, nil, nil, nil, rename, AuditEvent{Actor: "admin", Action: "model.rename", ID: "retire-standby"}); err != nil {
			t.Fatal(err)
		}
		prior, err := s.RetiredSlotGrants(ctx, "delta")
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := s.SamePersonalGrants(ctx, "model:managed/delta", "model:managed/beta", prior); err != nil || !ok {
			t.Fatalf("cannot verify a retired standby with the same grants: %v", err)
		}
	})
}
