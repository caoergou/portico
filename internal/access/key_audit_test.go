package access

import (
	"strings"
	"testing"
	"time"
)

// Creating or revoking a personal key leaves one record, or changes nothing.
func TestOwnKeysAreRecorded(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		by := AuditEvent{RequestID: "req-1", Actor: "admin", AuthMethod: "session"}
		later := time.Now().Add(time.Hour)
		scoped := ScopedKeyOptions{ExpiresAt: &later}
		records := func(want int) []AuditEvent {
			t.Helper()
			events, err := s.QueryAuditEvents(t.Context(), AuditQuery{Limit: 20})
			if err != nil || len(events) != want {
				t.Fatalf("%d records, want %d: %+v %v", len(events), want, events, err)
			}
			return events
		}
		exec := func(statement string) {
			t.Helper()
			if _, err := s.SQLiteStore().DB().Exec(statement); err != nil {
				t.Fatal(err)
			}
		}

		plain, first, err := s.CreateKey("alice", "laptop", by)
		if err != nil {
			t.Fatal(err)
		}
		scopedPlain, second, err := s.CreateScopedKey(t.Context(), "alice", "ci", scoped, by)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := s.RevokeKey("alice", first.ID, by); !ok || err != nil {
			t.Fatalf("revoke: %v %v", ok, err)
		}
		for _, tc := range [][2]string{{"alice", first.ID}, {"bob", second.ID}, {"alice", "none"}} { // revoked, of someone else, unknown
			if ok, err := s.RevokeKey(tc[0], tc[1], by); ok || err != nil {
				t.Errorf("revoke %v: %v %v", tc, ok, err)
			}
		}
		byAction := map[string][]AuditEvent{}
		for _, e := range records(3) {
			if e.RequestID != "req-1" || e.Actor != "admin" || e.AuthMethod != "session" || e.TargetKind != "person" || e.TargetID != "alice" || len(e.Changes) != 1 {
				t.Errorf("record: %+v", e)
			}
			for _, secret := range []string{plain, scopedPlain, first.Hash, second.Hash} {
				if strings.Contains(e.Summary+e.Changes[0].To, secret) {
					t.Errorf("the record holds the key: %+v", e)
				}
			}
			byAction[e.Action] = append(byAction[e.Action], e)
		}
		if len(byAction["person.key.create"]) != 2 || len(byAction["person.key.revoke"]) != 1 {
			t.Errorf("records: %+v", byAction)
		}
		if got := byAction["person.key.revoke"][0]; got.Summary != "key_id="+first.ID || got.Changes[0].Field != "key_revoked" || got.Changes[0].To != SafeKeyLabel("laptop", first.Prefix) {
			t.Errorf("revocation: %+v", got)
		}

		if _, _, err := s.CreateKey("alice", "own"); err != nil { // nobody else asked
			t.Fatal(err)
		}
		if got := records(4); got[0].Actor != "alice" {
			t.Errorf("own key: %+v", got[0])
		}

		exec(`ALTER TABLE audit_events RENAME TO gone`)
		keys := len(s.ListKeys("alice"))
		if _, _, err := s.CreateKey("alice", "x", by); err == nil {
			t.Error("created without a record")
		}
		if _, _, err := s.CreateScopedKey(t.Context(), "alice", "x", scoped, by); err == nil {
			t.Error("created with limits without a record")
		}
		if ok, err := s.RevokeKey("alice", second.ID, by); ok || err == nil {
			t.Errorf("revoked without a record: %v %v", ok, err)
		}
		exec(`ALTER TABLE gone RENAME TO audit_events`)
		records(4)
		if got := len(s.ListKeys("alice")); got != keys {
			t.Errorf("%d keys, want %d", got, keys)
		}
		if ok, err := s.RevokeKey("alice", second.ID, by); !ok || err != nil {
			t.Errorf("the key was gone: %v %v", ok, err)
		}
	})
}
